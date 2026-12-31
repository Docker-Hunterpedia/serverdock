import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, QUIET_MAINTENANCE, signIn, test } from './fixtures';
import { mockAction } from './seed';

// Plan 0054 part B: the update button, its dialog, each step (D11) and each way it can end (D12). system.maintenance is
// mocked: a test changes what it answers, as a server would while it updates itself.
test.use({ storageState: { cookies: [], origins: [] } });

type Update = Record<string, unknown>;
const OFFER: Update = { ...QUIET_MAINTENANCE.update, current: '0.2.0', latest: '0.3.0', newer: true, self_update: true, news: ['Server tasks have buttons.', 'Plain <b>text</b>, never markup.'] };

async function server_(page: Page) {
	const is = { update: OFFER, down: false, asked: 0, started: [] as string[] };
	await page.route('**/api/v1/actions/system.maintenance', (r) => {
		is.asked++;
		if (is.down) return r.abort();
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { ...QUIET_MAINTENANCE, update: is.update } }) });
	});
	await page.route('**/api/v1/actions/system.update', (r) => {
		is.started.push(r.request().postData() ?? '');
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { job_id: 9 } }) });
	});
	await mockAction(page, 'terminal.list', { terminals: [] });
	await mockAction(page, 'servers.list', { enabled: true, servers: [] });
	return is;
}

const running = (step: string): Update => ({ ...OFFER, job: { id: 9, state: 'running', step } });
const step = (page: Page, name: string) => page.getByRole('dialog').getByTestId('steps').locator('li').filter({ hasText: name });

async function openButton(page: Page) {
	if ((page.viewportSize()?.width ?? 0) < 900) {
		await page.getByRole('button', { name: 'Menu', exact: true }).click();
		await page.getByRole('button', { name: 'Update ServerDock to 0.3.0' }).click();
	} else await page.getByRole('button', { name: 'Update ServerDock: version 0.3.0 is ready' }).click();
}

const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('the button opens what is new, the steps follow the server, and done is said at the end', async ({ page, server, admin }) => {
	const is = await server_(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await openButton(page);
	const dlg = page.getByRole('dialog', { name: 'ServerDock 0.3.0 is ready' });
	await expect(dlg).toContainText('You run 0.2.0.');
	await expect(dlg.getByRole('listitem')).toHaveText(['Server tasks have buttons.', 'Plain <b>text</b>, never markup.']);
	await expect(dlg).toContainText('Your apps keep running, but visitors may not reach them');
	await expect(dlg).toContainText('puts the current version back by itself');
	await expect(dlg.getByRole('link', { name: 'Release notes for 0.3.0 (opens GitHub)' })).toHaveAttribute('href', 'https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.3.0');
	await expect(dlg).not.toContainText('Connected servers');
	await noScroll(page);
	await expectNoAxeViolations(page, 'update dialog');

	is.update = running('download');
	await dlg.getByRole('button', { name: 'Update now' }).click();
	const run = page.getByRole('dialog', { name: 'Updating to 0.3.0' });
	await expect(run.getByRole('button', { name: 'Close' })).toBeFocused();
	expect(is.started).toEqual(['{"version":"0.3.0"}']);
	await expect(step(page, 'Downloading')).toContainText('Now');
	await expect(step(page, 'Checking the signature')).toContainText('Done');
	// Nothing waits, so no step for waiting.
	await expect(step(page, 'Waiting for running jobs')).toHaveCount(0);
	is.update = running('jobs');
	await expect(step(page, 'Waiting for running jobs')).toContainText('Now');
	is.update = running('backup');
	await expect(step(page, 'Backing up')).toContainText('Now');
	await expect(step(page, 'Waiting for running jobs')).toContainText('Done');

	is.down = true;
	await expect(run).toContainText('ServerDock does not answer while it restarts.');
	// No step is guessed, and one message is spoken.
	await expect(step(page, 'Backing up')).toContainText('Now');
	await expect(run.locator('p.sr')).toHaveText('');
	await expectNoAxeViolations(page, 'update dialog, restarting');

	is.down = false;
	// The new version answers, still in its trial: not done yet.
	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'running', step: 'checking' } };
	await expect(step(page, 'Checking').last()).toContainText('Now');
	await expect(page.getByRole('dialog')).not.toContainText('is updated');

	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'succeeded' } };
	const done = page.getByRole('dialog', { name: 'ServerDock is updated' });
	await expect(done).toContainText('ServerDock 0.3.0 is running.');
	await expect(done).not.toContainText('This goes on when you close the window');
	await expectNoAxeViolations(page, 'update dialog, done');
	await expect(done.getByRole('button', { name: 'Reload this page' })).toBeVisible();
	await done.getByRole('button', { name: 'Close' }).click();
	await expect(done).toBeHidden();
	await expect(page.getByRole('button', { name: /Update ServerDock/ })).toHaveCount(0);
	// The button that opened it is gone (the phone's Menu stays).
	if ((page.viewportSize()?.width ?? 0) >= 900) await expect(page.locator('h1[tabindex="-1"]')).toBeFocused();
});

