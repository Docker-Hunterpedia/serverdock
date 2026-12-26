import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { get } from 'node:http';
import { connect } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { expect, expectNoAxeViolations, letTheAccountAge, signIn, test } from './fixtures';
import { DOCKER_SOCKET, TEST_APP_IMAGE, freePort, startServer, uniqueProject } from './server';

// Plan 0043, C and D on the real program: a static site is published and served by the proxy
// with no container, and a TCP port of an app opens and closes.
test.use({ storageState: { cookies: [], origins: [] } });

/** What a port of this server answers over plain HTTP, '' when it does not answer. */
function fetchFrom(port: number): Promise<string> {
	return new Promise((done) => {
		const req = get({ host: '127.0.0.1', port, path: '/', agent: false, timeout: 5_000 }, (res) => {
			let body = '';
			res.on('data', (d) => (body += d));
			res.on('end', () => done(`${res.statusCode} ${body}`));
		});
		req.on('timeout', () => req.destroy());
		req.on('error', () => done(''));
	});
}

/** Whether something accepts connections on this port. */
function listens(port: number): Promise<boolean> {
	return new Promise((done) => {
		const c = connect({ host: '127.0.0.1', port }, () => (c.destroy(), done(true)));
		c.on('error', () => done(false));
	});
}

/** Builds an image on the test app, with these lines and an index.html, and pushes it to the local registry. */
function localImage(name: string, lines: string): string {
	const image = `127.0.0.1:5000/${name}:1`;
	const dir = mkdtempSync(join(tmpdir(), 'sdimg-'));
	try {
		writeFileSync(join(dir, 'index.html'), `hello from ${name}\n`);
		writeFileSync(join(dir, 'Dockerfile'), `FROM ${TEST_APP_IMAGE}\n${lines}\n`);
		for (const args of [['build', '-q', '-t', image, dir], ['push', '-q', image]]) {
			const r = spawnSync('docker', ['-H', `unix://${DOCKER_SOCKET}`, ...args], { encoding: 'utf8' });
			expect(r.status, r.stderr).toBe(0);
		}
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
	return image;
}

test('a static site is published and served with no container', async ({ page, allow5xx }) => {
	test.setTimeout(300_000);
	allow5xx();
	const image = localImage('sd-e2e-site', 'COPY index.html /site/index.html');
	const port = await freePort();
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		const project = uniqueProject();
		await page.goto(`${server.baseURL}/services/new?from=static`);
		await page.getByRole('radio', { name: 'A Docker image' }).check();
		await page.locator('#f-project').fill(project);
		await page.locator('#f-name').fill('docs');
		await page.locator('#f-image').fill(image);
		await page.locator('#f-dir').fill('/site');
		await page.getByText('Advanced', { exact: true }).click();
		await page.locator('#f-public-port').fill(String(port));
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page).toHaveURL(new RegExp(`/services/${project}/docs/deploys/1$`));
		await expect
			.poll(() => server.query<{ status: string; reason: string | null }>(`SELECT status, reason FROM deploys`).map((r) => (r.status === 'failed' ? `failed: ${r.reason}` : r.status))[0], { timeout: 180_000 })
			.toBe('succeeded');
		await expect.poll(() => fetchFrom(port), { timeout: 30_000 }).toContain('hello from sd-e2e-site');
		await page.goto(`${server.baseURL}/services`);
		await expect(page.locator(`[data-row="${project}/docs"]:visible`)).toContainText('Published', { timeout: 30_000 });
		await page.goto(`${server.baseURL}/services/${project}/docs`);
		await expect(page.getByTestId('card-site')).toContainText('Published: version #1');
		await expect(page.getByTestId('card-site')).toContainText('/site of the image');
		await expectNoAxeViolations(page, 'a real published site');
	} finally {
		await server.stop();
	}
});

// A forwarded port refuses this server's own addresses and its containers, so the test cannot send traffic through it (the
// Go integration tests of the forwarder do). What it proves: the listener is there, says why it refused, and goes.
test('a TCP port of a running app opens and closes, and refuses this server itself', async ({ page, allow5xx }) => {
	test.setTimeout(360_000);
	allow5xx();
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	try {
		const admin = await server.firstRun();
		await letTheAccountAge();
		await signIn(page, server, admin);
		const project = uniqueProject();
		await page.goto(`${server.baseURL}/services/new`);
		await page.locator('#f-project').fill(project);
		await page.locator('#f-name').fill('web');
		await page.locator('#f-image').fill(TEST_APP_IMAGE);
		await page.locator('#f-container-port').fill('8080');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect.poll(() => server.query<{ status: string }>(`SELECT status FROM deploys`)[0]?.status, { timeout: 180_000 }).toBe('succeeded');
		const port = await freePort();
		await page.goto(`${server.baseURL}/services/${project}/web/settings#ports`);
		const card = page.getByRole('region', { name: 'TCP and UDP ports' });
		await card.getByLabel('Port on this server').fill(String(port));
		await card.getByLabel('Port of the app').fill('9000');
		await card.getByRole('radio', { name: 'Everyone on the internet' }).check();
		await card.getByRole('button', { name: 'Open port' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Open port' }).click();
		const row = card.getByTestId('port');
		await expect(row).toContainText('Open', { timeout: 60_000 });
		await expect.poll(() => listens(port), { timeout: 30_000 }).toBe(true);
		expect(await fetchFrom(port)).toBe('');
		await row.getByRole('button', { name: `Activity of TCP ${port}` }).click();
		await expect(row).toContainText('refused: address not allowed');
		await expectNoAxeViolations(page, 'a real open port');
		await row.getByRole('button', { name: `Close TCP ${port}` }).click();
		await page.getByRole('dialog').getByRole('button', { name: /Close/ }).click();
		await expect(card).toContainText('No port is open.', { timeout: 60_000 });
		await expect.poll(() => listens(port), { timeout: 30_000 }).toBe(false);
	} finally {
		await server.stop();
	}
});
