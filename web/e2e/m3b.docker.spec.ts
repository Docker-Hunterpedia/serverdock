import { spawnSync } from 'node:child_process';
import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, letTheAccountAge, nextCode, signIn, test, waitForDeploy, envBox, secretLock } from './fixtures';
import { DOCKER_SOCKET, TEST_APP_IMAGE, startServer, uniqueProject, type TestServer } from './server';

// Plan 0005 steps 13 and 14 with real containers: a saved variable reaches the app, a memory limit and a volume
// are used by the next deploy, and a delete keeps the volume unless the box is ticked. They run in the docker-*
// projects, one worker at a time (see service-detail.docker.spec.ts).
test.use({ storageState: { cookies: [], origins: [] } });

const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
const SECRET = 'docker-sentinel-secret-5521';

async function realService(page: Page) {
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	const admin = await server.firstRun();
	await letTheAccountAge();
	await signIn(page, server, admin);
	const project = uniqueProject();
	const ref = `${project}/web`;
	await callAction(page, server, 'services.create', { project, name: 'web', image_ref: TEST_APP_IMAGE, container_port: 8080, deploy: true, drain_s: 10, stop_grace_s: 2 });
	await waitForDeploy(server, ref, 1);
	return { server, admin, project, ref };
}
async function expose(page: Page, server: TestServer, ref: string) {
	const port = 30000 + Math.floor(Math.random() * 20000);
	await callAction(page, server, 'services.set_public_port', { service: ref, public_port: port }).catch(() => undefined);
	await expect.poll(async () => (await page.request.get(`http://127.0.0.1:${port}/`, { failOnStatusCode: false }).then((r) => r.status(), () => 0)), { timeout: 30_000 }).toBe(200);
	return port;
}
const docker = (...args: string[]) => spawnSync('docker', ['-H', `unix://${DOCKER_SOCKET}`, ...args], { encoding: 'utf8' }).stdout.trim();