test('closing stops nothing: the dialog asks no more, and shows the update again when reopened', async ({ page, server, admin }) => {
	const is = await server_(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await openButton(page);
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	is.update = running('download');
	await page.getByRole('button', { name: 'Update now' }).click();
	await expect(step(page, 'Downloading')).toContainText('Now');
	await expect(page.getByRole('dialog')).toContainText('This goes on when you close the window.');
	await page.keyboard.press('Escape');
	await expect(page.getByRole('dialog')).toBeHidden();
	const asked = is.asked;
	await page.waitForTimeout(4500);
	expect(is.asked).toBe(asked);
	is.update = running('backup');
	await openButton(page);
	await expect(step(page, 'Backing up')).toContainText('Now');
	expect(is.started).toHaveLength(1);
});

const ENDS: [string, Update, string, string[]][] = [
	['stopped before the change', { ...OFFER, job: { id: 9, state: 'failed', step: 'download', error: 'the new program could not be downloaded: the server answered 404; nothing was changed' } }, 'The update did not start', ['The update did not start. Nothing was changed.', 'The new program could not be downloaded']],
	['put off', { ...OFFER, blocked_by: 'backup job 12 (volume:3)', job: { id: 9, state: 'deferred', step: 'jobs', error: 'update deferred' } }, 'Not updated', ['Not updated: backup job 12 (volume:3) was still running. Try again later.']],
	['rolled back', { ...OFFER, last: { from: '0.2.0', to: '0.3.0', outcome: 'rolled_back', at: '2026-12-09T10:00:00Z' }, job: { id: 9, state: 'failed', error: 'rolled back: 0.3.0 did not pass its trial' } }, '0.3.0 did not start properly', ['0.3.0 did not start properly. 0.2.0 is back. Changes made in ServerDock during the try were discarded. Your apps were not touched.']]
];
for (const [what, end, title, says] of ENDS) {
	test(`an update that ends without the new version: ${what}`, async ({ page, server, admin }) => {
		const is = await server_(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await openButton(page);
		await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
		is.update = running('signature');
		await page.getByRole('button', { name: 'Update now' }).click();
		is.update = end;
		const dlg = page.getByRole('dialog', { name: title });
		for (const s of says) await expect(dlg).toContainText(s);
		await expect(dlg.getByTestId('steps')).toContainText('Failed');
		await expect(dlg).not.toContainText('is updated');
		await noScroll(page);
		await expectNoAxeViolations(page, `update dialog, ${what}`);
	});
}

test('after 5 minutes without an answer it says so, with the command to look', async ({ page, server, admin }) => {
	const is = await server_(page);
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await openButton(page);
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	is.update = running('backup');
	await page.getByRole('button', { name: 'Update now' }).click();
	await page.clock.runFor(2500);
	await expect(step(page, 'Backing up')).toContainText('Now');
	is.down = true;
	await page.clock.runFor(2500);
	await expect(page.getByRole('dialog')).toContainText('does not answer while it restarts');
	await expect(page.getByRole('dialog')).not.toContainText('does not answer yet');
	await page.clock.fastForward('05:00');
	await page.clock.runFor(2500);
	const dlg = page.getByRole('dialog', { name: 'ServerDock does not answer yet' });
	await expect(dlg).toContainText('sudo serverdock status');
	await expectNoAxeViolations(page, 'update dialog, silent');
	// It goes on asking, and takes the answer when one comes.
	is.down = false;
	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'succeeded' } };
	await page.clock.runFor(2500);
	await expect(page.getByRole('dialog', { name: 'ServerDock is updated' })).toBeVisible();
});

