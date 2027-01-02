import type { Locator, Page } from '@playwright/test';
import { expect, letTheAccountAge, signIn, test, inAppMenu, refreshApp } from './fixtures';
import { DOCKER_SOCKET, TEST_APP_IMAGE, startServer, uniqueProject, type TestServer } from './server';

// Things made and used as a person does, through the panel only, on the real program and a
// real Docker: a database and an app with a volume, backed up to a folder of the server and
// restored. Each of these was refused while every other test passed.
test.use({ storageState: { cookies: [], origins: [] } });
// Once is enough: the server does the same work for a phone.
test.skip(({ viewport }) => (viewport?.width ?? 1280) < 900);

/** The newest row's state: a failed one carries its reason into the test's message. */
const latest = (server: TestServer, table: 'deploys' | 'backups' | 'volume_backups', why: string) => () => {
	const r = server.query<{ s: string; why: string | null }>(`SELECT ${table === 'deploys' ? 'status' : 'state'} AS s, ${why} AS why FROM ${table} ORDER BY id DESC LIMIT 1`)[0];
	return r?.s === 'failed' ? `failed: ${r.why}` : r?.s;
};

/** Saves the default folder of the server as the backup target. */
async function folderTarget(page: Page, server: TestServer) {
	await page.goto(`${server.baseURL}/settings/backups/storage`);
	await page.getByRole('button', { name: 'Add a target' }).click();
	await page.getByRole('radio', { name: 'A folder on this server' }).check();
	await page.getByLabel('Name', { exact: true }).fill('disk');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(page.getByRole('button', { name: /^Test/ }).first()).toBeVisible({ timeout: 30_000 });
}

/**
 * Presses Refresh until the text shows. The page asks for its lists after it has drawn, so
 * each try waits for that answer: a read straight after a reload only sees "Reading…".
 */
async function refreshUntil(page: Page, where: Locator, text: string, timeout: number) {
	await expect(async () => {
		// A database's page has the button in its head; an app's page has it behind the "⋯".
		const beside = page.getByRole('button', { name: 'Refresh', exact: true }).first();
		if (await beside.isVisible()) await beside.click();
		else await refreshApp(page);
		await expect(where).toContainText(text, { timeout: 10_000 });
	}).toPass({ timeout });
}

async function start() {
	const server = await startServer({ dockerSocket: DOCKER_SOCKET, allowLoopbackRegistry: true });
	const admin = await server.firstRun();
	await letTheAccountAge();
	return { server, admin };
}

test('a database made with Create database is backed up to a folder, checked for an upgrade and restored', async ({ page, allow5xx }) => {
	test.setTimeout(420_000); // two pulls of Postgres on a cold machine
	allow5xx();
	const { server, admin } = await start();
	try {
		await signIn(page, server, admin);
		const project = uniqueProject();
		await page.goto(`${server.baseURL}/databases/new`);
		await page.getByRole('radio', { name: 'PostgreSQL' }).check();
		await page.locator('#f-project').or(page.getByLabel('Project', { exact: true })).first().fill(project);
		await page.getByLabel('Name', { exact: true }).fill('db');
		await page.getByLabel(/Start it now/).check();
		await page.getByRole('button', { name: 'Create database' }).click();
		await expect(page.locator('main').getByRole('button', { name: 'Refresh' }).first()).toBeVisible({ timeout: 30_000 });
		await expect.poll(latest(server, 'deploys', 'reason'), { timeout: 240_000 }).toBe('succeeded');
		await folderTarget(page, server);

		const url = `${server.baseURL}/databases/${project}/db`;
		await page.goto(url);
		await page.getByRole('button', { name: 'Back up now' }).click();
		await expect.poll(latest(server, 'backups', 'error'), { timeout: 120_000 }).toBe('verified');

		await page.goto(url);
		await page.getByRole('button', { name: 'Check what an upgrade would do' }).click();
		await expect(page.getByText('An upgrade is possible').first()).toBeVisible({ timeout: 30_000 });

		await page.goto(url);
		await page.getByRole('button', { name: /^Restore\s*backup 1/ }).click();
		const ask = page.getByRole('dialog', { name: `Restore ${project}/db from backup 1?` });
		await ask.getByRole('textbox').fill(`${project}/db`);
		await ask.getByRole('button', { name: `Restore ${project}/db` }).click();
		await refreshUntil(page, page.locator('main'), 'Restored From backup 1', 180_000);
	} finally {
		await server.stop();
	}
});

