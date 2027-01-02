import { mkdirSync } from 'node:fs';
import type { Page, Route } from '@playwright/test';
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

/** An example file that fits the engine, for the dialogs and their pictures. */
const DUMPS: Record<string, [name: string, format: string]> = { postgres: ['shop.pgc', 'pg_custom'], mysql: ['shop.sql', 'mysql_sql'], mongodb: ['shop.archive', 'mongo_archive'], redis: ['dump.rdb', 'redis_rdb'] };
const MB = 1_000_000;
const example = (name: string) => ({ name, mimeType: 'application/octet-stream', buffer: Buffer.alloc(12 * MB, 'PGDMP') });
let dump = 'postgres';

type Sent = { name: string; body: Record<string, unknown> };
async function fake(page: Page, engine: string, load: { now?: Record<string, unknown> }, findings: Record<string, unknown> = {}) {
	const sent: Sent[] = [];
	dump = engine;
	const [name, format] = DUMPS[engine];
	const of = (l: Record<string, unknown>) => ({ ...l, name, format, bytes: 12 * MB });
	page.on('request', (r) => r.url().includes('/actions/') && sent.push({ name: r.url().split('/').pop()!, body: r.postDataJSON() }));
	await mockAction(page, 'databases.list', { databases: [db(engine)], engines: [] });
	await mockAction(page, 'backups.list', backups);
	await mockAction(page, 'services.list', { services: ['db', 'web', 'worker'].map((name) => serviceFixture({ project: 'shop', name })) });
	await mockAction(page, 'projects.links', { project: 'shop', links: [{ from: 'web', to: 'db', names: ['DATABASE_URL'] }], unread: [] });
	await mockAction(page, 'loads.begin', { upload: 'u1' });
	await mockAction(page, 'loads.cancel', {});
	await page.route('**/api/v1/actions/loads.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: load.now ? { load: of(load.now) } : {} }) }));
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
const dialog = (page: Page) => page.locator('dialog[open]');

async function choose(page: Page, label = 'Dump file', button = 'Load a dump') {
	await page.getByRole('button', { name: button }).click();
	await expect(dialog(page)).toBeVisible();
	await expect(dialog(page).getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/loading-data\/$/);
	await dialog(page).getByLabel(label).setInputFiles(example(DUMPS[dump][0]));
}

test('a Postgres dump: choose, check, type the name, queued and not said as done', async ({ page, server, admin }) => {
	const load: { now?: Record<string, unknown> } = {};
	const sent = await fake(page, 'postgres', load, { version: '17.2', tables: ['customers', 'orders'], warnings: ['The dump names roles that are not in this database: legacy_app.'] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await page.getByRole('button', { name: 'Load a dump' }).click();
	await expect(dialog(page)).toContainText('pg_dump -Fc');
	await sound(page, 'choose a file');
	await picture(page, 'db-1-choose');
	// nothing chosen: said, and focused
	await dialog(page).getByRole('button', { name: 'Upload and check' }).press('Enter');
	await expect(dialog(page).getByLabel('Dump file')).toBeFocused();
	await expect(dialog(page).getByLabel('Dump file')).toHaveAttribute('aria-invalid', 'true');
	await expect(dialog(page).getByLabel('Dump file')).toHaveAccessibleDescription('Choose a file that is not empty.');
	await dialog(page).getByLabel('Dump file').setInputFiles(example('shop.pgc'));
	await expect(dialog(page).getByLabel('Dump file')).not.toHaveAttribute('aria-invalid', 'true');
	await dialog(page).getByRole('button', { name: 'Upload and check' }).press('Enter');
	await expect(page.getByRole('heading', { name: 'The file was checked' })).toBeFocused();
	await expect(dialog(page)).toContainText('Everything in shop/db is replaced by the file.');
	await expect(dialog(page)).toContainText('legacy_app');
	await expect(dialog(page).getByRole('group', { name: 'Apps that use this database' })).toHaveCount(0);
	await expect(dialog(page).getByText(/Its size when unpacked is not known/)).toBeVisible();
	await sound(page, 'the checked file');
	await picture(page, 'db-2-checked');
	await dialog(page).getByRole('button', { name: 'Load the dump' }).click();
	const name = dialog(page).getByLabel('Type shop/db to confirm');
	await expect(name).toBeFocused();
	await expect(name).toHaveAttribute('aria-invalid', 'true');
	await expect(name).toHaveAccessibleDescription(/Type shop\/db exactly/);
	await name.fill('shop/db');
	await expect(name).not.toHaveAttribute('aria-invalid', 'true');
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
	const sent = await fake(page, 'mysql', load, { version: '8.4', unpacked: 12 * MB, tables: ['orders'] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	const apps = dialog(page).getByRole('group', { name: 'Apps that use this database' });
	await expect(apps.getByRole('checkbox', { name: 'shop/web' })).toBeChecked();
	await expect(apps.getByRole('checkbox', { name: 'shop/worker' })).not.toBeChecked();
	await expect(dialog(page).getByText(/size when unpacked/)).toHaveCount(0);
	await sound(page, 'the apps to stop');
	await picture(page, 'db-4-apps');
	await apps.getByRole('checkbox', { name: 'shop/web' }).uncheck();
	await dialog(page).getByLabel('Type shop/db to confirm').fill('shop/db');
	await dialog(page).getByRole('button', { name: 'Load the dump' }).click();
	await expect(apps).toHaveAccessibleDescription(/Tick the apps/);
	await expect(apps).toBeFocused();
	await page.keyboard.press('Escape');
	await page.getByRole('button', { name: 'Stop the upload' }).click();
	await expect(dialog(page)).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Load a dump' })).toBeFocused();
	await expect.poll(() => sent.filter((s) => s.name === 'loads.cancel').map((s) => s.body)).toEqual([{ upload: 'u1' }]);
});

test('a file that is refused: the reason, and the choice again with no file', async ({ page, server, admin, problems }) => {
	const sent = await fake(page, 'postgres', {});
	let puts = 0;
	page.on('request', (r) => r.method() === 'PUT' && puts++);
	const why = 'the dump chooses or changes a database: make a dump of one database';
	await page.route('**/api/v1/loads/u1', (r) => r.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'load_refused', message: why } }) }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(dialog(page).getByRole('alert')).toContainText('The dump chooses or changes a database');
	await expect(dialog(page).getByRole('alert')).toHaveClass(/(^| )error( |$)/);
	await expect(dialog(page).getByRole('alert')).toBeFocused();
	await sound(page, 'a refused file');
	await picture(page, 'db-10-refused');
	// what the input shows is what would be sent: nothing
	await expect(dialog(page).getByLabel('Dump file')).toHaveValue('');
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(dialog(page).getByLabel('Dump file')).toHaveAccessibleDescription('Choose a file that is not empty.');
	expect(puts).toBe(1);
	// given up without a word: nobody cancelled anything
	await expect.poll(() => sent.filter((s) => s.name === 'loads.cancel').map((s) => s.body)).toEqual([{ upload: 'u1' }]);
	await page.keyboard.press('Escape');
	await expect(dialog(page)).toHaveCount(0);
	await expect(page.getByText(/Upload cancelled|Upload stopped/)).toHaveCount(0);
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
	await page.getByRole('button', { name: 'Stop the upload' }).click();
	await expect(dialog(page)).toHaveCount(0);
	release();
	await expect(page.locator('main')).toContainText('Upload cancelled. The file was deleted. Nothing was changed.');
});

const results: [string, string, Record<string, unknown>, string[]][] = [
	['db-6-done', 'redis', loaded({ state: 'done', outside: { port: 6380 }, result: { keys: 1520, expired: 3, append_only_was_on: true } }), ['was loaded', '1520 keys', '3 had expired', 'append-only file was switched on by hand', 'port 6380']],
	['db-7-done-accounts', 'postgres', loaded({ state: 'done', result: { tables: 4, new_accounts: ['evil'], new_databases: ['other'] } }), ['New accounts: evil', 'New databases: other', 'Remove what you did not expect']],
	['db-8-incomplete', 'mysql', loaded({ state: 'incomplete', message: 'The file could not be loaded at line 812. The database is incomplete.', pre_backup: 14, stopped: [{ service: 2, ref: 'shop/web' }] }), ['The database is incomplete', 'Put back the backup from', 'Left stopped by the load: shop/web', 'Start them anyway', 'Put back the backup']],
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
		load.now = { ...ready, name: 'files.tar.gz', format: 'tar_gz', bytes: 12 * MB, findings: { volume: { names: ['uploads/', 'uploads/2026/', 'uploads/2026/logo.png'], entries: 214, bytes: 9_000_000, top: 'uploads', owner: '33:33' } } };
		return r.fulfill({ contentType: 'application/json', body: '{}' });
	});
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/volumes.load', (r) => {
		sent.push(r.request().postDataJSON());
		load.now = loaded({ name: 'files.tar.gz', bytes: 12 * MB, state: 'done', waiting: true });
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
	await dialog(page).getByLabel('Archive file').setInputFiles(example('files.tar.gz'));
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

// ---- what the review asked for -------------------------------------------------------

const open = async (page: Page, server: { baseURL: string }) => {
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await expect(page.getByRole('button', { name: 'Load a dump' })).toBeVisible();
};
/** Holds the answers of one route until let() is called. */
async function held(page: Page, url: string, answer: (r: Route) => Promise<void> | void) {
	const gate: { let: () => void; hits: number } = { let: () => {}, hits: 0 };
	const wait = new Promise<void>((done) => (gate.let = done));
	await page.route(url, async (r) => {
		gate.hits++;
		await wait;
		await answer(r);
	});
	return gate;
}
const json = (data: unknown) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });

