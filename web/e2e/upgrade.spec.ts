import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployGetFixture, mockAction, mockActionError, mockServiceDetail, mockServices, serviceFixture, stageRows } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0042, D: a database's upgrade to the next major version and the way back. All of it needs Docker, so it is mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const LONG = 'database: a_database_with_a_very_long_name_that_has_no_break_anywhere_at_all';
const LOSSES = ['user or role: reporting', LONG];
const db = {
	service: 'shop/db',
	engine: 'postgres',
	version: '17',
	upgrade_to: '18',
	host: 'db',
	port: 5432,
	image: 'postgres:17',
	url: 'postgres://app:<password>@db:5432/app',
	password_variable: 'DB_PASSWORD',
	created_at: '2026-01-01T00:00:00Z',
	timezone: 'UTC',
	keep: 7
};
const FACTS = ['The database is down from the start of the upgrade to its end.', 'If the upgrade fails, version 17 starts again on its unchanged volume.'];
const UNDO = ['Everything written since 2026-12-03 is in the volume of version 18, which is kept, not in that of version 17.', 'Users removed since come back with the passwords they had.'];
const after = { ...db, version: '18', upgrade_to: undefined, undo_to: '17', undo_since: '2026-12-03T10:00:00Z', undo_notes: UNDO };
const backups = { engine: 'postgres', keep: 7, backups: [], restores: [], restore_test_days: 0, target: false };
const checked = { service: 'shop/db', from: '17', to: '18', image: 'postgres:18', problems: [], facts: FACTS, losses: LOSSES, notes: ['The size is not known without a backup.'] };