test('Settings, Updates opens the same dialog; an install that cannot update itself gets the command', async ({ page, server, admin }) => {
	const is = await server_(page);
	is.update = { ...OFFER, self_update: false, news: undefined };
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await openButton(page);
	const dlg = page.getByRole('dialog', { name: 'ServerDock 0.3.0 is ready' });
	await expect(dlg).toContainText('sudo serverdock upgrade');
	await expect(dlg.getByRole('button', { name: 'Update now' })).toHaveCount(0);
	await dlg.getByRole('button', { name: 'Close' }).click();
	is.update = OFFER;
	await page.goto(`${server.baseURL}/settings/updates`);
	await expect(page.getByRole('link', { name: /Guide to updating ServerDock/ })).toHaveAttribute('href', /\/docs\/guides\/update-serverdock\/$/);
	await page.getByRole('button', { name: 'Update to 0.3.0' }).click();
	await expect(page.getByRole('dialog', { name: 'ServerDock 0.3.0 is ready' })).toBeVisible();
});

test('the top bar fits with the button at its narrowest', async ({ page, server, admin }) => {
	await server_(page);
	await page.setViewportSize({ width: 900, height: 700 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByRole('button', { name: 'Update ServerDock: version 0.3.0 is ready' })).toBeVisible();
	await noScroll(page);
	await page.getByRole('button', { name: 'Close sidebar' }).click();
	await noScroll(page);
});

// The dialog opened on the page, its offer read.
async function opened(page: Page, server: { baseURL: string }, admin: Parameters<typeof signIn>[2]) {
	await signIn(page, server as Parameters<typeof signIn>[1], admin);
	await page.goto(`${server.baseURL}/`);
	await openButton(page);
}

test('Update now is not there before the open terminals are counted', async ({ page, server, admin }) => {
	await server_(page);
	let count!: () => void;
	const counted = new Promise<void>((r) => (count = r));
	await page.route('**/api/v1/actions/terminal.list', async (r) => {
		await counted;
		await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { terminals: [{ state: 'live', kind: 'host' }] } }) });
	});
	await opened(page, server, admin);
	await expect(page.getByRole('dialog')).toContainText('Loading');
	await expect(page.getByRole('button', { name: 'Update now' })).toHaveCount(0);
	count();
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	await expect(page.getByRole('dialog')).toContainText('1 terminal is open: the update ends it.');
});

test('a lost connection before the backup is not called a restart', async ({ page, server, admin }) => {
	const is = await server_(page);
	await opened(page, server, admin);
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	is.update = running('download');
	await page.getByRole('button', { name: 'Update now' }).click();
	await expect(step(page, 'Downloading')).toContainText('Now');
	is.down = true;
	const dlg = page.getByRole('dialog');
	await expect(dlg).toContainText('Cannot reach ServerDock right now. This keeps trying. The update may still be running.');
	await expect(dlg).not.toContainText('restarts');
	await expect(step(page, 'Downloading')).toContainText('Now');
});

const OTHERS: [string, Update, string, string][] = [
	['somebody else\'s, to a version this page did not know', { ...OFFER, current: '0.4.0', latest: '0.4.0', newer: false, job: { id: 9, state: 'succeeded' } }, 'ServerDock is updated', 'ServerDock 0.4.0 is running.'],
	['interrupted', { ...OFFER, job: { id: 9, state: 'failed', error: 'interrupted by restart' } }, 'The update was interrupted', 'The update was interrupted. ServerDock 0.2.0 is running.']
];
for (const [what, end, title, says] of OTHERS) {
	test(`an update that was already running ends: ${what}`, async ({ page, server, admin }) => {
		const is = await server_(page);
		await signIn(page, server, admin);
		is.update = running('download');
		await page.goto(`${server.baseURL}/`);
		await openButton(page);
		await expect(step(page, 'Downloading')).toContainText('Now');
		is.update = end;
		const dlg = page.getByRole('dialog', { name: title });
		await expect(dlg).toContainText(says);
		await expect(dlg).not.toContainText('Nothing was changed');
	});
}

