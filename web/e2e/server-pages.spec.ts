import type { Route, Page } from '@playwright/test';
// @ts-expect-error the demo's answers are plain JavaScript
import { SERVER_READS } from '../scripts/demo-server.mjs';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockHost } from './seed';
import { PASSWORD, type Admin } from './server';

// Plan 0049 S6: the tabs of the server that ServerDock runs on. A test server has no root helper, so host.* is answered
// from the demo's own data, and each test says what the server answers next.
test.use({ storageState: { cookies: [], origins: [] } });

type Answer = (body: Record<string, unknown>) => unknown;
type Host = { answers: Record<string, Answer>; sent: { name: string; body: Record<string, unknown> }[]; job?: Record<string, unknown>; polls: number };
const DONE = { id: 41, job: 'service_control', state: 'succeeded', outcome: 'succeeded' };

async function fake(page: Page, over: Record<string, Answer> = {}): Promise<Host> {
	const h: Host = { answers: { ...SERVER_READS, ...over }, sent: [], polls: 0 };
	if (!over['host.jobs_status']) h.answers['host.jobs_status'] = () => ({ state: 'on', can_enable: false, job: h.job });
	await mockHost(page, { hostname: 'vps-1', os_name: 'Ubuntu 24.04', uptime_seconds: 9 * 86_400, time_zone: 'Europe/Berlin', sampled_at: new Date().toISOString() });
	await page.route(/\/api\/v1\/actions\/(host\.|cleanup\.|docker\.prune|docker\.volume_sizes|terminal\.list)/, (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		const body = route.request().postDataJSON() ?? {};
		h.sent.push({ name, body });
		const f = h.answers[name];
		if (!f) return route.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ error: { code: 'not_found', message: `no answer for ${name}` } }) });
		const data = f(body) as { refuse?: [number, string, string] };
		if (data?.refuse) return route.fulfill({ status: data.refuse[0], contentType: 'application/json', body: JSON.stringify({ error: { code: data.refuse[1], message: data.refuse[2] } }) });
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return h;
}
const bodies = (h: Host, name: string) => h.sent.filter((s) => s.name === name).map((s) => s.body);
const queued = () => ({ job: 41, status: 'queued' });
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const result = (page: Page) => page.getByTestId('run-result');