test('a load that succeeded says nothing about stopped apps, and a put-back ends the warning', async ({ page, server, admin }) => {
	const load: { now?: Record<string, unknown> } = { now: loaded({ state: 'done', pre_backup: 14, stopped: [{ service: 2, ref: 'shop/web' }] }) };
	await fake(page, 'mysql', load);
	await signIn(page, server, admin);
	await open(page, server);
	const status = page.getByTestId('load-status');
	await expect(status).toContainText('was loaded');
	await expect(status).toContainText('To go back to the data of before: Restore on backup 14');
	await expect(page.getByRole('button', { name: 'Start them anyway' })).toHaveCount(0);
	load.now = loaded({ state: 'incomplete', message: 'The database is incomplete.', pre_backup: 14, put_back: AT });
	await page.getByRole('button', { name: 'Refresh' }).first().click();
	await expect(status).toContainText('was put back');
	await expect(status).not.toContainText('incomplete');
	await expect(page.getByRole('button', { name: /Put back the backup/ })).toHaveCount(0);
	await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toContainText('was put back');
});

test('an incomplete load without a backup says what to do next; Refresh announces the outcome', async ({ page, server, admin }) => {
	const load: { now?: Record<string, unknown> } = { now: { ...ready, state: 'running', stage: 'loading' } };
	await fake(page, 'mysql', load);
	await signIn(page, server, admin);
	await open(page, server);
	const button = page.getByRole('button', { name: 'Load a dump' });
	// not open while one runs, and it says why
	await expect(button).toHaveAccessibleDescription(/A load is running/);
	await button.click({ force: true });
	await expect(dialog(page)).toHaveCount(0);
	load.now = loaded({ state: 'incomplete', message: 'The database is incomplete.' });
	await page.getByRole('button', { name: 'Refresh' }).first().click();
	await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toContainText('Loading shop.sql failed. The database is incomplete.');
	await expect(page.getByTestId('load-status')).toContainText('Restore an older backup, or load a whole dump again.');
});

