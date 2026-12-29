import { mkdirSync } from 'node:fs';
import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, seedService, serviceFixture } from './seed';

// Plan 0057 L6: "Load a dump" and "Load files". The server's answers are given here: a test server has no Docker.
// SHOW_DIR=<folder> keeps a picture of each state.
test.use({ storageState: { cookies: [], origins: [] } });

const SHOW = process.env.SHOW_DIR;
async function picture(page: Page, name: string) {
	if (!SHOW) return;
	mkdirSync(SHOW, { recursive: true });
	await page.screenshot({ path: `${SHOW}/${name}-${test.info().project.name}.png`, fullPage: !(await page.locator('dialog[open]').count()) });
}
async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(page.viewportSize()!.width);
	expect(await page.evaluate(() => [...document.querySelectorAll('dialog[open]')].every((d) => d.scrollWidth <= d.clientWidth)), `the dialog scrolls sideways on ${what}`).toBe(true);
}
const AT = '2026-12-29T10:00:00.000Z';
const db = (engine: string) => ({ service: 'shop/db', engine, image: 'x', host: 'db', port: 5432, db_name: 'shop', user: 'shop', url: `${engine}://shop:***@db/shop`, password_variable: 'PASSWORD', keep: 7, created_at: AT });
const backups = { service: 'shop/db', target: true, keep: 7, restores: [], backups: [{ id: 14, state: 'verified', kind: 'pre_restore', started_at: AT, stored_bytes: 1200000 }] };
const ready = { upload: 'u1', state: 'ready', name: 'shop.pgc', bytes: 9, format: 'pg_custom', mine: true, created_at: AT };
const loaded = (over: Record<string, unknown>) => ({ ...ready, finished_at: AT, ...over });

type Sent = { name: string; body: Record<string, unknown> };
async function fake(page: Page, engine: string, load: { now?: Record<string, unknown> }, findings: Record<string, unknown> = {}) {
	const sent: Sent[] = [];
	page.on('request', (r) => r.url().includes('/actions/') && sent.push({ name: r.url().split('/').pop()!, body: r.postDataJSON() }));
	await mockAction(page, 'databases.list', { databases: [db(engine)], engines: [] });
	await mockAction(page, 'backups.list', backups);
	await mockAction(page, 'services.list', { services: ['db', 'web', 'worker'].map((name) => serviceFixture({ project: 'shop', name })) });
	await mockAction(page, 'projects.links', { project: 'shop', links: [{ from: 'web', to: 'db', names: ['DATABASE_URL'] }], unread: [] });
	await mockAction(page, 'loads.begin', { upload: 'u1' });
	await mockAction(page, 'loads.cancel', {});
	await page.route('**/api/v1/actions/loads.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: load.now ? { load: load.now } : {} }) }));
	await page.route('**/api/v1/loads/u1', (r) => {
		load.now = { ...ready, findings };
		return r.fulfill({ contentType: 'application/json', body: '{}' });
	});
	await page.route('**/api/v1/actions/databases.load', (r) => {
		load.now = { ...ready, state: 'running', stage: 'loading', job: 41 };
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { job: 41, service: 'shop/db' } }) });
	});
	return sent;
}
const FILE = { name: 'shop.pgc', mimeType: 'application/octet-stream', buffer: Buffer.from('PGDMPdata') };
const dialog = (page: Page) => page.locator('dialog[open]');

async function choose(page: Page, label = 'Dump file', button = 'Load a dump') {
	await page.getByRole('button', { name: button }).click();
	await expect(dialog(page)).toBeVisible();
	await expect(dialog(page).getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/loading-data\/$/);
	await dialog(page).getByLabel(label).setInputFiles(FILE);
}

