import type { Page } from '@playwright/test';
import { refusal } from './domains-helpers';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockExposure, mockServices } from './seed';

// Plan 0030 (server updates from the panel): the "Waiting updates" card on the server's Updates tab (plan 0049) and the ShieldDock row link.
// Every answer is mocked: the card follows what root writes, and a test server has no root. E1-E7 of the plan.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-13T10:04:00Z';
type Run = { seq: number; kind: string; state: string; reason?: string; message?: string; started_at: string; finished_at?: string; interrupted: boolean; restart_needed?: string };
type St = Record<string, unknown> & { run?: Run };
const SHA = 'ab'.repeat(32);
const base = (over: St = {}): St => ({
	state: 'on', hostname: 'vps-1', boot_id: 'boot-a', uptime_s: 90_000, checked: true, last_check_at: new Date(Date.now() - 3600_000).toISOString(), pending: 12, security: 3, docker: false,
	automatic: 'on', restart_needed: 'off', dpkg_interrupted: false, list_sha256: SHA, ...over
});
const job = (id: number, state: string, error?: string) => ({ id, state, ...(error ? { error } : {}) });
/** The card's one announcement channel: a polite status line and an assertive alert. */
const said = (card: import('@playwright/test').Locator) => card.locator('.alerts [role="status"]');
const alerted = (card: import('@playwright/test').Locator) => card.locator('.alerts [role="alert"]');
const PKGS = { at: AT, pending: 2, security: 1, more: 0, packages: [{ name: 'libc6', from: '2.39-0ubuntu8.3', to: '2.39-0ubuntu8.4', security: true }, { name: 'curl', from: '8.5.0-2', to: '8.5.0-3' }] };
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const step = (page: Page) => page.getByRole('dialog', { name: 'Confirm it is you' });

/** Serves host.updates_status from `cur.s`, counting each call. Tests change `cur.s` to move the server on. */
async function serve(page: Page, cur: { s: St; log?: unknown; calls: Record<string, number>; bodies?: Record<string, unknown>; jobId?: number }) {
	cur.calls = {};
	cur.bodies = {};
	await page.route('**/api/v1/actions/host.*', (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		cur.calls[name] = (cur.calls[name] ?? 0) + 1;
		const out = name === 'host.updates_status' ? cur.s : name === 'host.updates_log' ? cur.log : name === 'host.updates_packages' ? PKGS : { job: cur.jobId ?? 1, kind: 'check', status: 'queued' };
		cur.bodies![name] = route.request().postDataJSON();
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: out }) });
	});
}
async function open(page: Page, server: { baseURL: string }, admin: Parameters<typeof signIn>[2], srv: Parameters<typeof signIn>[1]) {
	await signIn(page, srv, admin);
	await page.goto(`${server.baseURL}/servers/local/updates`);
	return page.locator('#server-updates-title').locator('xpath=ancestor::*[@data-updates][1]');
}
const running = (kind: string, over: Partial<Run> = {}): Run => ({ seq: 4, kind, state: 'running', started_at: AT, interrupted: false, ...over });

