import { spawnSync } from 'node:child_process';
import { X509Certificate } from 'node:crypto';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { connect } from 'node:tls';
import { callAction, expect, expectNoAxeViolations, letTheAccountAge, signIn, test, waitForDeploy } from './fixtures';
import { DOCKER_SOCKET, TEST_APP_IMAGE, startServer, uniqueProject } from './server';

// Plan 0038 with real containers: a config file reaches the app, a command runs once in the live version and can be
// stopped, a change that an AI client asked for runs after the approval, and `serverdock app` works against the same panel.
test.use({ storageState: { cookies: [], origins: [] } });

const docker = (...args: string[]) => spawnSync('docker', ['-H', `unix://${DOCKER_SOCKET}`, ...args], { encoding: 'utf8' }).stdout.trim();

/** The SHA-256 of the panel's own certificate, as the server's log and `app login` print it. */
const fingerprint = (url: string) =>
	new Promise<string>((done, fail) => {
		const { hostname, port } = new URL(url);
		// Only the certificate is read here; the CLI under test does the check.
		const s = connect({ host: hostname, port: Number(port), rejectUnauthorized: false }, () => {
			const cert = new X509Certificate(s.getPeerCertificate().raw);
			s.destroy();
			done(cert.fingerprint256);
		});
		s.once('error', fail);
	});