test('a Postgres dump: choose, check, type the name, queued and not said as done', async ({ page, server, admin }) => {
	const load: { now?: Record<string, unknown> } = {};
	const sent = await fake(page, 'postgres', load, { version: '17.2', unpacked: 48_000_000, tables: ['customers', 'orders'], warnings: ['The dump names roles that are not in this database: legacy_app.'] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await page.getByRole('button', { name: 'Load a dump' }).click();
	await expect(dialog(page)).toContainText('pg_dump -Fc');
	await sound(page, 'choose a file');
	await picture(page, 'db-1-choose');
	// nothing chosen: said, and focused
	await dialog(page).getByRole('button', { name: 'Upload and check' }).press('Enter');
	await expect(dialog(page).getByRole('alert')).toBeFocused();
	await dialog(page).getByLabel('Dump file').setInputFiles(FILE);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).press('Enter');
	await expect(page.getByRole('heading', { name: 'The file was checked' })).toBeFocused();
	await expect(dialog(page)).toContainText('Everything in shop/db is replaced by the file.');
	await expect(dialog(page)).toContainText('legacy_app');
	await expect(dialog(page).getByRole('group', { name: 'Apps that use this database' })).toHaveCount(0);
	await sound(page, 'the checked file');
	await picture(page, 'db-2-checked');
	await dialog(page).getByRole('button', { name: 'Load the dump' }).click();
	await expect(dialog(page).getByRole('alert')).toContainText('Type shop/db exactly');
	await dialog(page).getByLabel('Type shop/db to confirm').fill('shop/db');
	await dialog(page).getByRole('button', { name: 'Load the dump' }).click();
	await expect(dialog(page)).toHaveCount(0);
	await expect(page.locator('main')).toContainText('It has not happened yet');
	await expect(page.getByTestId('load-status')).toContainText('Loading the file.');
	await expect(page.getByRole('button', { name: 'Load a dump' })).toHaveAttribute('aria-disabled', 'true');
	await sound(page, 'a load that runs');
	await picture(page, 'db-3-running');
	expect(sent.find((s) => s.name === 'databases.load')?.body).toEqual({ service: 'shop/db', upload: 'u1' });
	// a finished load is never given up by the dialog
	expect(sent.filter((s) => s.name === 'loads.cancel')).toHaveLength(0);
});

test('MySQL: the apps that use it are ticked, and closing the dialog gives the file up', async ({ page, server, admin }) => {
	const load: { now?: Record<string, unknown> } = {};
	const sent = await fake(page, 'mysql', load, { version: '8.4', tables: ['orders'] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	const apps = dialog(page).getByRole('group', { name: 'Apps that use this database' });
	await expect(apps.getByRole('checkbox', { name: 'shop/web' })).toBeChecked();
	await expect(apps.getByRole('checkbox', { name: 'shop/worker' })).not.toBeChecked();
	await sound(page, 'the apps to stop');
	await picture(page, 'db-4-apps');
	await apps.getByRole('checkbox', { name: 'shop/web' }).uncheck();
	await dialog(page).getByLabel('Type shop/db to confirm').fill('shop/db');
	await dialog(page).getByRole('button', { name: 'Load the dump' }).click();
	await expect(dialog(page).getByRole('alert')).toContainText('Tick the apps');
	await page.keyboard.press('Escape');
	await expect(dialog(page)).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Load a dump' })).toBeFocused();
	await expect.poll(() => sent.filter((s) => s.name === 'loads.cancel').map((s) => s.body)).toEqual([{ upload: 'u1' }]);
});

test('a file that is refused: the reason, and the choice again', async ({ page, server, admin, problems }) => {
	await fake(page, 'postgres', {});
	const why = 'the dump chooses or changes a database: make a dump of one database';
	await page.route('**/api/v1/loads/u1', (r) => r.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'load_refused', message: why } }) }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(dialog(page).getByRole('alert')).toHaveText(why);
	await expect(dialog(page).getByRole('alert')).toBeFocused();
	await sound(page, 'a refused file');
	await picture(page, 'db-10-refused');
	// the browser's own line about the 400 that was asked for here
	problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('/api/v1/loads/u1')));
});