test('Start them anyway asks first, runs once, and says which app did not start', async ({ page, server, admin, problems }) => {
	await fake(page, 'mysql', { now: loaded({ state: 'incomplete', message: 'The database is incomplete.', pre_backup: 14, stopped: [{ service: 2, ref: 'shop/web' }, { service: 3, ref: 'shop/worker' }] }) });
	const started: string[] = [];
	await page.route('**/api/v1/actions/services.start', (r) => {
		const service = r.request().postDataJSON().service as string;
		started.push(service);
		return service === 'shop/worker' ? r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'busy' } }) }) : r.fulfill(json({}));
	});
	await signIn(page, server, admin);
	await open(page, server);
	await page.getByRole('button', { name: 'Start them anyway' }).click();
	const ask = dialog(page);
	await expect(ask).toContainText('Start shop/web, shop/worker on the incomplete database shop/db?');
	await expect(ask).toContainText('They can write into half a database.');
	await expect(ask.getByRole('button', { name: 'Start them' })).toHaveClass('danger-confirm');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	expect(started).toEqual([]);
	await page.getByRole('button', { name: 'Start them anyway' }).click();
	await dialog(page).getByRole('button', { name: 'Start them' }).click();
	await expect(page.getByRole('alert')).toContainText('Not started: shop/worker (busy). Start queued for shop/web.');
	expect(started).toEqual(['shop/web', 'shop/worker']);
	problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('services.start') && !p.includes('409')));
});

test('closing while the server is asked: the id is given back and no file is sent', async ({ page, server, admin }) => {
	const sent = await fake(page, 'postgres', {});
	const begin = await held(page, '**/api/v1/actions/loads.begin', (r) => r.fulfill(json({ upload: 'u1' })));
	let puts = 0;
	page.on('request', (r) => r.method() === 'PUT' && puts++);
	await signIn(page, server, admin);
	await open(page, server);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect.poll(() => begin.hits).toBe(1);
	await page.keyboard.press('Escape');
	await expect(dialog(page)).toHaveCount(0);
	begin.let();
	await expect.poll(() => sent.filter((s) => s.name === 'loads.cancel').length).toBe(1);
	await expect(page.locator('main')).toContainText('Upload cancelled.');
	expect(puts).toBe(0);
});

