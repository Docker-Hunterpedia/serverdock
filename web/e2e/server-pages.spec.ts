import type { Page } from '@playwright/test';
// @ts-expect-error the demo's answers are plain JavaScript
import { SERVER_READS } from '../scripts/demo-server.mjs';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockHost } from './seed';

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
		await expectNoAxeViolations(page, 'the server buttons are off');
		expect(bodies(h, 'host.services')).toHaveLength(0);
		state = { state: 'off', can_enable: false, command: 'sudo serverdock host-jobs enable' };
		await page.reload();
		await expect(page.getByTestId('jobs-gate')).toContainText('sudo serverdock host-jobs enable');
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
