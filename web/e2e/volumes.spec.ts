import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockActionError, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0042, B6: the volume backups of a service. Copies and switches need Docker, so the volume actions are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const LONG = 'uploads-and-every-other-file-of-the-app-without-a-break';
const copy = { id: 4, kind: 'manual', mode: 'live', state: 'verified', label: 'Stored correctly. Files that changed during the copy may be missing.', raw_bytes: 2048, started_at: '2026-12-01T03:00:00Z' };
const volume = {
	name: 'data',
	mount_path: '/data',
	keep: 7,
	schedule: '0 3 * * *',
	timezone: 'UTC',
	mode: 'stop',
	max_minutes: 30,
	paused: 'the last copy did not finish within 30 minutes.',
	last_backup: { ...copy, warning: 'This copy is much smaller than the one before.' },
	spares: [
		{ id: 11, state: 'kept', reason: 'restore', since: '2026-11-30T03:00:00Z', size_bytes: 3 * 1024 * 1024, size_at: '2026-11-30T03:00:00Z' },
		{ id: 12, state: 'filling', reason: 'restore', since: '2026-12-01T03:00:00Z' }
	]
};
const listed = (volumes: object[], target = true) => ({ service: 'shop/web', target, volumes });

async function open(page: Page, server: TestServer, admin: Admin, out: object = listed([volume])) {
	seedService(server, { project: 'shop', name: 'web', containerPort: 80 });
	await mockAction(page, 'volumes.list', out);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings`);
	await page.waitForLoadState('networkidle');
	await callAction(page, server, 'services.set_volumes', { service: 'shop/web', volumes: [{ kind: 'volume', name: 'data', target: '/data' }] });
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=storage`);
}
const section = (page: Page) => page.getByTestId('volume-backups');
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();
const bodies = (page: Page, name: string) => {
	const seen: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith(`/actions/${name}`) && seen.push(r.postDataJSON()));
	return seen;
};

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(page.viewportSize()!.width);
}

test('a volume says what its copy is; a stop is asked first, and a schedule chooses nothing by itself', async ({ page, server, admin }) => {
	await open(page, server, admin, listed([{ name: 'data', mount_path: '/data' }]));
	await expect(section(page)).toContainText('No copy yet.');
	await expect(section(page)).toContainText('No schedule.');
	await sound(page, 'a volume without copies');

	const sent = bodies(page, 'volumes.backup');
	await mockAction(page, 'volumes.backup', { service: 'shop/web', job: 5, status: 'queued' });
	await page.getByRole('button', { name: 'Back up now, stopping the app (data)' }).click();
	const ask = page.getByRole('dialog', { name: 'Stop shop/web and copy data?' });
	await expect(ask).toContainText('How long that takes is not known yet.');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Nothing was changed.');
	expect(sent).toHaveLength(0);
	await page.getByRole('button', { name: 'Back up now, keeping it running (data)' }).click();
	await expect(status(page)).toContainText('Copy of data queued (job 5).');
	await expect(status(page)).toBeFocused();
	expect(sent[0]).toMatchObject({ mode: 'live' });

	await page.getByRole('button', { name: 'Schedule of data' }).click();
	await expect(page.getByRole('heading', { name: 'Schedule of data' })).toBeFocused();
	await expect(page.getByLabel('Stop the app')).not.toBeChecked();
	await expect(page.getByLabel('Keep it running', { exact: true })).not.toBeChecked();
	await page.getByRole('button', { name: 'Save schedule' }).click();
	await expect(page.getByLabel('Stop the app')).toBeFocused();
	await expect(page.getByLabel('Stop the app')).toHaveAccessibleDescription(/Choose Stop the app or Keep it running/);

	await page.getByLabel('Stop the app').check();
	await page.getByLabel('Schedule (cron)').fill('@daily');
	await page.getByLabel('Copies to keep').fill('3');
	const saved = bodies(page, 'volumes.schedule_set');
	await mockActionError(page, 'volumes.schedule_set', 409, 'conflict', 'a database volume is copied with stop only');
	await page.getByRole('button', { name: 'Save schedule' }).click();
	await expect(alert(page)).toContainText('copied with stop only');
	// a refusal keeps what was typed
	await expect(page.getByLabel('Copies to keep')).toHaveValue('3');
	await expect(page.getByLabel('Schedule (cron)')).toHaveValue('@daily');
	expect(saved[0]).toMatchObject({ volume: 'data', mode: 'stop', keep: 3, max_minutes: 30, schedule: '@daily' });
});