async function open(page: Page, server: TestServer, admin: Admin, database: object = db) {
	await mockAction(page, 'databases.list', { databases: [database], engines: [] });
	await mockAction(page, 'backups.list', backups);
	await mockAction(page, 'databases.pooler_get', { service: 'shop/db', present: false, direct_url: 'x', update_available: false, applied: false, direct_holders: [], pooled_holders: [] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/databases/shop/db`);
}
const card = (page: Page) => page.getByTestId('upgrade');
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();
const bodies = (page: Page, name: string) => {
	const seen: { body: Record<string, unknown>; confirm?: string }[] = [];
	page.on('request', (r) => r.url().endsWith(`/actions/${name}`) && seen.push({ body: r.postDataJSON(), confirm: r.headers()['x-confirm'] }));
	return seen;
};

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(page.viewportSize()!.width);
}

test('the check comes first: problems say why not, and offer nothing to start', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await expect(card(page)).toContainText('PostgreSQL, version 17 now. Version 18 is offered.');
	await mockAction(page, 'databases.upgrade_check', { ...checked, problems: ['the database is not running', 'not enough free disk space'], losses: [] });
	await page.getByRole('button', { name: 'Check what an upgrade would do' }).click();
	await expect(status(page)).toContainText('not possible yet, for 2 reasons');
	const result = card(page).getByRole('heading', { name: 'An upgrade is not possible yet' });
	await expect(result).toBeFocused();
	await expect(result).toBeInViewport();
	await expect(card(page)).toContainText('not enough free disk space');
	await expect(page.getByRole('button', { name: /Upgrade to|Try it/ })).toHaveCount(0);
	await mockActionError(page, 'databases.upgrade_check', 409, 'conflict', 'the version of this database is not known');
	await page.getByRole('button', { name: 'Check again' }).click();
	await expect(alert(page)).toContainText('is not known');
	await expect(alert(page)).toBeFocused();
	await sound(page, 'a refused check');
});

test('a failed try stays visible when a later check says an upgrade is not possible', async ({ page, server, admin }) => {
	await open(page, server, admin, { ...db, try_failed: { version: '18', state: 'failed', detail: 'a table did not load', finished_at: '2026-12-02T10:00:00Z' } });
	await mockAction(page, 'databases.upgrade_check', { ...checked, problems: ['the database is not running'], losses: [] });
	await page.getByRole('button', { name: 'Check what an upgrade would do' }).click();
	await expect(card(page).getByRole('heading', { name: 'An upgrade is not possible yet' })).toBeVisible();
	await expect(card(page)).toContainText('The last try of version 18');
	await expect(card(page)).toContainText('a table did not load');
});

test('nothing is ticked, the try comes first, and the confirmation says what happens', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mockAction(page, 'databases.upgrade_check', checked);
	await page.getByRole('button', { name: 'Check what an upgrade would do' }).click();
	for (const l of LOSSES) await expect(page.getByRole('checkbox', { name: l })).not.toBeChecked();
	await expect(page.getByRole('checkbox', { name: 'Upgrade without a try' })).not.toBeChecked();
	await expect(card(page)).toContainText('No try of version 18 has passed');
	await expect(card(page)).toContainText('The size is not known without a backup.');
	await expect(card(page).getByRole('heading', { name: 'An upgrade is possible' })).toBeFocused();
	await expect(card(page).getByRole('heading', { name: 'An upgrade is possible' })).toBeInViewport();

	await mockAction(page, 'databases.upgrade_try', { service: 'shop/db', job: 4, status: 'queued' });
	await page.getByRole('button', { name: 'Try it (no downtime)' }).click();
	await expect(status(page)).toContainText('Try queued (job 4). The live database is not touched.');

	const sent = bodies(page, 'databases.upgrade');
	const go = page.getByRole('button', { name: 'Upgrade to version 18' });
	await go.click();
	await expect(alert(page)).toContainText('The upgrade was not started.');
	await expect(alert(page)).toContainText('Tick every line');
	await expect(alert(page)).toContainText('try it first');
	await expect(page.getByRole('dialog')).toHaveCount(0);
	for (const l of LOSSES) await page.getByRole('checkbox', { name: l }).check();
	await page.getByRole('checkbox', { name: 'Upgrade without a try' }).check();
	await sound(page, 'the losses');

	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 320, height: 800 });
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	// A table gives way to its cards a frame after the width changed.
	await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth), { message: '320 px with 200 % text' }).toBeLessThanOrEqual(320);
	await go.click();
	const ask = page.getByRole('dialog', { name: 'Upgrade shop/db to version 18?' });
	for (const f of FACTS) await expect(ask).toContainText(f);
	await expect(ask).toContainText('No try of version 18 has passed in the last 7 days.');
	expect(await ask.evaluate((e) => e.scrollWidth - e.clientWidth), 'the dialog').toBeLessThanOrEqual(0);
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Nothing was changed.');
	expect(sent).toHaveLength(0);
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await page.setViewportSize(size);

	await mockAction(page, 'databases.upgrade', { service: 'shop/db', from: '17', to: '18', deploy: 6, job: 8, status: 'queued', note: 'The old volume is kept.\nOn a small server this takes long.' });
	await go.click();
	await ask.getByRole('textbox').fill('shop/db');
	await ask.getByRole('button', { name: 'Upgrade to version 18' }).click();
	await expect(status(page)).toContainText('queued as deploy #6. It has not happened yet');
	await expect(status(page)).toBeFocused();
	const notes = card(page).getByRole('list', { name: 'Notes on the change of version' }).getByRole('listitem');
	await expect(notes).toHaveText(['The old volume is kept.', 'On a small server this takes long.']);
	await expect(page.getByRole('link', { name: 'Follow deploy #6' })).toHaveAttribute('href', '/services/shop/db/deploys/6');
	expect(sent[0].body).toEqual({ service: 'shop/db', skip_try: true, accept: LOSSES });
});

test('the way back says what stays behind before it asks', async ({ page, server, admin }) => {
	await open(page, server, admin, after);
	for (const l of UNDO) await expect(card(page)).toContainText(l);
	await expect(page.getByRole('button', { name: 'Check what an upgrade would do' })).toHaveCount(0);
	const sent = bodies(page, 'databases.upgrade_undo');
	await mockAction(page, 'databases.upgrade_undo', { service: 'shop/db', from: '18', to: '17', deploy: 7, job: 9, status: 'queued', note: 'Data written since is in the other volume.' });
	await page.getByRole('button', { name: 'Go to version 17' }).click();
	const ask = page.getByRole('dialog', { name: 'Go to version 17 of shop/db?' });
	for (const l of UNDO) await expect(ask).toContainText(l);
	await expect(ask).toContainText('No backup is made first.');
	await ask.getByRole('textbox').fill('shop/db');
	await ask.getByRole('button', { name: 'Go to version 17' }).click();
	await expect(status(page)).toContainText('queued as deploy #7. It has not happened yet: follow that deploy. Read the notes below.');
	await expect(card(page).getByRole('list', { name: 'Notes on the change of version' })).toContainText('Data written since is in the other volume.');
	expect(sent).toHaveLength(1);
	const again = page.getByRole('button', { name: 'Go to version 17' });
	await expect(again).toHaveAccessibleDescription(/Everything written since [^]*come back[^]*No backup is made first\./);
	await expect(again).toHaveAttribute('aria-disabled', 'true');
	await sound(page, 'the way back');
});

test('a confirmation taller than the screen opens at its top; Refresh says how the restore test is', async ({ page, server, admin }) => {
	await open(page, server, admin, after);
	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 320, height: 400 });
	await page.getByRole('button', { name: 'Go to version 17' }).click();
	const ask = page.getByRole('dialog');
	await expect(ask.getByRole('heading')).toBeFocused();
	await expect(ask.getByRole('heading')).toBeInViewport();
	expect(await ask.evaluate((e) => e.scrollTop)).toBe(0);
	await page.keyboard.press('Escape');
	await page.setViewportSize({ width: 1280, height: 1600 });
	await page.getByRole('button', { name: 'Go to version 17' }).click();
	await expect(ask.getByRole('button', { name: 'Cancel' })).toBeFocused();
	await page.keyboard.press('Escape');
	await page.setViewportSize(size);
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(status(page)).toContainText('Updated. 0 backups. Restore never tested.');
});

test('a queued or running change offers nothing and links its deploy; a try that failed is said with its version', async ({ page, server, admin }) => {
	const going = { ...db, upgrade_to: undefined, upgrade: { kind: 'upgrade', state: 'running', version: '18', deploy: 6 } };
	await open(page, server, admin, going);
	await expect(card(page)).toContainText('An upgrade to version 18 is running: the database is down until it ends.');
	await expect(card(page).getByRole('link', { name: 'Follow deploy #6' })).toHaveAttribute('href', '/services/shop/db/deploys/6');
	await expect(card(page).getByRole('button')).toHaveCount(0);
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(status(page)).toContainText('Updated. The upgrade to version 18 is running. 0 backups.');
	await mockAction(page, 'databases.list', { databases: [{ ...db, try_failed: { version: '18', state: 'failed', detail: 'a table did not load', finished_at: '2026-12-02T10:00:00Z' } }], engines: [] });
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(status(page)).toContainText('The upgrade to version 18 is no longer queued or running; the database is version 17 now.');
	await expect(card(page)).toContainText(/The last try of version 18 failed .*2026.*: a table did not load/);
	await mockAction(page, 'databases.upgrade_check', { ...checked, losses: [], try: { id: 3, state: 'not_run', started_at: '2026-12-02T10:00:00Z', finished_at: '2026-12-02T11:00:00Z', detail: 'not enough memory' } });
	await page.getByRole('button', { name: 'Check what an upgrade would do' }).click();
	await expect(card(page)).toContainText(/The last try of version 18 did not run [^]*not enough memory/);
	await expect(card(page)).not.toContainText('a table did not load');
	await sound(page, 'a failed try');
});

test('a database that accepted a wrong password says so on its page and its service page, outside any live region', async ({ page, server, admin }) => {
	const open_ = serviceFixture({ project: 'shop', name: 'db', database: true, database_open: true, needs_attention: 'versions_kept' });
	await mockServices(page, [open_]);
	await mockServiceDetail(page, open_);
	await open(page, server, admin);
	const banner = page.getByTestId('database-open');
	await expect(banner).toContainText('Urgent: This database accepted a wrong password over the network');
	await expect(banner).toContainText('Correct them inside the database, then deploy it again.');
	await expect(page.locator('[role="alert"] [data-testid="database-open"], [role="status"] [data-testid="database-open"], [aria-live] [data-testid="database-open"]')).toHaveCount(0);
	await sound(page, 'an open database');
	await page.goto(`${server.baseURL}/services/shop/db`);
	await expect(banner).toContainText('Urgent: This database accepted a wrong password over the network');
	// its own field: it stands beside versions_kept
	await expect(page.getByTestId('needs-attention')).toContainText('a database helper could not be removed');
	await sound(page, 'an open database service');
});

test('a database that could not be checked says so on its page and its service page', async ({ page, server, admin }) => {
	const unchecked = serviceFixture({ project: 'shop', name: 'db', database: true, database_unchecked: true });
	await mockServices(page, [unchecked]);
	await mockServiceDetail(page, unchecked);
	await open(page, server, admin);
	const banner = page.getByTestId('database-unchecked');
	await expect(banner).toContainText('Whether this database refuses a wrong password could not be checked yet.');
	await expect(page.getByTestId('database-open')).toHaveCount(0);
	await sound(page, 'an unchecked database');
	await page.goto(`${server.baseURL}/services/shop/db`);
	await expect(banner).toContainText('Whether this database refuses a wrong password could not be checked yet.');
});

test('a member is told who can do it, and is offered nothing', async ({ page, server, admin }) => {
	await page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['databases.list', 'backups.list', 'system.info'] } });
	});
	await open(page, server, admin, { ...after, upgrade_to: '19' });
	await expect(card(page)).toContainText('need a signed-in administrator. An API token cannot do it either.');
	await expect(card(page).getByRole('button')).toHaveCount(0);
});

test('the deploy shows the copy of the data with its time so far, and no percentage', async ({ page, server, admin }) => {
	const stages = stageRows('stop_first', 4).map((s, i) => (i === 4 ? { ...s, stage: 'convert' } : s));
	await mockAction(page, 'deploys.get', deployGetFixture({ deploy: { stage: 'convert', strategy: 'stop_first' }, stages, progress: null }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/deploys/3`);
	await expect(page.getByTestId('stage-convert')).toContainText('Copy the data into the new version');
	const line = page.getByTestId('convert-progress');
	await expect(line).toContainText(/Copying the data into the new version: \d+ (min|s).* so far at the last check\. The database is down/);
	await expect(line).not.toContainText('%');
});

test('the way back names the version that was confirmed; another one is asked about again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await open(page, server, admin, after);
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/databases.upgrade_undo', async (r) => {
		// The database has changed by the time the page reads it again.
		await mockAction(page, 'databases.list', { databases: [{ ...after, undo_to: '16' }], engines: [] });
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'version_changed', message: 'The way back now leads to version 16' } }) });
	});
	await page.getByRole('button', { name: 'Go to version 17' }).click();
	const ask = page.getByRole('dialog', { name: 'Go to version 17 of shop/db?' });
	await ask.getByRole('textbox').fill('shop/db');
	await ask.getByRole('button', { name: 'Go to version 17' }).click();
	const again = page.getByRole('dialog', { name: 'Go to version 16 of shop/db?' });
	await expect(again).toContainText('The way back now leads to version 16');
	expect(sent).toEqual([{ service: 'shop/db', to: '17' }]);
});