test.describe('The pages of the server', () => {
	for (const [tab, seen] of [['services', 'System services'], ['logs', 'Log'], ['check', 'Check everything'], ['updates', 'Waiting updates'], ['disk', 'Free space'], ['terminal', 'Terminal on the server'], ['settings', 'SSH keys']]) {
		test(`${tab}: it fits, axe finds nothing, and the tab and the Guide are there`, async ({ page, server, admin, allow5xx }) => {
			allow5xx(); // a test server has no Docker
			await fake(page);
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}/servers/local/${tab}`);
			await expect(page.getByRole('heading', { name: seen, exact: true })).toBeVisible();
			await expect(page.getByTestId('server-facts')).toContainText('vps-1');
			if (tab !== 'check') await expect(page.getByRole('navigation', { name: 'This server pages' }).locator('[aria-current="page"]')).toHaveText(new RegExp(tab, 'i'));
			await expect(page.locator('.server-head').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/your-server\/$/);
			await noScroll(page);
			await expectNoAxeViolations(page, `the server's ${tab}`);
		});
	}

	test('Services: a restart follows the job to its end, by keyboard, and an important one is another action', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.service_control': queued, 'host.service_control_important': queued });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/services`);
		await page.getByRole('button', { name: /^All/ }).click();
		const menu = page.getByRole('button', { name: 'Actions for cron' });
		await menu.focus();
		await page.keyboard.press('Enter');
		await expect(page.getByRole('button', { name: 'Restart', exact: true })).toBeVisible();
		await page.keyboard.press('ArrowDown');
		await expect(page.getByRole('button', { name: 'Stop', exact: true })).toBeFocused();
		await page.keyboard.press('ArrowDown');
		await page.keyboard.press('Enter');
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText('Your apps keep running.');
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await dlg.getByRole('button', { name: 'Restart cron' }).click();
		await expect(page.getByTestId('run-steps')).toContainText('The server is working on it.');
		await expect(result(page)).toBeEmpty();
		h.job = DONE;
		await expect(result(page)).toHaveText(/cron is running\./);
		await noScroll(page);
		await expectNoAxeViolations(page, 'a finished job');
		expect(bodies(h, 'host.service_control')).toEqual([{ unit: 'cron.service', op: 'restart' }]);
		await page.keyboard.press('Escape');
		await expect(menu).toBeFocused();

		await page.getByRole('button', { name: 'Actions for docker' }).click();
		await page.getByRole('button', { name: 'Restart', exact: true }).click();
		await expect(dlg).toContainText('Every app and database on this server stops for a moment');
		await dlg.getByRole('button', { name: 'Restart docker' }).click();
		await expect.poll(() => bodies(h, 'host.service_control_important')).toEqual([{ unit: 'docker.service', op: 'restart' }]);
	});

	test('A job that failed or is not known is never said to be done', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.service_control': queued });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/services?show=all`);
		const go = async () => {
			await page.getByRole('button', { name: 'Actions for cron' }).click();
			await page.getByRole('button', { name: 'Restart', exact: true }).click();
			await page.getByRole('dialog').getByRole('button', { name: 'Restart cron' }).click();
		};
		h.job = { ...DONE, state: 'failed', outcome: 'failed', error: 'cron.service did not start.' };
		await go();
		await expect(result(page)).toContainText('cron.service did not start.');
		await expect(result(page)).not.toContainText('is running');
		await page.keyboard.press('Escape');
		h.job = { ...DONE, id: 42 }; // another job started since
		await go();
		await expect(page.getByTestId('run-steps')).toContainText('Unknown');
		await expect(result(page)).not.toContainText('is running');
	});

	test('The buttons are off: one button turns them on; turned off at the server, only the command is shown', async ({ page, server, admin }) => {
		let state: Record<string, unknown> = { state: 'not_set_up', can_enable: true };
		const h = await fake(page, { 'host.jobs_status': () => state });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/services`);
		await expect(page.getByTestId('jobs-gate').getByRole('button', { name: 'Turn on server buttons' })).toBeVisible();
		await expect(page.getByTestId('jobs-gate')).toContainText('press Repair ServerDock in the Server menu once, after the buttons are on');
		await expectNoAxeViolations(page, 'the server buttons are off');
		expect(bodies(h, 'host.services')).toHaveLength(0);
		state = { state: 'off', can_enable: false, command: 'sudo serverdock host-jobs enable' };
		await page.reload();
		await expect(page.getByTestId('jobs-gate')).toContainText('sudo serverdock host-jobs enable');
		// Turned off by somebody is not what an update leaves: nothing is said about Repair.
		await expect(page.getByTestId('jobs-gate')).not.toContainText('Repair ServerDock');
		await expect(page.getByRole('button', { name: 'Turn on server buttons' })).toHaveCount(0);
	});

	test('Logs: the filters are sent, following adds lines, and a refusal can be tried again', async ({ page, server, admin }) => {
		let n = 0;
		const h = await fake(page, { 'host.logs_follow': () => ({ lines: [{ time: new Date().toISOString(), source: 'sshd', priority: 6, text: `new line ${++n}` }], token: 'demo', truncated: false, persistent: true }) });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/logs`);
		const log = page.getByRole('list', { name: 'Log lines' });
		await expect(log).toContainText('Deploy 18 of shop/web started');
		await page.getByLabel('Source').selectOption('signins');
		await page.getByLabel('Level').selectOption('warning');
		await expect.poll(() => bodies(h, 'host.logs').at(-1)).toEqual({ source: 'signins', range: '1h', level: 'warning' });
		await page.getByRole('button', { name: 'Follow' }).click();
		await expect(log).toContainText('new line 1', { timeout: 8000 });
		await page.getByRole('button', { name: 'Follow' }).click();
		h.answers['host.logs'] = () => ({ refuse: [409, 'conflict', 'The logs could not be opened.'] });
		await page.getByLabel('Level').selectOption('all');
		await expect(page.getByRole('alert').filter({ hasText: 'The logs could not be opened.' })).toBeVisible();
		h.answers['host.logs'] = SERVER_READS['host.logs'];
		await page.getByRole('button', { name: 'Open them again' }).click();
		await expect(log).toBeVisible();
	});

	test('Check: Fix sends the action the server named, and the counts say Unknown when a part cannot be read', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const h = await fake(page, { 'host.service_control': queued });
		h.job = DONE;
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/domains.list', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'down' } }) }));
		await page.goto(`${server.baseURL}/servers/local/check`);
		await expect(page.locator('li[data-state="unknown"]').filter({ hasText: 'DNS records' })).toContainText('It could not be read.');
		await page.getByRole('button', { name: 'Fix nightly-report.service' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Fix nightly-report.service' }).click();
		await expect(result(page)).toContainText('Everything is checked again.');
		expect(bodies(h, 'host.service_control')).toEqual([{ unit: 'nightly-report.service', op: 'restart' }]);
		await expect.poll(() => bodies(h, 'host.check').length).toBe(2);
	});

	test('Settings: the time zone, a swap file, and an SSH key with a code of its own', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.timezone_set': queued, 'host.swap_make': queued, 'host.ssh_key_add': queued });
		h.job = DONE;
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/settings`);
		await page.getByLabel(/^Zone of the server/).selectOption('Asia/Dubai');
		await page.getByRole('button', { name: 'Change time zone' }).click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: /time zone|Change/ }).click();
		await expect.poll(() => bodies(h, 'host.timezone_set')).toEqual([{ zone: 'Asia/Dubai' }]);
		await expect(result(page)).not.toBeEmpty();
		await page.keyboard.press('Escape');

		await page.getByRole('button', { name: 'Add key' }).click();
		await expectNoAxeViolations(page, 'adding an SSH key');
		await page.keyboard.press('Escape');
		expect(bodies(h, 'host.ssh_key_add')).toHaveLength(0);
	});

	test('Another server: its other tabs say that they are for this server only', async ({ page, server, admin }) => {
		await fake(page);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/servers.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { name: 'web-2', status: 'active' } }) }));
		await page.goto(`${server.baseURL}/servers/web-2/logs`);
		await expect(page.getByTestId('only-here')).toContainText('This page works for the server ServerDock runs on.');
		await expect(page.getByRole('button', { name: 'Free space' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'another server, a tab for this server only');
	});
});

// The accessibility pass over these pages: what is heard, where focus goes, and what a closed or second dialog does.
test.describe('The pages of the server: focus, announcements and a change that goes on', () => {
	const local = (server: { baseURL: string }, sub = '') => `${server.baseURL}/servers/local${sub}`;
	const settings = (over: Record<string, unknown> = {}) => ({ ...SERVER_READS['host.server_settings'](), ...over });
	const tabs = (page: Page) => page.getByRole('navigation', { name: 'This server pages' });

	test('A change whose dialog is closed goes on in another tab; its end is said there; a second one is refused', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued, 'host.timezone_set': queued });
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await expect(tabs(page)).toBeVisible();
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await page.getByRole('button', { name: 'Make swap file' }).click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Make swap file' }).click();
		await expect(dlg).toContainText('You can close this: the work goes on.');
		await page.keyboard.press('Escape');
		// A new question while it runs: the running one is shown, with why, and nothing is sent.
		await page.getByLabel(/^Zone of the server/).selectOption('Asia/Dubai');
		await page.getByRole('button', { name: 'Change time zone' }).click();
		await expect(dlg.getByRole('alert').filter({ hasText: 'Not started: “Making the swap file” is still running.' })).toBeVisible();
		await expect(dlg.getByTestId('run-steps')).toContainText('The server is working on it.');
		await expectNoAxeViolations(page, 'a second change is refused');
		await page.keyboard.press('Escape');
		expect(bodies(h, 'host.timezone_set')).toHaveLength(0);

		await tabs(page).getByRole('link', { name: 'Logs' }).click();
		await expect(page.getByRole('heading', { level: 1, name: /This server\s*, Logs/ })).toBeFocused();
		const end = page.getByTestId('run-ended');
		await expect(end).toBeEmpty();
		h.job = DONE;
		await expect(end).toContainText('Done. This server: Making the swap file: A 2 GB swap file is in use', { timeout: 15_000 });
		await noScroll(page);
		await expectNoAxeViolations(page, 'the end of a closed change');
		await page.getByRole('button', { name: /^Dismiss/ }).click();
		await expect(end).toBeEmpty();
		await expect(page.getByRole('heading', { level: 1 })).toBeFocused();
	});

	test('Closed while the server is still asked, then refused: the page says it was not started, and focus stays', async ({ page, server, admin }) => {
		await fake(page);
		let answer!: () => void;
		const held = new Promise<void>((r) => (answer = r));
		await page.route('**/api/v1/actions/host.swap_make', async (r) => {
			await held;
			await r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'The disk has no room.' } }) });
		});
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		const opener = page.getByRole('button', { name: 'Make swap file' });
		await opener.click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Make swap file' }).click();
		await page.keyboard.press('Escape');
		await opener.click();
		await expect(dlg.getByRole('alert').filter({ hasText: 'Not started' })).toBeVisible();
		answer();
		await expect(page.getByTestId('run-ended')).toContainText('Failed. This server: Making the swap file: not started. The disk has no room.');
		await expect(dlg).toHaveCount(0);
		await expect(opener).toBeFocused();
	});

	test('Clean all: the steps still waiting run after the dialog is closed and the tab is left, one after another, once each', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // a test server has no Docker
		const h = await fake(page, { 'host.disk_clean_logs': queued, 'host.disk_clean_packages': queued, 'cleanup.run': () => ({ summary: 'Removed 2 images.' }), 'docker.prune': () => ({ summary: 'Removed 1 container.' }) });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await page.goto(local(server, '/disk'));
		await page.getByRole('button', { name: /^Clean all, up to/ }).click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Clean all of these' }).click();
		await expect.poll(() => bodies(h, 'host.disk_clean_logs').length).toBe(1);
		await expect(dlg).toContainText('Reloading or closing the browser stops the steps that are still waiting.');
		await page.keyboard.press('Escape');
		await tabs(page).getByRole('link', { name: 'Logs' }).click();
		// The job before it still runs: the next one is not asked for.
		await page.waitForTimeout(2000);
		expect(bodies(h, 'host.disk_clean_packages')).toHaveLength(0);
		h.job = DONE;
		await expect(page.getByTestId('run-ended')).toContainText('Freeing space on this server: All of these are removed.', { timeout: 15_000 });
		for (const name of ['cleanup.run', 'docker.prune', 'host.disk_clean_logs', 'host.disk_clean_packages']) expect(bodies(h, name), name).toHaveLength(1);
	});

	test('Menus on a low screen stay inside it and scroll; a disabled item says why and takes focus', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { 'host.server_settings': () => settings({ journal_bytes: 0 }) });
		await signIn(page, server, admin);
		for (const size of [
			{ width: 640, height: 400 },
			{ width: 320, height: 480 }
		]) {
			await page.setViewportSize(size);
			await page.goto(local(server, '/terminal'));
			await page.getByRole('button', { name: 'Free space' }).click();
			const pop = page.locator('.pop');
			const why = pop.getByRole('button', { name: /Old system logs.*There is nothing to free\./ });
			await expect(why).toHaveAttribute('aria-disabled', 'true');
			await expect
				.poll(async () => {
					const b = (await pop.boundingBox())!;
					return b.y >= 0 && b.x >= 0 && b.y + b.height <= size.height && b.x + b.width <= size.width;
				})
				.toBe(true);
			const all = pop.getByRole('button', { name: /Clean all of these/ });
			await all.focus();
			await expect(all).toBeInViewport({ ratio: 0.9 });
			await why.focus();
			await expect(why).toBeFocused();
			await page.keyboard.press('Enter');
			await expect(page.getByRole('dialog')).toHaveCount(0);
			await page.keyboard.press('Escape');
		}
	});

	test('Disk in forced colours: the list alone says what the bar did', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await page.route('**/api/v1/actions/system.disk_usage', (r) =>
			r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { disk: { total_bytes: 1e11, used_bytes: 4e10, free_bytes: 6e10 }, rows: [{ key: 'data', bytes: 1e9 }] } }) })
		);
		await signIn(page, server, admin);
		await page.emulateMedia({ forcedColors: 'active' });
		await page.goto(local(server, '/disk'));
		const card = page.getByRole('group', { name: 'What uses the disk' });
		await expect(card.getByRole('listitem').filter({ hasText: 'Can be freed' })).toBeVisible();
		await expect(card.locator('svg.bar')).toBeHidden();
		await expect(card.locator('svg.k').first()).toBeHidden();
	});

	test('Focus goes to the card when the action takes its button away; the Remove button keeps its word', async ({ page, server, admin }) => {
		let folders = [{ path: '/srv/a-rather-long-folder-name-for-the-backups-of-everything' }];
		const h = await fake(page, { 'host.folder_remove': queued, 'host.server_settings': () => settings({ backup_folders: folders }) });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 320, height: 568 });
		await page.goto(local(server, '/settings'));
		const card = page.getByRole('group', { name: 'Backup folders on this server' });
		const remove = card.getByRole('button', { name: /^Remove/ });
		// One line of words: the button is not higher than a button.
		expect((await remove.boundingBox())!.height).toBeLessThan(60);
		await noScroll(page);
		await remove.click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Stop using folder' }).click();
		await expect(dlg.getByTestId('run-steps')).toBeVisible();
		await dlg.getByRole('button', { name: 'Close' }).click();
		await expect(remove).toBeFocused();
		folders = [];
		h.job = DONE;
		await expect(remove).toHaveCount(0, { timeout: 15_000 }); // closed: looked at every 5 seconds
		await expect(card.getByRole('heading', { name: 'Backup folders on this server' })).toBeFocused();
	});

	test('SSH keys: a wrong code is announced with the focus in its field, the pasted key stays, equal names are told apart', async ({ page, server, admin }) => {
		const print = (c: string) => `SHA256:${c.repeat(43)}`;
		const keys = SERVER_READS['host.ssh_keys']();
		keys.accounts[0].keys = ['a', 'b'].map((c) => ({ fingerprint: print(c), name: 'laptop', type: 'ssh-ed25519', removable: true }));
		let tries = 3;
		const h = await fake(page, { 'host.ssh_keys': () => keys, 'host.ssh_key_add': () => ({ refuse: [403, 'invalid_code', `wrong ${tries--}`] }) });
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: `Remove laptop of deploy, fingerprint ${print('b')}` }).click();
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText(`Fingerprint: ${print('b')}`);
		await page.keyboard.press('Escape');

		const line = `ssh-ed25519 ${'A'.repeat(40)} me@laptop`;
		await page.getByRole('button', { name: 'Add key' }).click();
		await dlg.getByLabel('Public key').fill(line);
		await dlg.getByRole('button', { name: 'Continue' }).click();
		const field = dlg.getByLabel('6-digit code');
		await field.fill('123456');
		await field.press('Enter');
		await expect(dlg.getByRole('alert').filter({ hasText: 'That code is wrong.' })).toBeAttached();
		await expect(field).toBeFocused();
		expect(bodies(h, 'host.ssh_key_add')).toHaveLength(1);
		await page.keyboard.press('Escape');
		await page.getByRole('button', { name: 'Add key' }).click();
		await expect(dlg.getByLabel('Public key')).toHaveValue(line);
	});

	test('A key whose name is its own is removed by that name, without a line about its fingerprint', async ({ page, server, admin }) => {
		const keys = SERVER_READS['host.ssh_keys']();
		keys.accounts[0].keys = [{ fingerprint: `SHA256:${'a'.repeat(43)}`, name: 'laptop', type: 'ssh-ed25519', removable: true }];
		await fake(page, { 'host.ssh_keys': () => keys });
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: 'Remove laptop of deploy' }).click();
		await expect(page.getByRole('dialog')).toContainText('It can no longer be used to sign in.');
		await expect(page.getByRole('dialog')).not.toContainText('Fingerprint');
	});

	test('Terminal under Settings says why no user can be chosen', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { 'host.ssh_keys': () => ({ refuse: [503, 'unavailable', 'The keys could not be read.'] }) });
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		const card = page.getByRole('group', { name: 'Terminal on the server' });
		await expect(card.getByText('The Linux users could not be read, so the terminal cannot be turned on here now.')).toBeVisible();
		await expect(card.getByRole('button', { name: /^Turn on/ })).toBeDisabled();
		await expect(card.getByLabel('Linux user it runs as')).toHaveAccessibleDescription(/could not be read/);
		await expect(card.getByLabel('Linux user it runs as')).toHaveCSS('cursor', 'not-allowed');
		// Off, and still reached with the keyboard, so that the reason is heard there.
		await card.getByRole('button', { name: /^Turn on/ }).focus();
		await expect(card.getByRole('button', { name: /^Turn on/ })).toBeFocused();
	});

	test('Check: when the server cannot be checked the counts say Unknown and the panel lines are shown, focus stays usable', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { 'host.check': () => ({ refuse: [503, 'unavailable', 'The server did not answer.'] }) });
		await signIn(page, server, admin);
		await page.goto(local(server, '/check'));
		await expect(page.getByRole('alert').filter({ hasText: 'The server could not be checked' })).toBeVisible();
		await expect(page.getByTestId('check-counts').getByText('Unknown', { exact: true })).toHaveCount(5); // the term and four figures
		await expect(page.locator('li[data-state]').filter({ hasText: 'Backup of ServerDock' })).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'a check that failed');
	});

	test('Overview: the CPU is read once more after 15 seconds', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await signIn(page, server, admin);
		await page.clock.install();
		const host = { hostname: 'vps-1', sampled_at: new Date().toISOString(), cpu_count: 2 };
		await mockHost(page, host);
		await page.goto(local(server));
		await expect(page.getByText('measured after 15 seconds')).toBeVisible();
		await mockHost(page, { ...host, cpu_used_pct: 37 });
		await page.clock.fastForward('00:16');
		await expect(page.getByText('37 %')).toBeVisible();
	});

	test('Services: how many are left is announced after a search or a filter, and the search keeps the focus', async ({ page, server, admin }) => {
		await fake(page);
		await signIn(page, server, admin);
		await page.goto(local(server, '/services'));
		const said = page.getByRole('group', { name: 'System services' }).getByRole('status');
		const search = page.getByLabel('Search services');
		await page.getByRole('button', { name: /^All/ }).click();
		await expect(said).toHaveText('10 services shown.');
		await search.fill('cron');
		await expect(said).toHaveText('1 service shown.');
		await expect(search).toBeFocused();
	});

	test('The links above the heading are big enough to touch, with a visible focus', async ({ page, server, admin }) => {
		await fake(page);
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 390, height: 844 });
		await page.goto(local(server, '/logs'));
		for (const name of ['Infrastructure', 'Servers']) {
			const b = (await page.locator('.server-head .eyebrow').getByRole('link', { name }).boundingBox())!;
			expect(b.height).toBeGreaterThanOrEqual(44);
			expect(b.width).toBeGreaterThanOrEqual(44);
		}
		await noScroll(page);
		await expectNoAxeViolations(page, 'the breadcrumb on a phone');
	});

	test('A member gets neither menu, and nothing about the server is asked; focus stays on the page', async ({ page, server, admin }) => {
		const h = await fake(page);
		await signIn(page, server, admin);
		await page.route('**/api/v1/auth/session', async (route) => {
			const res = await route.fetch();
			await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['system.info'] } });
		});
		await page.goto(local(server, '/disk'));
		await expect(page.getByRole('heading', { name: 'This page needs an administrator' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Free space' })).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'Server', exact: true })).toHaveCount(0);
		expect(h.sent).toHaveLength(0);
	});
});

// The code review of the runner: whose it is, what a lost or refused answer means, and what a key field keeps.
test.describe('The pages of the server: a change that goes on belongs to who asked for it, and is told honestly', () => {
	const local = (server: { baseURL: string }, sub = '') => `${server.baseURL}/servers/local${sub}`;
	const tabs = (page: Page) => page.getByRole('navigation', { name: 'This server pages' });
	const end = (page: Page) => page.getByTestId('run-ended');
	const error = (status: number, code: string, message: string) => ({ status, contentType: 'application/json', body: JSON.stringify({ error: { code, message } }) });
	/** Another page of the app without a reload: what the app holds stays. */
	const goTo = (page: Page, href: string) =>
		page.evaluate((h) => {
			const a = Object.assign(document.createElement('a'), { href: h, textContent: 'there' });
			document.body.append(a);
			a.click();
			a.remove();
		}, href);
	async function outAndIn(page: Page, admin: Admin) {
		await page.getByRole('banner').getByRole('button', { name: 'Account menu' }).click();
		await page.getByRole('banner').getByRole('button', { name: 'Sign out' }).click();
		await expect(page).toHaveURL(/\/signed-out/);
		await goTo(page, '/login');
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await page.getByRole('button', { name: 'Use a recovery code instead' }).click();
		await page.getByLabel('Recovery code').fill(admin.recoveryCodes[1]);
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(page).toHaveURL(/\/$/);
	}
	async function makeSwap(page: Page, server: { baseURL: string }) {
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: 'Make swap file' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Make swap file' }).click();
	}

	test('Signing out drops a change that goes on: the next session sends none of its steps', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const h = await fake(page, { 'host.disk_clean_logs': queued, 'host.disk_clean_packages': queued, 'docker.prune': () => ({ summary: 'Removed 1 container.' }) });
		h.job = DONE;
		let answer!: () => void;
		const held = new Promise<void>((r) => (answer = r));
		let asked = false;
		await page.route('**/api/v1/actions/cleanup.run', async (r) => {
			asked = true;
			await held;
			await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { summary: 'Removed 2 images.' } }) });
		});
		await signIn(page, server, admin);
		await page.goto(local(server, '/disk'));
		await page.getByRole('button', { name: /^Clean all, up to/ }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Clean all of these' }).click();
		await expect.poll(() => asked).toBe(true);
		await page.keyboard.press('Escape');
		await outAndIn(page, admin);
		answer();
		await goTo(page, '/servers/local/logs');
		await expect(tabs(page)).toBeVisible();
		await page.waitForTimeout(3000);
		for (const name of ['docker.prune', 'host.disk_clean_logs', 'host.disk_clean_packages']) expect(bodies(h, name), name).toHaveLength(0);
		await expect(end(page)).toBeEmpty();
	});

	test('Signing out drops the message about a change that had ended', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await makeSwap(page, server);
		await page.keyboard.press('Escape');
		h.job = DONE;
		await expect(end(page)).toContainText('Making the swap file:', { timeout: 15_000 });
		await outAndIn(page, admin);
		await goTo(page, '/servers/local/logs');
		await expect(tabs(page)).toBeVisible();
		await expect(end(page)).toBeEmpty();
	});

	test('A lost answer is not "not started": the server\'s jobs are read, and it is said to be unknown, also with the dialog closed', async ({ page, server, admin }) => {
		const h = await fake(page);
		let lose!: () => void;
		const held = new Promise<void>((r) => (lose = r));
		await page.route('**/api/v1/actions/host.swap_make', async (r) => {
			await held;
			await r.abort();
		});
		await signIn(page, server, admin);
		await makeSwap(page, server);
		await page.keyboard.press('Escape');
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		const before = bodies(h, 'host.jobs_status').length;
		lose();
		await expect(end(page)).toContainText('ServerDock does not know whether it started', { timeout: 10_000 });
		await expect(end(page)).toContainText('A job is running on the server now');
		await expect(end(page)).toContainText('Not known how it ended. This server: Making the swap file:');
		await expect(end(page)).not.toContainText('not started');
		expect(bodies(h, 'host.jobs_status').length).toBeGreaterThan(before);
	});

	test('A lost answer with the dialog open is Unknown, and no button there asks again', async ({ page, server, admin }) => {
		await fake(page);
		await page.route('**/api/v1/actions/host.swap_make', (r) => r.abort());
		await signIn(page, server, admin);
		await makeSwap(page, server);
		const dlg = page.getByRole('dialog');
		await expect(dlg.getByTestId('run-result')).toContainText('ServerDock does not know whether it started');
		await expect(dlg.getByTestId('run-steps')).toContainText('Unknown');
		await expect(dlg.getByTestId('run-result')).toContainText('Not known how it ended.');
		await expect(dlg.getByRole('button', { name: 'Make swap file' })).toHaveCount(0);
		await noScroll(page);
		await expectNoAxeViolations(page, 'a lost answer');
	});

	test('A proxy\'s timeout page is a lost answer, not a failure', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await page.route('**/api/v1/actions/host.swap_make', (r) => r.fulfill({ status: 524, contentType: 'text/html', body: '<h1>A timeout occurred</h1>' }));
		await signIn(page, server, admin);
		await makeSwap(page, server);
		await expect(result(page)).toContainText('ServerDock does not know whether it started');
		await expect(result(page)).not.toContainText('Failed.');
	});

	test('A page left and opened again while its change goes on is read again when it ends', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await makeSwap(page, server);
		await page.keyboard.press('Escape');
		await tabs(page).getByRole('link', { name: 'Logs' }).click();
		await tabs(page).getByRole('link', { name: 'Settings' }).click();
		await expect(page.getByRole('button', { name: 'Make swap file' })).toBeVisible();
		await page.waitForLoadState('networkidle');
		const reads = bodies(h, 'host.ssh_keys').length;
		h.job = DONE;
		await expect(end(page)).toContainText('Done.', { timeout: 15_000 });
		await expect.poll(() => bodies(h, 'host.ssh_keys').length).toBe(reads + 1);
	});

	test('What was pasted into the key field does not outlive the page', async ({ page, server, admin }) => {
		await fake(page);
		await signIn(page, server, admin);
		await page.goto(local(server, '/logs'));
		await tabs(page).getByRole('link', { name: 'Settings' }).click();
		await page.getByRole('button', { name: 'Add key' }).click();
		const field = page.getByRole('dialog').getByLabel('Public key');
		await field.fill('-----BEGIN OPENSSH PRIVATE KEY-----');
		// The field itself is held on to: it is emptied, not only taken off the page.
		const held = (await field.elementHandle())!;
		await page.goBack();
		await expect(page).toHaveURL(/\/logs$/);
		expect(await held.evaluate((e) => (e as HTMLTextAreaElement).value)).toBe('');
		await tabs(page).getByRole('link', { name: 'Settings' }).click();
		await page.getByRole('button', { name: 'Add key' }).click();
		await expect(field).toHaveValue('');
	});

	test('One answer that cannot be read while following is a failed look, not the end', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued });
		h.job = DONE;
		let bad = 1;
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: 'Make swap file' }).click();
		await page.route('**/api/v1/actions/host.jobs_status', (r) => (bad-- > 0 ? r.fulfill({ contentType: 'text/html', body: '<p>Just a moment</p>' }) : r.fallback()));
		await page.getByRole('dialog').getByRole('button', { name: 'Make swap file' }).click();
		await expect(result(page)).toContainText('A 2 GB swap file is in use', { timeout: 10_000 });
	});

	test('A refusal while following stops at once, says this session may not see the job, and frees the place', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued });
		let looks = 0;
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: 'Make swap file' }).click();
		await page.route('**/api/v1/actions/host.jobs_status', (r) => (looks++, r.fulfill(error(403, 'denied', 'Only an administrator may do this.'))));
		await page.getByRole('dialog').getByRole('button', { name: 'Make swap file' }).click();
		await expect(result(page)).toContainText('This session may not see the job, so how it ended is not known here.');
		// The look that was refused, and the page reading its state again as the change ended. Then nothing.
		await page.waitForTimeout(500);
		const then = looks;
		expect(then).toBeLessThanOrEqual(2);
		await page.waitForTimeout(3500);
		expect(looks).toBe(then);
		await page.keyboard.press('Escape');
		await page.getByRole('button', { name: 'Make swap file' }).click();
		await expect(page.getByRole('dialog').getByRole('button', { name: 'Make swap file' })).toBeVisible();
		expect(bodies(h, 'host.swap_make')).toHaveLength(1);
	});

	test('A session that ended while following signs out, and nothing more is asked', async ({ page, server, admin }) => {
		await fake(page, { 'host.swap_make': queued });
		let looks = 0;
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: 'Make swap file' }).click();
		await page.route('**/api/v1/actions/host.jobs_status', (r) => (looks++, r.fulfill(error(401, 'revoked', 'The session was ended.'))));
		await page.getByRole('dialog').getByRole('button', { name: 'Make swap file' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=revoked/);
		await page.waitForTimeout(3500);
		expect(looks).toBe(1);
	});

	test('A closed change is looked at every five seconds, and not at all once it ended', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await makeSwap(page, server);
		await page.keyboard.press('Escape');
		await tabs(page).getByRole('link', { name: 'Logs' }).click();
		await page.waitForTimeout(1600);
		const at = bodies(h, 'host.jobs_status').length;
		await page.waitForTimeout(6000);
		expect(bodies(h, 'host.jobs_status').length - at).toBeLessThanOrEqual(2);
		h.job = DONE;
		await expect(end(page)).toContainText('Making the swap file:', { timeout: 15_000 });
		const ended = bodies(h, 'host.jobs_status').length;
		await page.waitForTimeout(6000);
		expect(bodies(h, 'host.jobs_status').length).toBe(ended);
	});

	test('The end of a change names its server and is not shown on another server\'s pages', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.swap_make': queued });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/servers.get', async (r) => {
			if (r.request().postDataJSON()?.name !== 'web-2') return r.fallback();
			await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { name: 'web-2', status: 'active' } }) });
		});
		await makeSwap(page, server);
		await page.keyboard.press('Escape');
		await goTo(page, '/servers/web-2/logs');
		await expect(page.getByTestId('only-here')).toBeVisible();
		const looked = bodies(h, 'host.jobs_status').length;
		h.job = DONE;
		await expect.poll(() => bodies(h, 'host.jobs_status').length, { timeout: 15_000 }).toBeGreaterThan(looked);
		await page.waitForTimeout(500);
		await expect(page.getByText('Making the swap file:')).toHaveCount(0);
		await goTo(page, '/servers/local/logs');
		await expect(end(page)).toContainText('This server: Making the swap file:');
	});

	for (const [what, from, read, start] of [
		['Services', '/services', 'host.services', async (page: Page) => {
			await page.getByRole('button', { name: /^All/ }).click();
			await page.getByRole('button', { name: 'Actions for cron' }).click();
			await page.getByRole('button', { name: 'Restart', exact: true }).click();
			await page.getByRole('dialog').getByRole('button', { name: 'Restart cron' }).click();
		}],
		['Settings', '/settings', 'host.ssh_keys', (page: Page) => page.getByRole('button', { name: 'Make swap file' }).click().then(() => page.getByRole('dialog').getByRole('button', { name: 'Make swap file' }).click())],
		['Check everything', '/check', 'host.check', (page: Page) => page.getByRole('button', { name: 'Fix nightly-report.service' }).click().then(() => page.getByRole('dialog').getByRole('button', { name: 'Fix nightly-report.service' }).click())]
	] as const) {
		test(`${what}: a change that ends after the tab was left reads nothing for that tab`, async ({ page, server, admin, allow5xx }) => {
			allow5xx();
			const h = await fake(page, { 'host.service_control': queued, 'host.swap_make': queued });
			h.job = { ...DONE, state: 'running', outcome: 'running' };
			await signIn(page, server, admin);
			await page.goto(local(server, from));
			await start(page);
			await expect(page.getByTestId('run-steps')).toBeVisible();
			await page.keyboard.press('Escape');
			// The Disk tab reads none of the three, so a read after this is the left tab's own.
			await tabs(page).getByRole('link', { name: 'Disk' }).click();
			const reads = bodies(h, read).length;
			h.job = DONE;
			await expect(end(page)).toContainText('Done.', { timeout: 15_000 });
			await page.waitForTimeout(500);
			expect(bodies(h, read)).toHaveLength(reads);
		});
	}

	test('Check: when ServerDock\'s own part cannot be read, the alert does not call the new server lines old', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await signIn(page, server, admin);
		await page.goto(local(server, '/check'));
		await expect(page.locator('li[data-state]').filter({ hasText: 'DNS records' })).toBeVisible();
		await page.route('**/api/v1/actions/domains.list', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: {} }) }));
		await page.getByRole('button', { name: 'Check again' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'could not be read' });
		await expect(alert).toContainText('ServerDock’s own lines could not be read: they are from the check before.');
		await expect(alert).not.toContainText('of the server');
		await expect(page.getByRole('button', { name: 'Check again' })).not.toHaveAttribute('aria-disabled', 'true');
	});

	test('The key field is emptied on Cancel and on refusal, keeps a second key being typed, and empties the one the server added', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.ssh_key_add': queued });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		const dlg = page.getByRole('dialog');
		const field = dlg.getByLabel('Public key');
		const add = () => page.getByRole('button', { name: 'Add key' }).click();
		// Not a public key line: PuTTY's file, and a key body without its header. Emptied and refused; Cancel empties too.
		for (const text of ['PuTTY-User-Key-File-3: ssh-ed25519\nPrivate-Lines: 1\nAAAAIsecret', 'b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ']) {
			await add();
			await field.fill(text);
			await dlg.getByRole('button', { name: 'Continue' }).click();
			await expect(dlg.getByRole('alert')).toContainText(/public/i);
			await expect(field).toHaveValue('');
			await field.fill(text);
			await dlg.getByLabel('Name (optional)').fill('mine');
			await dlg.getByRole('button', { name: 'Cancel' }).click();
			await add();
			await expect(field).toHaveValue('');
			await expect(dlg.getByLabel('Name (optional)')).toHaveValue('');
			await page.keyboard.press('Escape');
		}
		const key = (c: string) => `ssh-ed25519 ${c.repeat(40)} me@laptop`;
		await add();
		await field.fill(key('A'));
		await dlg.getByRole('button', { name: 'Continue' }).click();
		await dlg.getByLabel('6-digit code').fill('123456');
		await dlg.getByRole('button', { name: 'Add key' }).click();
		await expect(dlg.getByTestId('run-steps')).toBeVisible();
		await dlg.getByRole('button', { name: 'Close' }).click();
		// A second one is being typed while the first is added: it is left alone.
		await add();
		await field.fill(key('B'));
		h.job = DONE;
		await expect(end(page)).toContainText('Adding the SSH key:', { timeout: 15_000 });
		await expect(field).toHaveValue(key('B'));
		await page.keyboard.press('Escape');
		// The one the server added is not kept.
		await add();
		await field.fill(key('C'));
		await dlg.getByRole('button', { name: 'Continue' }).click();
		await dlg.getByLabel('6-digit code').fill('123456');
		await dlg.getByRole('button', { name: 'Add key' }).click();
		await expect(result(page)).toContainText('is added');
		await dlg.getByRole('button', { name: 'Close' }).click();
		await add();
		await expect(field).toHaveValue('');
	});
});

for (const [what, fail] of [
	['is refused', (r: Route) => r.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'internal', message: 'It broke.' } }) })],
	['gets no answer', (r: Route) => r.abort()]
] as const) {
	test(`A sign-out that ${what} does not say "You signed out."`, async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await page.goto(server.baseURL);
		await page.route('**/api/v1/auth/logout', fail);
		const out = async () => {
			await page.getByRole('banner').getByRole('button', { name: 'Account menu' }).click();
			await page.getByRole('banner').getByRole('button', { name: 'Sign out' }).click();
		};
		await out();
		await expect(page.getByRole('alert').filter({ hasText: 'You may still be signed in' })).toBeVisible();
		await expect(page).not.toHaveURL(/signed-out/);
		await page.unroute('**/api/v1/auth/logout');
		await out();
		await expect(page).toHaveURL(/\/signed-out\?reason=signed_out/);
	});
}

test.describe('The pages of the server: what the third review asked', () => {
	const local = (server: { baseURL: string }, sub: string) => `${server.baseURL}/servers/local${sub}`;
	const end = (page: Page) => page.getByTestId('run-ended');
	const card = (page: Page) => page.getByTestId('host-shell');

	test('Terminal: how turning it on or off ended is said when its button goes away, and the heading has the focus', async ({ page, server, admin }) => {
		const shell: Record<string, unknown> = { enabled: false };
		const h = await fake(page, { 'terminal.list': () => ({ shell, terminals: [] }), 'host.terminal_on': queued, 'host.terminal_off': queued });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await signIn(page, server, admin);
		await page.goto(local(server, '/terminal'));
		const dlg = page.getByRole('dialog');
		await card(page).getByLabel('Linux user it runs as').selectOption('deploy');
		await card(page).getByRole('button', { name: 'Turn on terminal' }).click();
		await dlg.getByLabel('6-digit code').fill('123456');
		const typed = dlg.getByLabel(/to confirm/);
		if (await typed.count()) await typed.fill('vps-1');
		await dlg.getByRole('button', { name: 'Turn terminal on' }).click();
		await expect(dlg.getByTestId('run-steps')).toBeVisible();
		h.job = { ...DONE, state: 'failed', outcome: 'failed' };
		await expect(end(page)).toContainText('Failed. This server: Turning the terminal on', { timeout: 15_000 });
		await expect(page.locator('#main h1')).toBeFocused();

		Object.assign(shell, { enabled: true, account: 'deploy', server_name: 'vps-1' });
		h.job = { ...DONE, state: 'running', outcome: 'running' };
		await page.reload();
		await card(page).getByRole('button', { name: 'Turn off the terminal' }).click();
		await dlg.getByRole('button', { name: 'Turn terminal off' }).click();
		await expect(dlg.getByTestId('run-steps')).toBeVisible();
		delete shell.account;
		shell.enabled = false;
		h.job = DONE;
		await expect(end(page)).toContainText('Done. This server: Turning the terminal off', { timeout: 15_000 });
		await expect(page.locator('#main h1')).toBeFocused();
	});

	test('Terminal: "Try again" for the users leaves the focus on the heading', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		let broken = true;
		await fake(page, { 'terminal.list': () => ({ shell: { enabled: false }, terminals: [] }), 'host.ssh_keys': () => (broken ? { refuse: [503, 'unavailable', 'The keys could not be read.'] } : SERVER_READS['host.ssh_keys']()) });
		await signIn(page, server, admin);
		await page.goto(local(server, '/terminal'));
		const again = card(page).getByRole('button', { name: 'Try again' });
		await expect(again).toBeVisible();
		broken = false;
		await again.click();
		await expect(page.locator('#main h1')).toBeFocused();
	});

	test('Disk: an empty item says no more than its size', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, { 'host.server_settings': () => ({ ...SERVER_READS['host.server_settings'](), journal_bytes: 0 }) });
		await signIn(page, server, admin);
		await page.goto(local(server, '/disk'));
		const row = page.locator('ul.items li').filter({ hasText: 'Old system logs' });
		await expect(row.locator('.size')).toHaveText(/^0/);
		await expect(row).not.toContainText('There is nothing to free.');
		await expect(row.getByRole('button', { name: /^Free/ })).not.toHaveAttribute('aria-describedby', /./);
	});

	test('Clean all: a first step that was partly done is not "not started", and the others are still asked for', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const h = await fake(page, {
			'cleanup.run': () => ({ refuse: [503, 'unavailable', 'Docker did not remove image X; 3 removed before it'] }),
			'docker.prune': () => ({ summary: 'Removed 1 container.' }),
			'host.disk_clean_logs': queued,
			'host.disk_clean_packages': queued
		});
		h.job = DONE;
		await signIn(page, server, admin);
		await page.goto(local(server, '/disk'));
		await page.getByRole('button', { name: /^Clean all, up to/ }).click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Clean all of these' }).click();
		await expect(dlg.getByTestId('run-steps')).toContainText('3 removed before it');
		await expect.poll(() => bodies(h, 'host.disk_clean_logs').length, { timeout: 15_000 }).toBe(1);
		await expect(dlg).not.toContainText('not started');
	});

	test('SSH keys: a private key in the name, or a second line after the key, is refused and emptied', async ({ page, server, admin }) => {
		const h = await fake(page, { 'host.ssh_key_add': queued });
		await signIn(page, server, admin);
		await page.goto(local(server, '/settings'));
		await page.getByRole('button', { name: 'Add key' }).click();
		const dlg = page.getByRole('dialog');
		const key = `ssh-ed25519 ${'A'.repeat(40)}`;
		const name = dlg.getByLabel('Name (optional)');
		await name.fill('-----BEGIN OPENSSH PRIVATE KEY-----');
		await dlg.getByLabel('Public key').fill(key);
		await dlg.getByRole('button', { name: 'Continue' }).click();
		await expect(dlg.getByRole('alert')).toContainText('private key');
		await expect(name).toHaveValue('');
		await dlg.getByLabel('Public key').fill(`${key}\nb3BlbnNzaC1rZXktdjE`);
		await dlg.getByRole('button', { name: 'Continue' }).click();
		await expect(dlg.getByLabel('Public key')).toHaveValue('');
		await expect(dlg.getByRole('alert')).toContainText('Paste one line');
		expect(bodies(h, 'host.ssh_key_add')).toHaveLength(0);
	});
});