test('while the load is queued the dialog stays, and says so', async ({ page, server, admin }) => {
	const sent = await fake(page, 'postgres', {});
	const queue = await held(page, '**/api/v1/actions/databases.load', (r) => r.fulfill(json({ job: 41 })));
	await signIn(page, server, admin);
	await open(page, server);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await dialog(page).getByLabel('Type shop/db to confirm').fill('shop/db');
	await expect(dialog(page).getByRole('button', { name: 'Load the dump' })).toHaveClass('danger-confirm');
	await dialog(page).getByRole('button', { name: 'Load the dump' }).click();
	await expect.poll(() => queue.hits).toBe(1);
	await expect(dialog(page)).toContainText('Queuing the load...');
	await expect(dialog(page).getByRole('button', { name: 'Cancel' })).toHaveAttribute('aria-disabled', 'true');
	await dialog(page).getByRole('button', { name: 'Cancel' }).click({ force: true });
	await page.keyboard.press('Escape');
	await page.keyboard.press('Escape');
	await expect(dialog(page)).toBeVisible();
	await picture(page, 'db-11-queuing');
	queue.let();
	await expect(dialog(page)).toHaveCount(0);
	expect(sent.filter((s) => s.name === 'loads.cancel')).toHaveLength(0);
});

test('a running upload is not lost by accident: Escape, leaving and reloading ask', async ({ page, server, admin }) => {
	const sent = await fake(page, 'postgres', {});
	const put = await held(page, '**/api/v1/loads/u1', (r) => r.abort().catch(() => {}));
	await signIn(page, server, admin);
	await open(page, server);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect.poll(() => put.hits).toBe(1);
	expect(await page.evaluate(() => !window.dispatchEvent(new Event('beforeunload', { cancelable: true }))), 'a reload is not guarded').toBe(true);
	const ask = page.locator('dialog[open]').filter({ hasText: 'Stop the upload of shop.pgc?' });
	await page.keyboard.press('Escape');
	await expect(ask).toContainText('% sent.');
	await picture(page, 'db-12-stop');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	// leaving inside the app
	await page.evaluate(() => {
		const a = document.createElement('a');
		a.href = '/settings'; // a page of the app
		a.id = 'away';
		a.textContent = 'away';
		document.querySelector('dialog[open] h2')!.after(a); // at the top, not under the pinned buttons
	});
	await page.locator('#away').click();
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(page).toHaveURL(/databases\/shop\/db/);
	expect(sent.filter((s) => s.name === 'loads.cancel')).toHaveLength(0);
	await page.locator('#away').click();
	await ask.getByRole('button', { name: 'Stop the upload' }).click();
	await expect(page).toHaveURL(/\/settings$/);
	await expect.poll(() => sent.filter((s) => s.name === 'loads.cancel').length).toBe(1);
	put.let();
});

for (const [engine, says] of [
	['mysql', ['If loading fails, the database is incomplete. Your apps stay stopped until you put the backup back.', 'To go back afterwards']],
	['postgres', ['If loading fails, nothing is changed.', 'To go back afterwards']]
] as const) {
	test(`the dialog says what a failure does and how to go back: ${engine}`, async ({ page, server, admin }) => {
		await fake(page, engine, {});
		await signIn(page, server, admin);
		await open(page, server);
		await choose(page);
		await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
		for (const text of says) await expect(dialog(page)).toContainText(text);
		const box = (await dialog(page).boundingBox())!;
		const { width } = page.viewportSize()!;
		if (width < 900) expect(Math.round(box.width), 'on a phone the dialog is as wide as the screen').toBe(width);
	});
}

test('a code that is not given: the dialog asks itself, and says that nothing was sent', async ({ page, server, admin, problems }) => {
	await fake(page, 'postgres', {});
	await page.route('**/api/v1/actions/loads.begin', (r) => r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'a session signed in with two-factor is required' } }) }));
	await signIn(page, server, admin);
	await open(page, server);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	const code = page.locator('dialog[open]').filter({ hasText: 'Loading needs a new code' });
	await expect(code).toBeVisible();
	await code.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.locator('dialog[open]').getByRole('alert')).toContainText('No code was given. Nothing was sent.');
	problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('loads.begin') && !p.includes('403')));
});