test('a newer update job takes the place of the one followed', async ({ page, server, admin }) => {
	const is = await server_(page);
	await opened(page, server, admin);
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	is.update = running('download');
	await page.getByRole('button', { name: 'Update now' }).click();
	await expect(step(page, 'Downloading')).toContainText('Now');
	is.update = { ...OFFER, job: { id: 10, state: 'running', step: 'backup' } };
	await expect(step(page, 'Backing up')).toContainText('Now');
	is.update = OFFER;
	await expect(page.getByRole('dialog', { name: 'ServerDock 0.3.0 is ready' })).toBeVisible();
});

test('Update now while somebody else updates follows theirs', async ({ page, server, admin }) => {
	const is = await server_(page);
	await opened(page, server, admin);
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	await page.route('**/api/v1/actions/system.update', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'an update job is already running (job 9)' } }) }));
	is.update = running('backup');
	await page.getByRole('button', { name: 'Update now' }).click();
	await expect(step(page, 'Backing up')).toContainText('Now');
	await expect(page.getByRole('dialog')).not.toContainText('was not started');
});

test('a failed read can be tried again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const is = await server_(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
	let fail = true;
	await page.route('**/api/v1/actions/system.maintenance', (r) =>
		fail ? r.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'internal', message: 'no' } }) }) : r.fallback()
	);
	await openButton(page);
	await expect(page.getByRole('dialog')).toContainText('Could not read the update status');
	fail = false;
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	expect(is.started).toHaveLength(0);
});

// The dialog is a file of its own. A page older than the server's program cannot load it any more: the press loads
// the page anew at Settings, Updates, and does not just do nothing.
test('a dialog that cannot be loaded loads the page anew', async ({ page, server, admin, problems }) => {
	await server_(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
	await page.waitForLoadState('networkidle');
	let gone = true;
	page.on('request', (r) => {
		if (r.isNavigationRequest()) gone = false;
	});
	await page.route('**/_app/immutable/**', (r) => (gone ? r.abort() : r.fallback()));
	await openButton(page);
	await page.waitForURL(`${server.baseURL}/settings/updates`);
	await expect(page.getByRole('button', { name: 'Update to 0.3.0' })).toBeVisible();
	problems.length = 0; // the refused file is the point of this test
});

test('in forced colours the steps and the buttons can still be told apart', async ({ page, server, admin }) => {
	const is = await server_(page);
	await page.emulateMedia({ forcedColors: 'active' });
	await opened(page, server, admin);
	const now = page.getByRole('button', { name: 'Update now' });
	// Without its colour a button is only seen by its border.
	for (const b of [now, page.getByRole('button', { name: 'Later' })]) expect(await b.evaluate((e) => parseFloat(getComputedStyle(e).borderTopWidth))).toBeGreaterThan(0);
	is.update = running('download');
	await now.click();
	for (const [name, word] of [['Checking the signature', 'Done'], ['Downloading', 'Now'], ['Backing up', 'Waiting']]) await expect(step(page, name).getByText(word, { exact: true })).toBeVisible();
	await expect(step(page, 'Downloading').locator('i')).toHaveCSS('border-top-style', 'solid');
	await expectNoAxeViolations(page, 'update dialog, forced colours');
});

// Seen on a real update: the Updates page, and pages in other tabs, went on showing the old version until a reload.
test('a page that was open over an update reads again when another version answers', async ({ page, server, admin }) => {
	const is = await server_(page);
	let version = '0.2.0';
	await page.route('**/api/v1/actions/system.info', (r) =>
		r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { version, uptime_seconds: 1, cpu_seconds: 0, goroutines: 1, audit_head: '', audit_rows: 0 } }) })
	);
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/updates`);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.2.0');
	await expect(page.getByTestId('self-status')).toHaveAttribute('title', 'ServerDock 0.2.0');
	await page.getByRole('button', { name: 'Update to 0.3.0' }).focus();

	// Somebody updates in another tab; this one is not touched. First the new version answers in its trial.
	version = '0.3.0';
	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'running', step: 'checking' } };
	await page.clock.fastForward(16_000);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.3.0');
	await expect(page.getByRole('button', { name: 'Update to 0.3.0' })).toHaveCount(0);
	await expect(page.getByRole('button', { name: /^Update ServerDock/ })).toHaveCount(0);
	// The button that had the focus is gone.
	await expect(page.getByRole('heading', { level: 1 })).toBeFocused();

	// Then the trial ends, with the same version still answering.
	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'succeeded' }, last: { from: '0.2.0', to: '0.3.0', outcome: 'updated', at: 1700000000 } };
	await page.clock.fastForward(16_000);
	await expect(page.getByTestId('last-update')).toContainText('Updated from 0.2.0 to 0.3.0');
});

test('the Updates page behind the dialog does not keep the old version', async ({ page, server, admin }) => {
	const is = await server_(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/updates`);
	await page.getByRole('button', { name: 'Update to 0.3.0' }).click();
	await expect(page.getByRole('button', { name: 'Update now' })).toBeVisible();
	is.update = running('download');
	await page.getByRole('button', { name: 'Update now' }).click();
	await expect(step(page, 'Downloading')).toContainText('Now');
	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'succeeded' } };
	await expect(page.getByRole('dialog')).toContainText('ServerDock 0.3.0 is running.');
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.3.0');
});