test('copies, restore, switch and delete: queued is never said as done', async ({ page, server, admin }) => {
	await mockAction(page, 'volumes.backups', { service: 'shop/web', volume: 'data', backups: [copy, { ...copy, id: 3, state: 'failed', label: undefined, error: 'it could not be read to its end' }] });
	await open(page, server, admin);
	await expect(section(page)).toContainText('may be missing');
	await expect(section(page)).toContainText('The schedule is paused');
	await expect(section(page)).toContainText('much smaller');
	await expect(page.getByTestId('spare').first()).toContainText('In use until a restored or loaded copy was switched in. It is kept');
	await expect(page.getByTestId('spare').nth(1).getByRole('button')).toHaveCount(0);
	await page.getByRole('button', { name: 'Copies of data' }).click();
	await expect(section(page)).toContainText('could not be read to its end');
	await expect(page.getByRole('button', { name: /Restore into a new volume/ })).toHaveCount(1);
	await sound(page, 'a volume with copies and volumes beside it');

	await mockAction(page, 'volumes.restore', { service: 'shop/web', job: 8, status: 'queued: the job checks the free disk space first' });
	await page.getByRole('button', { name: 'Restore into a new volume from copy 4 of data' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Restore into a new volume' }).click();
	await expect(status(page)).toContainText('Restore queued: the job checks the free disk space first (job 8). Nothing new is in use');

	const sent = bodies(page, 'volumes.switch');
	await mockAction(page, 'volumes.switch', { service: 'shop/web', deploy: 12, job: 9, status: 'queued' });
	await page.getByRole('button', { name: 'Switch to it (data, volume 11)' }).click();
	const ask = page.getByRole('dialog', { name: 'Switch data of shop/web?' });
	await expect(ask).toContainText('is stopped and started again');
	await ask.getByRole('textbox').fill('shop/web');
	await ask.getByRole('button', { name: 'Switch' }).click();
	await expect(status(page)).toContainText('queued as deploy #12. It has not happened yet');
	await expect(status(page)).toBeFocused();
	await expect(page.getByRole('link', { name: 'Follow deploy #12' })).toHaveAttribute('href', '/services/shop/web/deploys/12');
	expect(sent[0]).toMatchObject({ volume: 'data', to: 11 });

	await mockActionError(page, 'volumes.remove_kept', 409, 'conflict', 'the data of this app is being switched');
	await page.getByRole('button', { name: 'Delete volume 11 of data. Kept. In use until a restored or loaded copy was switched in.' }).click();
	const del = page.getByRole('dialog', { name: 'Delete the volume beside data?' });
	await expect(del).toContainText('Kept. In use until a restored or loaded copy was switched in. Takes about 3.0 MB');
	await del.getByRole('textbox').fill('shop/web');
	await del.getByRole('button', { name: 'Delete volume' }).click();
	await expect(alert(page)).toContainText('is being switched');
});

test('that the app is still down is a line of its own, whatever became of the copy', async ({ page, server, admin }) => {
	const down = 'connection refused on port 80';
	const failed = { ...copy, state: 'failed', label: undefined, error: 'the copy did not finish within 30 minutes', app_down: down };
	const verified = { ...copy, id: 5, app_down: down, changed_files: 7, changed_names: ['a.log', 'b.log'] };
	await open(page, server, admin, listed([{ name: 'data', mount_path: '/data', last_backup: failed }]));
	await expect(section(page)).toContainText(/Urgent: the app did not answer[^]*connection refused on port 80[^]*did not finish within 30 minutes/);
	await mockAction(page, 'volumes.backups', { service: 'shop/web', volume: 'data', backups: [verified, { ...copy, changed_files: 1 }] });
	await page.getByRole('button', { name: 'Copies of data' }).click();
	const rows = page.getByTestId('volume').getByRole('listitem');
	await expect(rows.first()).toContainText('Urgent: the app did not answer');
	await expect(rows.first()).toContainText('7 files changed or could not be read while they were copied. Among them: a.log, b.log');
	// no names were sent: only the number
	await expect(rows.nth(1)).toContainText('1 file changed or could not be read while it was copied');
	await expect(rows.nth(1)).not.toContainText('Urgent');
	await sound(page, 'copies with the app down');
});

test('the volume of a database switches, but not to the other version an upgrade left behind', async ({ page, server, admin }) => {
	const since = '2026-12-01T03:00:00Z';
	const spares = [
		{ id: 21, state: 'kept', reason: 'upgrade', since, early_writes: 'Version 18 may have run on this volume for a moment. What was written then is only here.' },
		{ id: 22, state: 'kept', reason: 'restore', backup: 2, since, switch_notes: ['Users removed since come back with the passwords they had.'] }
	];
	await open(page, server, admin, listed([{ name: 'data', mount_path: '/data', database: 'postgres', spares }]));
	const rows = page.getByTestId('spare');
	await expect(rows.first()).toContainText('to use it, go to that version on the database’s page');
	await expect(rows.first().getByRole('link', { name: 'the database’s page' })).toHaveAttribute('href', '/databases/shop/web');
	await expect(rows.first().getByRole('button', { name: /Switch to it/ })).toHaveCount(0);
	await rows.first().getByRole('button', { name: /^Delete volume 21/ }).click();
	const del = page.getByRole('dialog');
	await expect(del).toContainText('deleting it ends the way back');
	await expect(rows.first()).toContainText('What was written then is only here.');
	await expect(del).toContainText('What was written then is only here.');
	await del.getByRole('button', { name: 'Cancel' }).click();
	await page.getByRole('button', { name: 'Switch to it (data, volume 22)' }).click();
	const ask = page.getByRole('dialog', { name: 'Switch data of shop/web?' });
	await expect(ask).toContainText('Users removed since come back with the passwords they had.');
	await expect(ask).not.toContainText('may have run on this volume');
	await mockAction(page, 'volumes.switch', { service: 'shop/web', deploy: 13, job: 10, status: 'queued', note: 'The password of app is set to today’s.' });
	await ask.getByRole('textbox').fill('shop/web');
	await ask.getByRole('button', { name: 'Switch' }).click();
	await expect(status(page)).toContainText('queued as deploy #13. It has not happened yet: follow that deploy. Read the note below.');
	await expect(page.getByRole('list', { name: 'Notes on the switch' })).toContainText('The password of app is set to today’s.');
});

test('a stopped app and the last restore are read without opening a list', async ({ page, server, admin }) => {
	const at = '2026-12-01T03:00:00Z';
	const restore = { state: 'failed', backup: 4, queued_at: at, finished_at: at, reason: 'not enough free disk space: the restore needs 900 MB and 100 MB are free' };
	const down = 'connection refused on port 80';
	await open(page, server, admin, listed([{ name: 'data', mount_path: '/data', app_down: down, last_backup: { ...copy, app_down: down }, last_restore: restore }]));
	await expect(section(page).getByText('Urgent: the app did not answer')).toHaveCount(1);
	await expect(section(page)).toContainText(down);
	const last = page.getByTestId('last-restore');
	await expect(last).toContainText(/Restore of copy 4: failed .*2026.*\. The volume in use was not changed\./);
	await expect(last).toContainText('needs 900 MB');
	await sound(page, 'a failed restore with the app down');
	await mockAction(page, 'volumes.list', listed([{ name: 'data', mount_path: '/data', last_restore: { state: 'done', backup: 4, queued_at: at, finished_at: at, spare: 30 }, spares: [{ id: 30, state: 'ready', reason: 'restore', backup: 4, since: at }] }]));
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(status(page)).toContainText(/Updated\. data: Restore of copy 4: done/);
	await page.reload();
	await expect(last).toContainText(/Restore of copy 4: done [^]*not in use until you switch to it/);
});

test('newer data that was found is a choice; long names fit 320 px with 200 % text; an unread list is unknown', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const found = { ...volume, name: LONG, mount_path: `/srv/${LONG}`, spares: [{ id: 13, state: 'found', reason: 'found', since: '2026-12-01T03:00:00Z' }] };
	await open(page, server, admin, listed([found], false));
	await expect(section(page)).toContainText('ordinary deploys of this app are refused');
	await expect(section(page)).toContainText('No backup target is saved');
	await mockAction(page, 'volumes.keep_current', found);
	await expect(page.getByRole('button', { name: `Keep using the present one of ${LONG}` })).toHaveAccessibleDescription(/Nothing is deleted/);
	await page.getByRole('button', { name: `Keep using the present one of ${LONG}` }).click();
	await expect(status(page)).toContainText('stays as it is');
	await page.getByRole('button', { name: `Schedule of ${LONG}` }).click();
	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 320, height: 800 });
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	expect(await section(page).evaluate((e) => e.scrollWidth - e.clientWidth), 'the section').toBeLessThanOrEqual(0);
	expect(await page.evaluate(() => document.documentElement.scrollWidth), 'the page').toBeLessThanOrEqual(320);
	await page.getByRole('button', { name: new RegExp(`Switch to it`) }).click();
	const ask = page.getByRole('dialog');
	expect(await ask.evaluate((e) => e.scrollWidth - e.clientWidth), 'the dialog').toBeLessThanOrEqual(0);
	await page.keyboard.press('Escape');
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await page.setViewportSize(size);
	await page.unroute('**/api/v1/actions/volumes.list');
	await mockActionError(page, 'volumes.list', 503, 'unavailable', 'no answer');
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(section(page)).toContainText('may be out of date');
});