test.describe('Variables, limits and storage with real Docker', () => {
	test('a saved plain variable and a secret reach the app after Deploy now; the secret is never on the page', async ({ page, allow5xx }) => {
		test.setTimeout(420_000);
		allow5xx();
		const { server, ref } = await realService(page);
		try {
			const port = await expose(page, server, ref);
			const env = async (n: string) => (await (await page.request.get(`http://127.0.0.1:${port}/cgi-bin/env?name=${n}`)).text()).trim();
			expect(await env('GREETING')).toBe('');
			await page.goto(`${server.baseURL}/services/${ref}/environment`);
			await expect(page.getByTestId('env-intro')).toBeVisible();
			await envBox(page).fill(`GREETING=hello\nTOKEN_X=${SECRET}`);
			await expect(secretLock(page, 'TOKEN_X')).toHaveAttribute('aria-pressed', 'true');
			await page.getByRole('button', { name: 'Save variables' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Saved as version 1. Deploy to apply.' })).toBeVisible();
			expect(await page.evaluate(() => document.documentElement.outerHTML + document.body.innerText)).not.toContain(SECRET);
			// Saved is not deployed: the running app still has none.
			expect(await env('GREETING')).toBe('');
			await expect(page.getByTestId('pending-changes')).toContainText('variables');
			await page.getByRole('button', { name: 'Deploy now' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Redeploy queued as deploy #2' })).toBeVisible();
			await waitForDeploy(server, ref, 2);
			await expect.poll(() => env('GREETING'), { timeout: 30_000 }).toBe('hello');
			expect(await env('TOKEN_X')).toBe(SECRET);
			await page.reload();
			await expect(page.getByTestId('env-intro')).toContainText('Version 1 is the version deploy #2 is running.');
			await expect(page.getByTestId('pending-changes')).toHaveCount(0);
			// The deploy's own page names the version, never the values.
			await page.goto(`${server.baseURL}/services/${ref}/deploys/2`);
			await expect(page.getByTestId('deploy-env')).toContainText('Version 1');
			expect(await page.evaluate(() => document.body.innerText)).not.toContain(SECRET);
			await expectNoAxeViolations(page, 'deploy detail with variables');
		} finally {
			await server.stop();
		}
	});

	test('a memory limit is saved and used by the next deploy; a volume forces stop-first; delete keeps the volume unless ticked', async ({ page, allow5xx }) => {
		test.setTimeout(560_000);
		allow5xx();
		const { server, admin, ref } = await realService(page);
		try {
			await page.goto(`${server.baseURL}/services/${ref}/settings?part=resources`);
			await expect(page.getByRole('heading', { name: 'Resources', level: 2 })).toBeVisible();
			await expect(page.getByLabel('Memory limit (MB)')).toHaveAccessibleDescription(/This server has [\d,]+ MB in total\./);
			await page.getByLabel('Memory limit (MB)').fill('64');
			await page.getByLabel('CPU limit (CPUs)').fill('0.5');
			await page.getByRole('switch', { name: 'No new privileges' }).check();
			await page.getByRole('button', { name: 'Save resources' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Saved. The limits apply at the next deploy: memory 64 MB, CPU 0.5, no new privileges on.' })).toBeVisible();
			await page.getByRole('button', { name: 'Deploy now' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Redeploy queued as deploy #2' })).toBeVisible();
			await waitForDeploy(server, ref, 2);
			const c = docker('ps', '-q', '--filter', `label=serverdock.instance=${server.installId()}`).split('\n')[0];
			expect(c).not.toBe('');
			expect(docker('inspect', '-f', '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}', c)).toBe(`${64 * 1024 * 1024} 500000000`);
			await page.goto(`${server.baseURL}/services/${ref}/deploys/2`);
			await expect(page.getByTestId('deploy-memory')).toHaveText('64 MB');
			await expect(page.getByTestId('deploy-cpus')).toHaveText('0.5 CPUs');

			// A volume: saved with a fresh code, and the next deploy is stop-first.
			await page.goto(`${server.baseURL}/services/${ref}/settings?part=storage`);
			await page.getByLabel('Volume name').fill('data');
			await page.getByLabel('Path in the container').first().fill('/data');
			await page.getByRole('button', { name: 'Add volume' }).click();
			expireStepUp(server);
			await page.getByRole('button', { name: /Save storage/ }).click();
			const step = dialog(page, 'Confirm it is you');
			await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
			const usedWindow = Math.floor(Date.now() / 30_000);
			await step.getByRole('button', { name: 'Confirm' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'the next deploy runs stop-first' })).toBeVisible();
			await expect(page.locator('tr[data-mount="data"]')).toContainText('◆ Saved, applies at next deploy');
			// Deploy now is offered beside what was saved.
			await page.getByRole('button', { name: 'Deploy now' }).click();
			await waitForDeploy(server, ref, 3);
			await page.getByRole('navigation', { name: 'Settings of web' }).getByRole('link', { name: 'General' }).click();
			await expect(page.getByRole('radio', { name: 'Blue-green' })).toHaveAttribute('aria-disabled', 'true');
			await page.goto(`${server.baseURL}/services/${ref}/deploys/3`);
			await expect(page.getByTestId('this-deploy')).toContainText('Stop-first (forced by a writable mount)');
			await expect(page.getByTestId('deploy-mounts')).toContainText('data at /data, read-write');
			await page.goto(`${server.baseURL}/services/${ref}/settings?part=storage`);
			await expect(page.locator('tr[data-mount="data"]')).toContainText('● Attached');
			const volumes = () => leftoverVolumes(server);
			const before = volumes();
			expect(before.length).toBe(1);

			// Delete with the box unticked keeps the volume, and the Services list says so.
			expireStepUp(server);
			// A code works once: wait for the next 30-second window before asking for another.
			while (Math.floor(Date.now() / 30_000) === usedWindow) await page.waitForTimeout(1000);
			await page.getByRole('navigation', { name: 'Settings of web' }).getByRole('link', { name: 'Move or delete' }).click();
			await page.getByRole('button', { name: 'Delete service' }).click();
			const d = dialog(page, `Delete ${ref}?`);
			await expect(d).toContainText('data, at /data');
			await d.getByLabel(`Type ${ref} to confirm`).fill(ref);
			await d.getByRole('button', { name: `Delete ${ref}, keep volumes` }).click();
			await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
			await step.getByRole('button', { name: 'Confirm' }).click();
			await expect(page).toHaveURL(/\/services$/);
			await expect.poll(() => server.query(`SELECT 1 FROM services WHERE name = 'web'`).length, { timeout: 90_000 }).toBe(0);
			await expect(async () => {
				await page.getByRole('button', { name: 'Refresh' }).click();
				await expect(page.getByTestId('delete-result')).toContainText(`Deleted ${ref}.`, { timeout: 2000 });
			}).toPass({ timeout: 30_000 });
			await expect(page.getByTestId('delete-result')).toContainText(/kept/i);
			expect(volumes()).toEqual(before);
			await expectNoAxeViolations(page, 'services, delete result with a kept volume');
		} finally {
			for (const v of leftoverVolumes(server)) docker('volume', 'rm', '-f', v);
			await server.stop();
		}
	});
});

/** The volumes this server created (a kept volume outlives its service, so the test removes it). */
function leftoverVolumes(server: TestServer): string[] {
	return docker('volume', 'ls', '-q', '--filter', `label=serverdock.instance=${server.installId()}`).split('\n').filter(Boolean);
}