test('an app with a volume, a worker and two copies: its volume is backed up to a folder and restored', async ({ page, allow5xx }) => {
	test.setTimeout(420_000);
	allow5xx();
	const { server, admin } = await start();
	try {
		await signIn(page, server, admin);
		const project = uniqueProject();
		await page.goto(`${server.baseURL}/services/new`);
		await page.locator('#f-project').fill(project);
		await page.locator('#f-name').fill('web');
		await page.locator('#f-image').fill(TEST_APP_IMAGE);
		await page.locator('#f-container-port').fill('8080');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect.poll(latest(server, 'deploys', 'reason'), { timeout: 180_000 }).toBe('succeeded');

		// Settings shows one part at a time: copies and workers are under Resources, volumes under Storage.
		const url = `${server.baseURL}/services/${project}/web/settings?part=resources`;
		const storage = `${server.baseURL}/services/${project}/web/settings?part=storage`;
		const redeploy = async (live: number) => {
			await (await inAppMenu(page, 'Redeploy')).click();
			const ask = page.getByRole('dialog', { name: `Redeploy ${project}/web?` });
			await ask.getByRole('button', { name: 'Redeploy' }).click();
			await expect.poll(() => server.query<{ n: number }>(`SELECT count(*) AS n FROM deploys WHERE status = 'succeeded'`)[0].n, { timeout: 180_000 }).toBe(live);
		};
		/** Saves the copies and workers as the form holds them, deploys and reads what runs. */
		const saveProcesses = async (live: number, running: string) => {
			await page.getByRole('button', { name: 'Save copies and workers' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Saved for the next deploy' }).first()).toBeVisible({ timeout: 30_000 });
			await redeploy(live);
			await page.goto(`${server.baseURL}/services/${project}/web`);
			await expect(page.locator('main')).toContainText(running, { timeout: 90_000 });
			await page.goto(url);
		};
		await page.goto(url);
		await page.getByLabel('Copies of the app (web)').fill('2');
		await page.getByRole('button', { name: 'Add a worker' }).click();
		await page.getByRole('textbox', { name: 'Name', exact: true }).last().fill('queue');
		await page.getByRole('textbox', { name: /^Command/ }).last().fill('sleep 3600');
		await saveProcesses(2, '3 of 3 running');

		// A volume the app writes to allows one copy of each process.
		await page.getByLabel('Copies of the app (web)').fill('1');
		await page.getByRole('button', { name: 'Save copies and workers' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved for the next deploy' }).first()).toBeVisible({ timeout: 30_000 });
		await page.goto(storage);
		await page.getByLabel('Volume name').fill('data');
		await page.locator('form').filter({ hasText: 'Add volume' }).getByLabel('Path in the container').fill('/data');
		await page.getByRole('button', { name: 'Add volume' }).click();
		await page.getByRole('button', { name: /^Save storage/ }).click();
		await expect(page.getByText('Saved. The new mounts apply at the next deploy.').first()).toBeVisible({ timeout: 30_000 });
		await redeploy(3);
		await page.goto(`${server.baseURL}/services/${project}/web`);
		await expect(page.locator('main')).toContainText('2 of 2 running', { timeout: 90_000 });

		await folderTarget(page, server);
		await page.goto(storage);
		const backups = page.getByTestId('volume-backups');
		await backups.getByRole('button', { name: /^Back up now, keeping it running/ }).click();
		await expect.poll(latest(server, 'volume_backups', 'error'), { timeout: 120_000 }).toBe('verified');
		await page.goto(storage);
		await backups.getByRole('button', { name: /^Copies/ }).click();
		await backups.getByRole('button', { name: /^Restore/ }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Restore into a new volume' }).click();
		await refreshUntil(page, backups, 'Restored and ready', 120_000);
	} finally {
		await server.stop();
	}
});