test('Config file, one-off command, change request and the CLI on a running app', async ({ page, allow5xx }) => {
	test.setTimeout(300_000);
	allow5xx();
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	const home = mkdtempSync(join(tmpdir(), 'sdcli-'));
	const project = uniqueProject();
	const ref = `${project}/web`;
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		await callAction(page, server, 'services.create', { project, name: 'web', image_ref: TEST_APP_IMAGE, container_port: 8080, deploy: true, drain_s: 10, stop_grace_s: 2, env: [{ name: 'API_KEY', value: 'correct-horse-battery', secret: true }] });
		await waitForDeploy(server, ref, 1);
		const status = page.locator('main .alerts [role="status"]').first();

		// A config file, saved on the page, is in the container after the deploy.
		await page.goto(`${server.baseURL}/services/${ref}/environment`);
		await page.getByRole('button', { name: 'Add file' }).click();
		const form = page.getByRole('dialog', { name: 'Add a config file' });
		await form.getByLabel('Path in the container').fill('/etc/app/config.yml');
		await form.getByLabel('Text').fill('greeting: hello\n');
		await form.getByRole('button', { name: 'Save file' }).click();
		await expect(status).toHaveText('/etc/app/config.yml is saved. Deploy to apply.');
		await callAction(page, server, 'services.redeploy', { service: ref });
		await waitForDeploy(server, ref, 2);
		const all = docker('ps', '-q', '--filter', `label=serverdock.instance=${server.installId()}`).split('\n');
		expect(all.map((c) => docker('exec', c, 'cat', '/etc/app/config.yml'))).toContain('greeting: hello');

		// A command run once: it sees the file and the variables; the secret is not in what is shown.
		await page.goto(`${server.baseURL}/services/${ref}/jobs`);
		const line = page.getByRole('textbox', { name: 'Command to run' });
		await line.fill('cat /etc/app/config.yml && echo "key=$API_KEY" && sleep 4');
		await page.getByRole('button', { name: 'Run command' }).click();
		await expect(status).toContainText('The command was started.');
		await expect(status).toContainText('Succeeded', { timeout: 40_000 }); // its end is announced
		await page.getByRole('button', { name: /[Ss]how output of/ }).first().click();
		const out = page.getByTestId('run-output');
		await expect(out).toContainText('greeting: hello');
		await expect(out).toContainText('key=');
		await expect(out).not.toContainText('correct-horse-battery');
		await expectNoAxeViolations(page, 'the output of a real command');
		await page.keyboard.press('Escape');

		// Another one is stopped, and its container is gone.
		await line.fill('sleep 300');
		await page.getByRole('button', { name: 'Run command' }).click();
		await page.getByRole('button', { name: 'Stop sleep 300' }).click();
		const sure = page.getByRole('dialog');
		if (await sure.isVisible()) await sure.getByRole('button', { name: /Stop/ }).click();
		await expect.poll(() => server.query("SELECT state FROM task_runs WHERE kind = 'run' ORDER BY id DESC LIMIT 1"), { timeout: 40_000 }).toEqual([{ state: 'cancelled' }]);
		await expect.poll(() => docker('ps', '-aq', '--filter', `label=serverdock.instance=${server.installId()}`, '--filter', 'label=serverdock.task').split('\n').filter(Boolean).length, { timeout: 40_000 }).toBe(0);

		// An AI client asks for a redeploy; it runs after the approval, not before.
		const asker = await callAction<{ token: string }>(page, server, 'tokens.create', { name: 'assistant', scope: 'read', expires_in_days: 7, can_propose: true });
		const asked = await page.request.post(`${server.baseURL}/mcp`, {
			headers: { Authorization: `Bearer ${asker.token}`, Accept: 'application/json, text/event-stream' },
			data: { jsonrpc: '2.0', id: 1, method: 'tools/call', params: { name: 'propose_change', arguments: { action: 'services.redeploy', input: { service: ref }, reason: 'pick up the new file' } } }
		});
		expect(JSON.stringify(await asked.json())).toContain('pending_approval');
		expect(server.query('SELECT max(number) AS n FROM deploys')).toEqual([{ n: 2 }]);
		await page.goto(`${server.baseURL}/changes`);
		await page.getByRole('button', { name: /^Approve/ }).click();
		await page.getByRole('dialog').getByRole('button', { name: /^Approve/ }).click();
		await waitForDeploy(server, ref, 3);

		// The CLI, on another "computer": it accepts the panel's own certificate only by its fingerprint.
		const { token } = await callAction<{ token: string }>(page, server, 'tokens.create', { name: 'ci', scope: 'admin', expires_in_days: 7 });
		const cli = (args: string[], input = '') => {
			const r = spawnSync(resolve(process.env.SERVERDOCK_BIN ?? '../bin/serverdock'), ['app', ...args], { encoding: 'utf8', input, timeout: 90_000, env: { PATH: process.env.PATH, HOME: home, XDG_CONFIG_HOME: join(home, 'config') } });
			return { code: r.status, text: r.stdout + r.stderr };
		};
		const wrong = cli(['login', server.baseURL, '--fingerprint', `sha256:${'0'.repeat(64)}`], `${token}\n`);
		expect(wrong.code, wrong.text).not.toBe(0);
		const login = cli(['login', server.baseURL, '--fingerprint', await fingerprint(server.baseURL)], `${token}\n`);
		expect(login.code, login.text).toBe(0);
		expect(login.text).not.toContain(token);
		expect(cli(['list']).text).toContain(ref);
		const ran = cli(['run', ref, '--', '/bin/sh', '-c', 'cat /etc/app/config.yml; echo "$API_KEY"; exit 7']);
		expect(ran.code, ran.text).toBe(7);
		expect(ran.text).toContain('greeting: hello');
		expect(ran.text).not.toContain('correct-horse-battery');
		const deployed = cli(['redeploy', ref]);
		expect(deployed.code, deployed.text).toBe(0);
		expect(server.query('SELECT number, status FROM deploys ORDER BY number DESC LIMIT 1')).toEqual([{ number: 4, status: 'succeeded' }]);
		expect(cli(['logs', ref, '--tail', '5']).text).toContain('sd-testapp ready');
		const back = cli(['rollback', ref, '--to', '1']);
		expect(back.code, back.text).toBe(0);
	} finally {
		await server.stop();
		rmSync(home, { recursive: true, force: true });
	}
});
