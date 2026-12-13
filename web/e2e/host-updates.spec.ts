import type { Page } from '@playwright/test';
import { refusal } from './domains-helpers';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockExposure, mockServices } from './seed';

// Plan 0030 (server updates from the panel): the "Server (Linux) updates" card on Settings > Updates and the ShieldDock row link.
// Every answer is mocked: the card follows what root writes, and a test server has no root. E1-E7 of the plan.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-13T10:04:00Z';
type Run = { seq: number; kind: string; state: string; reason?: string; message?: string; started_at: string; finished_at?: string; interrupted: boolean; restart_needed?: string };
type St = Record<string, unknown> & { run?: Run };
const base = (over: St = {}): St => ({
	state: 'on', hostname: 'vps-1', boot_id: 'boot-a', uptime_s: 90_000, checked: true, last_check_at: new Date(Date.now() - 3600_000).toISOString(), pending: 12, security: 3, docker: false,
	automatic: 'on', restart_needed: 'off', dpkg_interrupted: false, ...over
});
const PKGS = { at: AT, pending: 2, security: 1, more: 0, packages: [{ name: 'libc6', from: '2.39-0ubuntu8.3', to: '2.39-0ubuntu8.4', security: true }, { name: 'curl', from: '8.5.0-2', to: '8.5.0-3' }] };
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const step = (page: Page) => page.getByRole('dialog', { name: 'Confirm it is you' });

/** Serves host.updates_status from `cur.s`, counting each call. Tests change `cur.s` to move the server on. */
async function serve(page: Page, cur: { s: St; log?: unknown; calls: Record<string, number> }) {
	cur.calls = {};
	await page.route('**/api/v1/actions/host.*', (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		cur.calls[name] = (cur.calls[name] ?? 0) + 1;
		const out = name === 'host.updates_status' ? cur.s : name === 'host.updates_log' ? cur.log : name === 'host.updates_packages' ? PKGS : { job: 1, kind: 'check', status: 'queued' };
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: out }) });
	});
}
/** The first call of `name` answers 403 mfa_required, so the step-up dialog is shown; the next ones go on. */
async function needCode(page: Page) {
	await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ contentType: 'application/json', body: '{}' }));
	let n = 0;
	await page.route('**/api/v1/actions/host.updates_check', (r) => (n++ === 0 ? r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify(refusal('mfa_required', 'A fresh code is needed.')) }) : r.fallback()));
}
async function open(page: Page, server: { baseURL: string }, admin: Parameters<typeof signIn>[2], srv: Parameters<typeof signIn>[1]) {
	await signIn(page, srv, admin);
	await page.goto(`${server.baseURL}/settings/updates`);
	return page.locator('#server-updates-title').locator('xpath=ancestor::section');
}
const running = (kind: string, over: Partial<Run> = {}): Run => ({ seq: 4, kind, state: 'running', started_at: AT, interrupted: false, ...over });