test('the upload shows how far it is', async ({ page, server, admin }) => {
	await fake(page, 'postgres', {});
	let release = () => {};
	await page.route('**/api/v1/loads/u1', async (r) => {
		await new Promise<void>((done) => (release = done));
		await r.abort().catch(() => {});
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(dialog(page).locator('progress')).toBeVisible();
	await sound(page, 'sending');
	await picture(page, 'db-5-sending');
	await dialog(page).getByRole('button', { name: 'Cancel the upload' }).click();
	release();
	await expect(dialog(page)).toHaveCount(0);
});

const results: [string, string, Record<string, unknown>, string[]][] = [
	['db-6-done', 'redis', loaded({ state: 'done', outside: { port: 6380 }, result: { keys: 1520, expired: 3, append_only_was_on: true } }), ['was loaded', '1520 keys', '3 had expired', 'append-only file was switched on by hand', 'port 6380']],
	['db-7-done-accounts', 'postgres', loaded({ state: 'done', result: { tables: 4, new_accounts: ['evil'], new_databases: ['other'] } }), ['New accounts: evil', 'New databases: other', 'Remove what you did not expect']],
	['db-8-incomplete', 'mysql', loaded({ state: 'incomplete', message: 'The file could not be loaded at line 812. The database is incomplete.', pre_backup: 14, stopped: [{ service: 2, ref: 'shop/web' }] }), ['The database is incomplete', 'Put back the backup from', 'Left stopped by the load: shop/web', 'Start them anyway']],
	['db-9-failed', 'postgres', loaded({ state: 'failed', message: 'The file holds tables and none is there after loading it. Nothing was changed.' }), ['failed', 'none is there']]
];
for (const [name, engine, load, says] of results) {
	test(`how a load went is said on the page: ${name}`, async ({ page, server, admin }) => {
		await fake(page, engine, { now: load });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/databases/shop/db`);
		for (const text of says) await expect(page.locator('#backups, main').first()).toContainText(text);
		await sound(page, name);
		await picture(page, name);
	});
}

test('files into a volume: the names, the folder to leave out and the owner', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 80 });
	const load: { now?: Record<string, unknown> } = {};
	const volume = { name: 'uploads', mount_path: '/var/www/uploads', keep: 7 };
	await mockAction(page, 'volumes.list', { service: 'shop/web', target: true, volumes: [volume] });
	await mockAction(page, 'loads.begin', { upload: 'u1' });
	await mockAction(page, 'loads.cancel', {});
	await page.route('**/api/v1/actions/loads.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: load.now ? { load: load.now } : {} }) }));
	await page.route('**/api/v1/loads/u1', (r) => {
		load.now = { ...ready, name: 'files.tar.gz', findings: { volume: { names: ['uploads/', 'uploads/2026/', 'uploads/2026/logo.png'], entries: 214, bytes: 9_000_000, top: 'uploads', owner: '33:33' } } };
		return r.fulfill({ contentType: 'application/json', body: '{}' });
	});
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/volumes.load', (r) => {
		sent.push(r.request().postDataJSON());
		load.now = loaded({ name: 'files.tar.gz', state: 'done' });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { job: 42, service: 'shop/web', status: 'queued' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings`);
	await page.waitForLoadState('networkidle');
	await callAction(page, server, 'services.set_volumes', { service: 'shop/web', volumes: [{ kind: 'volume', name: 'uploads', target: '/var/www/uploads' }] });
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=storage`);
	await page.getByRole('button', { name: /Load files/ }).click();
	await sound(page, 'choose an archive');
	await picture(page, 'volume-1-choose');
	await dialog(page).getByLabel('Archive file').setInputFiles({ ...FILE, name: 'files.tar.gz' });
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(dialog(page)).toContainText('214 entries');
	await expect(dialog(page).getByRole('checkbox', { name: /Leave out the folder uploads/ })).toBeChecked();
	await expect(dialog(page).getByRole('radio', { name: 'Like the volume now (33:33)' })).toBeChecked();
	await sound(page, 'the checked archive');
	await picture(page, 'volume-2-checked');
	await dialog(page).getByRole('button', { name: 'Load into a new volume' }).click();
	await expect(page.getByTestId('load-status')).toContainText('not in use until you switch');
	await sound(page, 'files loaded');
	await picture(page, 'volume-3-done');
	expect(sent).toEqual([{ service: 'shop/web', upload: 'u1', strip_top: true, owner: 'volume' }]);
});