test('an archive that holds a name twice is shown', async ({ page, server, admin }) => {
	await fake(page, 'postgres', {});
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 80 });
	await mockAction(page, 'volumes.list', { service: 'shop/web', target: true, volumes: [{ name: 'uploads', mount_path: '/u', keep: 7 }] });
	const load: { now?: Record<string, unknown> } = {};
	await page.route('**/api/v1/actions/loads.get', (r) => r.fulfill(json(load.now ? { load: load.now } : {})));
	await page.route('**/api/v1/loads/u1', (r) => {
		load.now = { ...ready, name: 'f.tar', findings: { volume: { names: ['a', 'a'], entries: 2, bytes: 2, owner: '0:0' } } };
		return r.fulfill(json({}));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings`);
	await page.waitForLoadState('networkidle');
	await callAction(page, server, 'services.set_volumes', { service: 'shop/web', volumes: [{ kind: 'volume', name: 'uploads', target: '/u' }] });
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=storage`);
	await page.getByRole('button', { name: /Load files/ }).click();
	await dialog(page).getByLabel('Archive file').setInputFiles(example('f.tar'));
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(dialog(page)).toContainText('2 entries');
	await expect(dialog(page).getByRole('listitem').filter({ hasText: /^a$/ })).toHaveCount(2);
	// after the switch nothing waits any more
	load.now = loaded({ name: 'f.tar', state: 'done' });
	await page.reload();
	await expect(page.getByTestId('load-status')).toContainText('was loaded');
	await expect(page.getByTestId('load-status')).not.toContainText('until you switch');
});

test('one database does not show the load of another', async ({ page, server, admin, problems }) => {
	await fake(page, 'postgres', {});
	await mockAction(page, 'databases.list', { databases: [db('postgres'), { ...db('postgres'), service: 'shop/other' }], engines: [] });
	await page.route('**/api/v1/actions/loads.get', (r) =>
		r.request().postDataJSON().service === 'shop/db' ? r.fulfill(json({ load: loaded({ state: 'done' }) })) : r.fulfill({ status: 500, contentType: 'application/json', body: '{}' })
	);
	await signIn(page, server, admin);
	await open(page, server);
	await expect(page.getByTestId('load-status')).toContainText('was loaded');
	await page.evaluate(() => {
		const a = document.createElement('a');
		a.href = '/databases/shop/other';
		a.id = 'other';
		a.textContent = 'other';
		document.querySelector('main')!.append(a);
	});
	await page.locator('#other').click();
	await expect(page).toHaveURL(/shop\/other/);
	await expect(page.getByRole('button', { name: 'Load a dump' })).toBeVisible();
	await expect(page.getByTestId('load-status')).toHaveCount(0);
	problems.splice(0, problems.length, ...problems.filter((p) => !p.includes('loads.get') && !p.includes('500')));
});

test('a file that takes long to read is asked about until it is read', async ({ page, server, admin }) => {
	const load: { now?: Record<string, unknown> } = {};
	await fake(page, 'postgres', load);
	await page.route('**/api/v1/loads/u1', (r) => {
		load.now = { ...ready, state: 'arriving' };
		setTimeout(() => (load.now = { ...ready, findings: {} }), 2500);
		return r.fulfill(json({}));
	});
	await signIn(page, server, admin);
	await open(page, server);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(page.getByRole('heading', { name: 'The file was checked' })).toBeFocused({ timeout: 15_000 });
});

test('a checked file is not thrown away without asking: Escape and Cancel ask', async ({ page, server, admin }) => {
	const sent = await fake(page, 'postgres', {});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await choose(page);
	await dialog(page).getByRole('button', { name: 'Upload and check' }).click();
	await expect(page.getByRole('heading', { name: 'The file was checked' })).toBeFocused();
	expect(await page.evaluate(() => !window.dispatchEvent(new Event('beforeunload', { cancelable: true }))), 'a reload is not guarded').toBe(true);
	const ask = page.locator('dialog[open]').filter({ hasText: 'Stop the upload of shop.pgc?' });
	for (const way of [() => page.keyboard.press('Escape'), () => page.getByRole('button', { name: 'Cancel', exact: true }).click()]) {
		await way();
		await expect(ask).toContainText('What was sent is deleted, and nothing was changed.');
		await ask.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('heading', { name: 'The file was checked' })).toBeVisible();
	}
	expect(sent.filter((s) => s.name === 'loads.cancel')).toHaveLength(0);
	await page.getByRole('button', { name: 'Cancel', exact: true }).click();
	await ask.getByRole('button', { name: 'Stop the upload' }).click();
	await expect(dialog(page)).toHaveCount(0);
	await expect(page.locator('main')).toContainText('Upload cancelled. The file was deleted. Nothing was changed.');
	expect(sent.filter((s) => s.name === 'loads.cancel')).toHaveLength(1);
});