test('focus on the Update button goes to the heading when the button goes by itself', async ({ page, server, admin }) => {
	const is = await server_(page);
	let version = '0.2.0';
	await page.route('**/api/v1/actions/system.info', (r) =>
		r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { version, uptime_seconds: 1, cpu_seconds: 0, goroutines: 1, audit_head: '', audit_rows: 0 } }) })
	);
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByTestId('self-status')).toHaveAttribute('title', 'ServerDock 0.2.0');
	const narrow = (page.viewportSize()?.width ?? 0) < 900;
	if (narrow) await page.getByRole('button', { name: 'Menu', exact: true }).click();
	const button = page.getByRole('button', { name: narrow ? 'Update ServerDock to 0.3.0' : 'Update ServerDock: version 0.3.0 is ready' });
	await button.focus();
	version = '0.3.0';
	is.update = { ...OFFER, current: '0.3.0', newer: false };
	await page.clock.fastForward(16_000);
	await expect(button).toHaveCount(0);
	await expect(page.getByRole('heading', { level: 1 })).toBeFocused();
});

test('a read that fails after the version changed is tried again', async ({ page, server, admin }) => {
	const is = await server_(page);
	let version = '0.2.0';
	await page.route('**/api/v1/actions/system.info', (r) =>
		r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { version, uptime_seconds: 1, cpu_seconds: 0, goroutines: 1, audit_head: '', audit_rows: 0 } }) })
	);
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/updates`);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.2.0');
	await expect(page.getByTestId('self-status')).toHaveAttribute('title', 'ServerDock 0.2.0');
	const asked = is.asked;
	version = '0.3.0';
	is.down = true;
	await page.clock.fastForward(16_000);
	await expect.poll(() => is.asked).toBeGreaterThan(asked);
	is.down = false;
	is.update = { ...OFFER, current: '0.3.0', newer: false };
	await page.clock.fastForward(16_000);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.3.0');
});

test('an open page follows an update made elsewhere that is rolled back', async ({ page, server, admin }) => {
	const is = await server_(page);
	let version = '0.2.0';
	await page.route('**/api/v1/actions/system.info', (r) =>
		r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { version, uptime_seconds: 1, cpu_seconds: 0, goroutines: 1, audit_head: '', audit_rows: 0 } }) })
	);
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/updates`);
	await expect(page.getByTestId('self-status')).toHaveAttribute('title', 'ServerDock 0.2.0');
	version = '0.3.0';
	is.update = { ...OFFER, current: '0.3.0', newer: false, job: { id: 9, state: 'running', step: 'checking' } };
	await page.clock.fastForward(16_000);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.3.0');
	version = '0.2.0';
	is.update = { ...OFFER, job: { id: 9, state: 'failed', error: 'rolled back' }, last: { from: '0.2.0', to: '0.3.0', outcome: 'rolled_back', at: 1700000000 } };
	await page.clock.fastForward(16_000);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.2.0');
	await expect(page.getByTestId('last-update')).toContainText('Rolled back');
	await expect(page.getByRole('button', { name: 'Update to 0.3.0' })).toBeVisible();
});

test('Refresh still says so when it finds that another version runs', async ({ page, server, admin }) => {
	const is = await server_(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/updates`);
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.2.0');
	is.update = { ...OFFER, current: '0.3.0', newer: false };
	await page.getByRole('button', { name: 'Refresh', exact: true }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
	await expect(page.getByTestId('current')).toHaveText('ServerDock 0.3.0');
});