test('against the real server: a schedule is saved and read back, and a copy without a target says why not', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', containerPort: 80 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings`);
	await page.waitForLoadState('networkidle');
	await callAction(page, server, 'services.set_volumes', { service: 'shop/web', volumes: [{ kind: 'volume', name: 'data', target: '/data' }] });
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=storage`);
	await expect(section(page)).toContainText('No backup target is saved');
	await page.getByRole('button', { name: 'Schedule of data' }).click();
	await page.getByLabel('Keep it running', { exact: true }).check();
	await page.getByRole('button', { name: 'Save schedule' }).click();
	await expect(status(page)).toContainText('Saved. data is copied by hand only.');
	await expect(status(page)).toBeFocused();
	await page.getByRole('button', { name: 'Back up now, stopping the app (data)' }).press('Enter'); // marked as unavailable, and says why when tried
	await expect(status(page)).toContainText('No backup target is saved, so nothing can be copied.');
	await page.getByRole('button', { name: 'Copies of data' }).click();
	await expect(section(page)).toContainText('No copy yet.');
});

test('an app on an enrolled server is backed up too, and the page says what that costs', async ({ page, server, admin }) => {
	await page.route('**/api/v1/actions/services.get', async (route) => {
		const res = await route.fetch();
		const body = await res.json();
		await route.fulfill({ response: res, json: { ...body, data: { ...body.data, server: 'web1' } } });
	});
	await open(page, server, admin);
	await expect(section(page).getByTestId('volume-remote')).toContainText('This app runs on web1.');
	await expect(section(page).getByTestId('volume-remote')).toContainText('much slower');
	await page.getByRole('button', { name: 'Back up now, stopping the app (data)' }).click();
	const ask = page.getByRole('dialog', { name: 'Stop shop/web and copy data?' });
	await expect(ask).toContainText('passes through ServerDock: that can be long');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await sound(page, 'a volume of an app on an enrolled server');
});

test('a member is told that this needs an administrator, and is offered no button', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', containerPort: 80 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings`);
	await page.waitForLoadState('networkidle');
	await callAction(page, server, 'services.set_volumes', { service: 'shop/web', volumes: [{ kind: 'volume', name: 'data', target: '/data' }] });
	await page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['services.get', 'deploys.list', 'services.runtime', 'system.info'] } });
	});
	const asked: string[] = [];
	page.on('request', (r) => r.url().includes('/actions/volumes.') && asked.push(r.url()));
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=storage`);
	await page.waitForLoadState('networkidle');
	const own = page.getByTestId('volume-backups');
	if (await own.count()) {
		await expect(own).toContainText('need a signed-in administrator');
		await expect(own.getByRole('button')).toHaveCount(0);
	} else await expect(page.getByRole('button', { name: /Switch to it|Back up now/ })).toHaveCount(0);
	expect(asked).toHaveLength(0);
});