test.describe('Server (Linux) updates', () => {
	test('E1: the four states and the last refusal sentence', async ({ page, server, admin }) => {
		const cur = { s: base({ state: 'off' }) as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByTestId('host-off')).toContainText('Turned off on this server');
		await expect(card.getByRole('button', { name: 'Check for updates' })).toHaveCount(0);
		for (const [state, text] of [['not_set_up', 'Not set up on this server yet'], ['unavailable', 'Not available on this system']] as const) {
			cur.s = base({ state });
			await card.getByRole('button', { name: 'Refresh server updates' }).click();
			await expect(card.getByTestId('host-off')).toContainText(text);
		}
		cur.s = base({ last_refusal: { kind: 'check', reason: 'too_soon', message: 'The lists were refreshed a moment ago. Try again in a few minutes.', at: AT } });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByTestId('host-pending')).toContainText('12 updates, 3 security. Last check:');
		await expect(card.getByTestId('host-refusal')).toContainText('The server refused the last check');
		await expect(card.getByTestId('host-refusal')).toContainText('Try again in a few minutes.');
		await expect(card.getByText('Automatic security updates')).toBeVisible();
		await expectNoAxeViolations(page, 'Settings Updates, server updates on');
	});

	test('E2: Check asks for no code, shows the live log, says each state in words, stops polling at the end and while hidden', async ({ page, server, admin }) => {
		const cur = { s: base({ checked: false, pending: 0, last_check_at: undefined }) as St, log: { text: '', seq: 4, running: true, cut: false }, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await card.getByRole('button', { name: 'Check for updates' }).click();
		await expect(step(page)).toHaveCount(0);
		await expect(said(card)).toContainText('Requested. Waiting for the server to start it.');
		cur.s = base({ job: job(1, 'running'), run: running('check'), checked: false, pending: 0, last_check_at: undefined });
		cur.log = { text: 'Hit:1 https://archive.ubuntu.com/ubuntu noble InRelease\nReading package lists...', seq: 4, running: true, cut: false };
		const log = card.getByRole('log', { name: 'Update output' });
		await expect(log).toContainText('Reading package lists...', { timeout: 10_000 });
		await expect(log).toHaveAttribute('aria-live', 'off');
		await expect(card.getByRole('button', { name: 'Copy output' })).toBeVisible();
		await expect(said(card)).toHaveText('Check running');
		// The job ends: said in words, and one more look at the log, then no more calls.
		cur.s = base({ job: job(1, 'succeeded'), run: running('check', { state: 'succeeded', finished_at: AT }) });
		cur.log = { text: 'Reading package lists... Done', seq: 4, running: false, cut: false };
		await expect(said(card)).toHaveText('Check finished', { timeout: 10_000 });
		await expect(card.getByTestId('host-run')).toContainText('Check finished');
		await page.waitForTimeout(500);
		const after = { ...cur.calls };
		await page.waitForTimeout(5000);
		expect(cur.calls).toEqual(after);
		// A new run with the same state is said again (it is another run).
		cur.s = base({ job: job(2, 'running'), run: running('check', { seq: 5 }) });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(said(card)).toHaveText('Check running');
		cur.s = base({ job: job(2, 'succeeded'), run: running('check', { seq: 5, state: 'succeeded', finished_at: AT }) });
		await expect(said(card)).toHaveText('Check finished', { timeout: 10_000 });
		// A running run, then the page goes to the background: nothing is asked for while it is hidden.
		cur.s = base({ job: job(3, 'running'), run: running('check', { seq: 6 }) });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByTestId('host-run')).toContainText('running');
		await page.evaluate(() => {
			Object.defineProperty(document, 'hidden', { configurable: true, get: () => true });
			document.dispatchEvent(new Event('visibilitychange'));
		});
		await page.waitForTimeout(500);
		const hidden = { ...cur.calls };
		await page.waitForTimeout(5000);
		expect(cur.calls).toEqual(hidden);
		await expectNoAxeViolations(page, 'Settings Updates, live log');
	});

	test('E3: the Install dialog names the server; it sends the list that was shown; Docker only when flagged; a changed list says so once and shows the list', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await card.getByRole('button', { name: 'Install 12 updates' }).click();
		let dlg = page.getByRole('dialog', { name: 'Install 12 updates on vps-1?' });
		await expect(dlg).toBeVisible();
		await expect(dlg).toContainText('Your apps keep running. Configuration files you edited are kept, and nothing is removed.');
		await expect(dlg).toContainText('It can take several minutes.');
		await expect(dlg).not.toContainText('Docker is in this update');
		await expect(dlg.getByRole('button', { name: 'Install 12 updates' })).toBeVisible();
		await expectNoAxeViolations(page, 'Install dialog');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		await expect(card.getByRole('button', { name: 'Install 12 updates' })).toBeFocused();
		expect(cur.calls['host.updates_upgrade']).toBeUndefined();
		cur.s = base({ docker: true });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByText('Docker is in this update.').first()).toBeVisible();
		await card.getByRole('button', { name: 'Install 12 updates' }).click();
		dlg = page.getByRole('dialog', { name: 'Install 12 updates on vps-1?' });
		await expect(dlg).toContainText('Docker is in this update. Installing it restarts Docker');
		await dlg.getByRole('button', { name: 'Install 12 updates' }).click();
		await expect(said(card)).toContainText('Requested. Waiting for the server to start it.');
		expect(cur.calls['host.updates_upgrade']).toBe(1);
		expect(cur.bodies!['host.updates_upgrade']).toEqual({ list_sha256: SHA });
		// Root found a changed list: said once, in the fixed words, with the new list open.
		cur.s = base({ job: job(1, 'failed', 'The list changed. Review the new list below and install again.'), run: { seq: 5, kind: 'upgrade', state: 'failed', reason: 'changed', message: 'The list changed. Review the new list below and install again.', started_at: AT, finished_at: AT, interrupted: false } });
		await expect(alerted(card)).toContainText('The list changed. Review the new list below and install again.', { timeout: 10_000 });
		await expect(card.getByText('The list changed. Review the new list below and install again.')).toHaveCount(2); // the alert and the standing warning, never a third time
		await expect(card.getByTestId('host-packages')).toContainText(/libc6[\s\S]*2\.39-0ubuntu8\.3[\s\S]*2\.39-0ubuntu8\.4/);
	});

	test('E3b: a job that failed before any run says its fixed text, and the buttons work again', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number>, jobId: 7 };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await card.getByRole('button', { name: 'Check for updates' }).click();
		await expect(said(card)).toContainText('Requested.');
		await expect(card.getByRole('button', { name: 'Check for updates' })).toHaveAttribute('aria-disabled', 'true');
		await expect(card.getByTestId('host-busy')).toHaveText('A request is waiting for the server to start it.');
		await expect(card.getByRole('button', { name: 'Check for updates' })).toHaveAttribute('aria-describedby', 'host-why');
		const text = 'The server did not pick up the request. Check `sudo systemctl status serverdock-host-update-check.path`; if it failed, run `sudo systemctl reset-failed serverdock-host-update-check.path`.';
		cur.s = base({ job: job(7, 'failed', text) });
		await expect(alerted(card)).toContainText('The server did not pick up the request.', { timeout: 10_000 });
		await expect(card.getByRole('button', { name: 'Check for updates' })).not.toHaveAttribute('aria-disabled', 'true');
		// A new request clears the old words. The server gives it a new job id, as a real one does: a reused id would be
		// the failed job 7, which the page rightly reports again on its next poll.
		cur.jobId = 8;
		await card.getByRole('button', { name: 'Check for updates' }).click();
		await expect(alerted(card)).toHaveText('');
		await expect(said(card)).toContainText('Requested.');
	});

	test('E4: Restart shows only when needed; the reconnect screen says a restart is under way, reloads on a new boot, and says so after', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByRole('button', { name: 'Restart server' })).toHaveCount(0);
		cur.s = base({ restart_needed: 'on' });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await card.getByRole('button', { name: 'Restart server' }).click();
		const dlg = page.getByRole('dialog', { name: 'Restart vps-1?' });
		await expect(dlg).toContainText('Every app on it stops for 1 to 3 minutes, then starts again.');
		await expect(dlg).toContainText('If the server does not come back, use your provider');
		await page.evaluate(() => ((window as unknown as { marker: number }).marker = 1));
		await dlg.getByRole('button', { name: 'Restart vps-1' }).click();
		cur.s = base({ restart_needed: 'on', job: job(1, 'running'), run: running('reboot', { state: 'rebooting' }) });
		const screen = card.getByTestId('host-reconnect');
		await expect(screen).toContainText('Restarting vps-1. This page reconnects by itself.', { timeout: 10_000 });
		await expect(card.getByTestId('host-run')).toContainText('Restart in progress');
		await expect(said(card)).toContainText('Restarting vps-1');
		// The server goes away (probes fail) and the card says so.
		await page.unroute('**/api/v1/actions/host.*');
		await page.route('**/api/v1/actions/host.*', (r) => r.abort());
		await expect(screen).toContainText('The server is not answering yet (since', { timeout: 15_000 });
		// Said once: the general stale line is not repeated while restarting.
		await expect(card.getByTestId('host-stale')).toHaveCount(0);
		// It comes back with another boot: the page reloads and says it is back.
		await page.unroute('**/api/v1/actions/host.*');
		cur.s = base({ boot_id: 'boot-b', uptime_s: 20, job: job(1, 'succeeded'), run: running('reboot', { state: 'rebooting', interrupted: true }) });
		await serve(page, cur);
		await page.waitForEvent('load', { timeout: 20_000 });
		await expect.poll(() => page.evaluate(() => (window as unknown as { marker?: number }).marker)).toBeUndefined();
		const heading = page.getByRole('heading', { name: 'Waiting updates' });
		await expect(heading).toBeFocused();
		await expect(said(page.locator('#server-updates-title').locator('xpath=ancestor::*[@data-updates][1]'))).toContainText('Back online after a restart. Services are being checked.');
		await expect(page.getByTestId('host-reconnect')).toHaveCount(0);
		await expect(page.getByTestId('host-run')).toContainText('Restart finished: the server is back');
	});

	test('E4b: a new boot id alone reloads, and the reconnect screen gives up after about 10 minutes', async ({ page, server, admin }) => {
		const cur = { s: base({ restart_needed: 'on', job: job(1, 'running'), run: running('reboot', { state: 'rebooting' }) }) as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByTestId('host-reconnect')).toBeVisible();
		// The server answers with another boot without a failed probe in between: that proves the restart.
		cur.s = base({ boot_id: 'boot-c', job: job(1, 'running'), run: running('reboot', { state: 'rebooting' }) });
		await page.waitForEvent('load', { timeout: 20_000 });
		await expect(page.getByRole('heading', { name: 'Waiting updates' })).toBeFocused();
	});

	test('E4c: still not back after 10 minutes: an alert names the provider console', async ({ page, server, admin }) => {
		await page.clock.install({ time: new Date() });
		const cur = { s: base({ restart_needed: 'on', job: job(1, 'running'), run: running('reboot', { state: 'rebooting' }) }) as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByTestId('host-reconnect')).toBeVisible();
		await page.unroute('**/api/v1/actions/host.*');
		await page.route('**/api/v1/actions/host.*', (r) => r.abort());
		await page.clock.fastForward('11:00');
		await expect(alerted(card)).toContainText("Still not back after 10 minutes. Use your provider's console.", { timeout: 20_000 });
	});

	test('E5: keyboard only: a dialog traps focus and returns it; the log region and the status are named; a failed run is an alert', async ({ page, server, admin }) => {
		const cur = { s: base({ job: job(1, 'running'), run: running('upgrade') }) as St, log: { text: 'Unpacking libc6 ...', seq: 4, running: true, cut: false }, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByRole('log', { name: 'Update output' })).toContainText('Unpacking libc6');
		await expect(card.getByRole('button', { name: 'Check for updates' })).toHaveAttribute('aria-disabled', 'true');
		await expect(card.getByTestId('host-busy')).toHaveText('A run is in progress.');
		// The run fails: it is an alert with its reason, not a quiet status.
		cur.s = base({ restart_needed: 'on', job: job(1, 'failed', 'The update failed. See the output of the run.'), run: running('upgrade', { state: 'failed', reason: 'apt_failed', message: 'The update failed. See the output of the run.', finished_at: AT }) });
		await expect(alerted(card)).toContainText('Install failed. The update failed. See the output of the run.', { timeout: 10_000 });
		const restart = card.getByRole('button', { name: 'Restart server' });
		await restart.focus();
		await page.keyboard.press('Enter');
		const dlg = page.getByRole('dialog', { name: 'Restart vps-1?' });
		// nothing to fill in: it starts at the heading, and Cancel comes first
		await expect(dlg.getByRole('heading')).toBeFocused();
		await page.keyboard.press('Tab');
		await expect(dlg.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await page.keyboard.press('Tab');
		await expect(dlg.getByRole('button', { name: 'Restart vps-1' })).toBeFocused();
		await page.keyboard.press('Shift+Tab');
		await expect(dlg.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await page.keyboard.press('Escape');
		await expect(dlg).toBeHidden();
		await expect(restart).toBeFocused();
		await expect(card.getByTestId('host-run')).toContainText('Install failed');
		await expectNoAxeViolations(page, 'Settings Updates, keyboard');
	});

	test('E5b: after an install was asked for, focus is in the card, and it stays there when the Install button is gone', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await card.getByRole('button', { name: 'Install 12 updates' }).click();
		const dlg = page.getByRole('dialog', { name: 'Install 12 updates on vps-1?' });
		await dlg.getByRole('button', { name: 'Install 12 updates' }).click();
		const inCard = () => page.evaluate(() => !!document.activeElement?.closest('[data-updates]'));
		await expect.poll(inCard).toBe(true);
		cur.s = base({ checked: true, pending: 0, security: 0, list_sha256: undefined, job: job(1, 'succeeded'), run: running('upgrade', { state: 'succeeded', finished_at: AT }) });
		await expect(said(card)).toHaveText('Install finished', { timeout: 10_000 });
		await expect(card.getByText('Everything was up to date at the last check.')).toBeVisible();
		expect(await inCard()).toBe(true);
	});

	test('E5c: a poll that fails says so with the time and recovers; the first load never stays on "Loading"', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/host.updates_status', (r) => r.abort());
		await page.goto(`${server.baseURL}/servers/local/updates`);
		const card = page.locator('#server-updates-title').locator('xpath=ancestor::*[@data-updates][1]');
		await expect(card.getByText('Could not read the state of the server updates.')).toBeVisible();
		await expect(card.getByText('Loading…')).toHaveCount(0);
		await expect(card.getByTestId('host-stale')).toContainText('Could not reach the server since');
		await page.unroute('**/api/v1/actions/host.updates_status');
		await card.getByRole('button', { name: 'Try again' }).click();
		await expect(card.getByTestId('host-pending')).toBeVisible();
		await expect(card.getByTestId('host-stale')).toHaveCount(0);
		// Later, a failed refresh keeps what was shown and says it may be out of date.
		await page.route('**/api/v1/actions/host.updates_status', (r) => r.abort());
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByTestId('host-stale')).toContainText('What you see may be out of date.');
		await expect(card.getByTestId('host-pending')).toBeVisible();
	});

	test('E5d: a stale check says why Install is missing; a name that is unknown blocks install and restart', async ({ page, server, admin }) => {
		const cur = { s: base({ last_check_at: new Date(Date.now() - 30 * 3600_000).toISOString() }) as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByText('That is more than 24 hours ago')).toBeVisible();
		await expect(card.getByRole('button', { name: 'Install 12 updates' })).toHaveCount(0);
		cur.s = base({ hostname: '', restart_needed: 'on' });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByText('The server name is unknown.')).toBeVisible();
		await expect(card.getByRole('button', { name: 'Install 12 updates' })).toHaveCount(0);
		await expect(card.getByRole('button', { name: 'Restart server' })).toHaveCount(0);
	});

	test('E6: the layout fits the viewport, in every state; on a phone the buttons are full width', async ({ page, server, admin }) => {
		const cur = { s: base({ docker: true, restart_needed: 'on', last_refusal: { kind: 'upgrade', reason: 'busy', message: 'Another job is running. A restart would cut it short.', at: AT }, run: running('upgrade', { state: 'failed', reason: 'apt_failed', message: 'The update failed. See the output of the run.', finished_at: AT }) }) as St,
			log: { text: 'E: Sub-process /usr/bin/dpkg returned an error code (1) '.repeat(8), seq: 4, running: false, cut: true }, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByRole('log', { name: 'Update output' })).toBeVisible();
		await noScroll(page);
		if ((page.viewportSize()?.width ?? 1280) <= 480) {
			// One button takes the whole row; two share it.
			const free = await card.getByRole('button', { name: 'Check for updates' }).locator('xpath=..').evaluate((row) => {
				return row.getBoundingClientRect().right - Math.max(...[...row.children].map((b) => b.getBoundingClientRect().right));
			});
			expect(free).toBeLessThanOrEqual(1);
		}
		await card.getByRole('log', { name: 'Update output' }).focus();
		await expectNoAxeViolations(page, 'Settings Updates, a failed run, log focused');
		await card.getByRole('button', { name: 'Restart server' }).click();
		await noScroll(page);
		await expectNoAxeViolations(page, 'Settings Updates, a failed run');
	});

	test('E7: the ShieldDock updates row links to the updates of the server when the panel can install; the packages load and a failure shows in their place', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		await mockServices(page, []);
		await mockExposure(page, []);
		const row = (id: string, title: string) => ({ id, state: id === 'updates' ? 'warning' : 'ok', title, detail: 'No pending updates.', source: 'service', docs: `https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md#${id}` });
		await mockAction(page, 'shield.status', { checks: [row('updates', 'System updates'), row('firewall', 'Firewall')], access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts_delivered: true, app_protection: 'not_available', alerts: [] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const upd = page.locator('li[data-shield-check="updates"]');
		await expect(upd.getByRole('link', { name: 'Install updates' })).toHaveAttribute('href', '/servers/local/updates');
		await expect(page.locator('li[data-shield-check="firewall"]').getByRole('link', { name: 'Install updates' })).toHaveCount(0);
		cur.s = base({ state: 'off' });
		await page.reload();
		await expect(page.locator('li[data-shield-check="firewall"]')).toBeVisible();
		await expect(page.locator('li[data-shield-check="updates"]').getByRole('link', { name: 'Install updates' })).toHaveCount(0);
		cur.s = base();
		await page.goto(`${server.baseURL}/servers/local/updates`);
		const card = page.locator('#server-updates-title').locator('xpath=ancestor::*[@data-updates][1]');
		await expect(card.getByTestId('host-pending')).toBeVisible();
		await expect(card.getByTestId('host-packages')).toContainText(/libc6[\s\S]*2\.39-0ubuntu8\.3[\s\S]*2\.39-0ubuntu8\.4/);
		await expect(card.getByTestId('host-packages')).toContainText('Security');
		expect(cur.calls['host.updates_packages']).toBe(1);
		// A new list (another hash) clears the old one and loads again.
		cur.s = base({ list_sha256: 'cd'.repeat(32), pending: 13 });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect.poll(() => cur.calls['host.updates_packages']).toBe(2);
		// A failed load is said in the place of the list.
		await page.route('**/api/v1/actions/host.updates_packages', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify(refusal('internal', 'The list could not be read.')) }));
		cur.s = base({ list_sha256: 'ef'.repeat(32), pending: 14 });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByRole('alert').filter({ hasText: 'The list could not be read.' })).toBeVisible();
	});

	test('E8: "Restart server" in the menu asks also when the Updates tab is open already, every time; focus comes back', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByTestId('host-pending')).toBeVisible();
		const menu = page.locator('#main').getByRole('button', { name: 'Server', exact: true });
		const pick = async () => {
			await menu.click();
			await page.getByRole('button', { name: 'Restart server', exact: true }).click();
		};
		const dlg = page.getByRole('dialog', { name: 'Restart vps-1?' });
		for (let i = 0; i < 2; i++) {
			await pick();
			await expect(dlg).toBeVisible();
			await expect(page).toHaveURL(/\/updates$/);
			await page.keyboard.press('Escape');
			await expect(menu).toBeFocused();
		}
		// Updates turned off since: the status says why nothing is asked.
		cur.s = base({ state: 'off' });
		await card.getByRole('button', { name: 'Refresh server updates' }).click();
		await expect(card.getByTestId('host-off')).toBeVisible();
		await pick();
		await expect(said(card)).toContainText('The restart was not asked for. Turned off on this server');
		await expect(dlg).toHaveCount(0);
		expect(cur.calls['host.reboot']).toBeUndefined();
	});

	test('E8b: the restart asked for by its address says in the status that the state could not be read; focus stays', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/host.updates_status', (r) => r.abort());
		await page.goto(`${server.baseURL}/servers/local/updates?restart`);
		await expect(said(page.locator('[data-updates]'))).toContainText('The restart was not asked for. The state of the server updates could not be read.');
		await expect(page.getByRole('dialog')).toHaveCount(0);
	});
});