test.describe('Server (Linux) updates', () => {
	test('E1: the four states and the last refusal sentence', async ({ page, server, admin }) => {
		const cur = { s: base({ state: 'off' }) as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByTestId('host-off')).toContainText('Turned off on this server');
		await expect(card.getByRole('link', { name: 'How to update the server safely (opens GitHub)' })).toHaveAttribute('href', /safe-server-updates\.md$/);
		await expect(card.getByRole('button', { name: 'Check now' })).toHaveCount(0);
		for (const [state, text] of [['not_set_up', 'Not set up on this server yet'], ['unavailable', 'Not available on this system']] as const) {
			cur.s = base({ state });
			await card.getByRole('button', { name: 'Refresh' }).click();
			await expect(card.getByTestId('host-off')).toContainText(text);
		}
		cur.s = base({ last_refusal: { kind: 'check', reason: 'too_soon', message: 'The lists were refreshed a moment ago. Try again in a few minutes.', at: AT } });
		await card.getByRole('button', { name: 'Refresh' }).click();
		await expect(card.getByTestId('host-pending')).toHaveText('12 updates, 3 security');
		await expect(card.getByTestId('host-refusal')).toContainText('The server refused the last check');
		await expect(card.getByTestId('host-refusal')).toContainText('Try again in a few minutes.');
		await expect(card.getByText('Automatic security updates')).toBeVisible();
		await expectNoAxeViolations(page, 'Settings Updates, server updates on');
	});

	test('E2: Check now asks for a code, shows the live log, stops polling at the end and while the page is hidden', async ({ page, server, admin }) => {
		const cur = { s: base({ checked: false, pending: 0, last_check_at: undefined }) as St, log: { text: '', seq: 4, running: true, cut: false }, calls: {} as Record<string, number> };
		await serve(page, cur);
		await needCode(page);
		const card = await open(page, server, admin, server);
		await card.getByRole('button', { name: 'Check now' }).click();
		await expect(step(page)).toBeVisible();
		await step(page).getByLabel('Code from your authenticator').fill('123456');
		await step(page).getByRole('button', { name: 'Confirm' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Check requested. Waiting for the server to start it.' }).first()).toBeVisible();
		cur.s = base({ run: running('check') });
		cur.log = { text: 'Hit:1 https://archive.ubuntu.com/ubuntu noble InRelease\nReading package lists...', seq: 4, running: true, cut: false };
		const log = card.getByRole('log', { name: 'Update output' });
		await expect(log).toContainText('Reading package lists...', { timeout: 10_000 });
		await expect(log).toHaveAttribute('aria-live', 'off');
		await expect(card.getByRole('button', { name: 'Copy output' })).toBeVisible();
		await expect(card.getByTestId('host-announce')).toHaveText('check running');
		// The run ends: one more look at the log, then no more calls.
		cur.s = base({ run: running('check', { state: 'succeeded', finished_at: AT }) });
		cur.log = { text: 'Reading package lists... Done', seq: 4, running: false, cut: false };
		await expect(card.getByTestId('host-run')).toContainText('Check finished', { timeout: 10_000 });
		await expect(card.getByTestId('host-announce')).toHaveText('check succeeded');
		await page.waitForTimeout(500);
		const after = { ...cur.calls };
		await page.waitForTimeout(5000);
		expect(cur.calls).toEqual(after);
		// A running run, then the page goes to the background: nothing is asked for while it is hidden.
		cur.s = base({ run: running('check', { seq: 5 }) });
		await card.getByRole('button', { name: 'Refresh' }).click();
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

	test('E3: the Install dialog needs the typed name; the Docker line shows only when flagged; a changed list says so and shows the list', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await card.getByRole('button', { name: 'Install updates…' }).click();
		let dlg = page.getByRole('dialog', { name: 'Install 12 updates on vps-1?' });
		await expect(dlg).toBeVisible();
		await expect(dlg).toContainText('Changed configuration files you edited are kept, and nothing is removed.');
		await expect(dlg).toContainText('It can take several minutes.');
		await expect(dlg).not.toContainText('Docker is in this update');
		const go = dlg.getByRole('button', { name: 'Install updates' });
		await expect(go).toHaveAttribute('aria-disabled', 'true');
		await dlg.getByLabel('Type vps-1 to confirm').fill('vps');
		await expect(go).toHaveAttribute('aria-disabled', 'true');
		await dlg.getByLabel('Type vps-1 to confirm').fill('vps-1');
		await expect(go).not.toHaveAttribute('aria-disabled', 'true');
		await expectNoAxeViolations(page, 'Install dialog');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		await expect(card.getByRole('button', { name: 'Install updates…' })).toBeFocused();
		expect(cur.calls['host.updates_upgrade']).toBeUndefined();
		// Docker in the list: the warning is on the card and in the dialog.
		cur.s = base({ docker: true });
		await card.getByRole('button', { name: 'Refresh' }).click();
		await expect(card.getByText('Docker is in this update.')).toBeVisible();
		await card.getByRole('button', { name: 'Install updates…' }).click();
		dlg = page.getByRole('dialog', { name: 'Install 12 updates on vps-1?' });
		await expect(dlg).toContainText('Docker is in this update. Installing it restarts Docker');
		await dlg.getByLabel('Type vps-1 to confirm').fill('vps-1');
		await dlg.getByRole('button', { name: 'Install updates' }).click();
		await expect(card.getByText('Install requested. Waiting for the server to start it.').first()).toBeVisible();
		expect(cur.calls['host.updates_upgrade']).toBe(1);
		// Root found a changed list: said in the fixed words, with the new list open.
		cur.s = base({ run: { seq: 5, kind: 'upgrade', state: 'failed', reason: 'changed', message: 'The list changed. Review the new list below and install again.', started_at: AT, finished_at: AT, interrupted: false } });
		await card.getByRole('button', { name: 'Refresh' }).click();
		await expect(card.getByText('The list changed. Review the new list below and install again.').first()).toBeVisible();
		await expect(card.getByTestId('host-packages')).toContainText('libc6 2.39-0ubuntu8.3 to 2.39-0ubuntu8.4');
	});

	test('E4: Restart shows only when needed; the reconnect screen reloads only after a failed probe and a new boot, and never says done', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByRole('button', { name: 'Restart server…' })).toHaveCount(0);
		cur.s = base({ restart_needed: 'on' });
		await card.getByRole('button', { name: 'Refresh' }).click();
		await card.getByRole('button', { name: 'Restart server…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Restart vps-1?' });
		await expect(dlg).toContainText('Every app stops, usually for a minute or two.');
		await expect(dlg).toContainText('If the server does not come back, use your provider');
		await dlg.getByLabel('Type vps-1 to confirm').fill('vps-1');
		await page.evaluate(() => ((window as unknown as { marker: number }).marker = 1));
		await dlg.getByRole('button', { name: 'Restart server' }).click();
		cur.s = base({ restart_needed: 'on', run: running('reboot', { state: 'rebooting' }) });
		const screen = card.getByTestId('host-reconnect');
		await expect(screen).toContainText('Restarting vps-1. This page reconnects by itself.', { timeout: 10_000 });
		await expect(page.getByText(/\bdone\b/i)).toHaveCount(0);
		// A new boot id alone does not reload: a probe has to fail first.
		// The server goes away (probes fail), then comes back with another boot.
		await page.unroute('**/api/v1/actions/host.*');
		await page.route('**/api/v1/actions/host.*', (r) => r.abort());
		await expect(screen).toContainText('The server is not answering yet.', { timeout: 15_000 });
		await expect(page.getByText(/\bdone\b/i)).toHaveCount(0);
		await page.unroute('**/api/v1/actions/host.*');
		cur.s = base({ boot_id: 'boot-b', uptime_s: 20, run: running('reboot', { state: 'rebooting', interrupted: true }) });
		await serve(page, cur);
		await page.waitForEvent('load', { timeout: 20_000 });
		await expect.poll(() => page.evaluate(() => (window as unknown as { marker?: number }).marker)).toBeUndefined();
		await expect(page.getByRole('heading', { name: 'Server (Linux) updates' })).toBeVisible();
		await expect(page.getByTestId('host-reconnect')).toHaveCount(0);
	});

	test('E5: keyboard only: a dialog traps focus and returns it; the log region and the status are named', async ({ page, server, admin }) => {
		const cur = { s: base({ run: running('upgrade') }) as St, log: { text: 'Unpacking libc6 ...', seq: 4, running: true, cut: false }, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByRole('log', { name: 'Update output' })).toContainText('Unpacking libc6');
		await expect(card.getByTestId('host-announce')).toHaveText('upgrade running');
		await expect(card.getByTestId('host-announce')).toHaveAttribute('role', 'status');
		// Running: the buttons say they cannot be used, they are still reachable.
		await expect(card.getByRole('button', { name: 'Check now' })).toHaveAttribute('aria-disabled', 'true');
		cur.s = base({ restart_needed: 'on' });
		await card.getByRole('button', { name: 'Refresh' }).click();
		const restart = card.getByRole('button', { name: 'Restart server…' });
		await restart.focus();
		await page.keyboard.press('Enter');
		const dlg = page.getByRole('dialog', { name: 'Restart vps-1?' });
		await expect(dlg.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await page.keyboard.press('Tab');
		await expect(dlg.getByRole('button', { name: 'Restart server' })).toBeFocused();
		await page.keyboard.press('Shift+Tab');
		await page.keyboard.press('Shift+Tab');
		expect(await page.evaluate(() => !!document.activeElement?.closest('dialog'))).toBe(true);
		await page.keyboard.press('Escape');
		await expect(dlg).toBeHidden();
		await expect(restart).toBeFocused();
		await expectNoAxeViolations(page, 'Settings Updates, keyboard');
	});

	test('E6: the layout fits the viewport, in every state', async ({ page, server, admin }) => {
		const cur = { s: base({ docker: true, restart_needed: 'on', last_refusal: { kind: 'upgrade', reason: 'busy', message: 'Another job is running. A restart would cut it short.', at: AT }, run: running('upgrade', { state: 'failed', reason: 'apt_failed', message: 'The update failed. See the output of the run.', finished_at: AT }) }) as St,
			log: { text: 'E: Sub-process /usr/bin/dpkg returned an error code (1) '.repeat(8), seq: 4, running: false, cut: true }, calls: {} as Record<string, number> };
		await serve(page, cur);
		const card = await open(page, server, admin, server);
		await expect(card.getByRole('log', { name: 'Update output' })).toBeVisible();
		await noScroll(page);
		await card.getByRole('button', { name: 'Restart server…' }).click();
		await noScroll(page);
		await expectNoAxeViolations(page, 'Settings Updates, a failed run');
	});

	test('E7: the ShieldDock updates row links to Settings > Updates when the panel can install; the packages load when the list is opened', async ({ page, server, admin }) => {
		const cur = { s: base() as St, calls: {} as Record<string, number> };
		await serve(page, cur);
		await mockServices(page, []);
		await mockExposure(page, []);
		const row = (id: string, title: string) => ({ id, state: 'ok', title, detail: 'No pending updates.', source: 'service', docs: `https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md#${id}` });
		await mockAction(page, 'shield.status', { checks: [row('updates', 'System updates'), row('firewall', 'Firewall')], access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts_delivered: true, app_protection: 'not_available', alerts: [] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const upd = page.locator('li[data-shield-check="updates"]');
		await expect(upd.getByRole('link', { name: 'Settings › Updates' })).toHaveAttribute('href', '/settings/updates#server-updates');
		await expect(page.locator('li[data-shield-check="firewall"]').getByRole('link', { name: 'Settings › Updates' })).toHaveCount(0);
		// Off: no link.
		cur.s = base({ state: 'off' });
		await page.reload();
		await expect(page.locator('li[data-shield-check="firewall"]')).toBeVisible();
		await expect(page.locator('li[data-shield-check="updates"]').getByRole('link', { name: 'Settings › Updates' })).toHaveCount(0);
		// The package list is asked for only when it is opened.
		cur.s = base();
		await page.goto(`${server.baseURL}/settings/updates`);
		const card = page.locator('#server-updates-title').locator('xpath=ancestor::section');
		await expect(card.getByTestId('host-pending')).toBeVisible();
		expect(cur.calls['host.updates_packages']).toBeUndefined();
		await card.getByText('Show the 12 packages').click();
		await expect(card.getByTestId('host-packages')).toContainText('libc6 2.39-0ubuntu8.3 to 2.39-0ubuntu8.4');
		await expect(card.getByTestId('host-packages')).toContainText('Security');
		expect(cur.calls['host.updates_packages']).toBe(1);
	});
});
