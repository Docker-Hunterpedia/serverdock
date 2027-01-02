import { expect, homeLoaded, expectNoAxeViolations, signIn, test, target } from './fixtures';
import { attentionKind, mockAction, mockActivity, mockExposure, mockServices } from './seed';

// Host update awareness (plan 0023 D2, D4, D7, D10): the Restart needed row, its guide link, the Overview entry,
// the restart lines of Recent activity and the "Restart check" alert label. Every answer is mocked.
async function expectNoHorizontalScroll(page: import('@playwright/test').Page) {
	expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
}

test.use({ storageState: { cookies: [], origins: [] } });

const DOCS = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md';
const GUIDE_NAME = 'How to update the server safely (opens the website) : Restart needed';
const GUIDE = 'https://serverdock.oday-bakkour.com/docs/guides/safe-server-updates/';
const check = (id: string, state: string, title: string, detail: string, guide = false) => ({ id, state, title, detail, source: 'service', docs: `${DOCS}#${id}`, ...(guide ? { guide: GUIDE } : {}) });
const RESTART = 'Updates were installed that need a restart of the server to finish: linux-image-6.8.0-51-generic, libc6, systemd and 2 more. Restart when it suits you: your apps stop, usually for a minute or two, then Docker and ServerDock start them again and ServerDock checks them.';

const status = (restart: ReturnType<typeof check>, updates = check('updates', 'ok', 'System updates', 'No pending updates.', true)) => ({
	checks: [check('ssh-password', 'ok', 'SSH password sign-in', 'SSH accepts keys only.'), updates, restart, check('open-ports', 'ok', 'Open ports', 'Only the expected ports.'), check('firewall', 'ok', 'Firewall', 'ufw is active.')],
	access: { enabled: false, entries: 0, pending: false, unreadable: false },
	alerts_delivered: true,
	app_protection: 'not_available',
	alerts: []
});

async function setup(page: import('@playwright/test').Page, s: unknown) {
	await mockServices(page, []);
	await mockExposure(page, []);
	await mockAction(page, 'shield.status', s);
}

test.describe('Restart needed', () => {
	test('E1, E3: the row has its word, glyph and detail, a guide link that is told apart, and commands as code', async ({ page, server, admin }) => {
		// Only a row that needs something carries its links: the updates row is a warning here, so it has its guide.
		await setup(page, status(check('restart-needed', 'warning', 'Restart needed', RESTART, true), check('updates', 'warning', 'System updates', '3 updates pending, 1 security update. Automatic security updates are off.', true)));
		await mockAction(page, 'host.updates_status', { state: 'off', hostname: 'vps-1' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const card = page.getByTestId('host-checks');
		await expect(card.locator('li[data-shield-check]')).toHaveCount(5);
		const row = card.locator('li[data-shield-check="restart-needed"]');
		await expect(row).toHaveAttribute('data-state', 'warning');
		await expect(row.locator('.st')).toHaveText('Warning');
		await expectNoHorizontalScroll(page);
		await expect(row).toContainText('linux-image-6.8.0-51-generic, libc6, systemd and 2 more');
		// Server updates are off here: no button, the reason and both commands.
		await expect(row.locator('code')).toHaveText(['sudo serverdock host-updates enable', 'sudo reboot']);
		await expect(row).toContainText('Server updates from the panel are turned off.');
		const guide = row.getByRole('link', { name: GUIDE_NAME, exact: true });
		await expect(guide).toHaveAttribute('href', GUIDE);
		await expect(guide).toHaveAttribute('target', '_blank');
		await expect(guide).toHaveAttribute('rel', 'noopener noreferrer');
		// A row with a guide links to it alone; what each check means is one link under the list.
		await expect(row.getByRole('link')).toHaveCount(1);
		await expect(card.getByRole('link', { name: 'What each check means (opens GitHub)' })).toHaveAttribute('href', `${DOCS}#host-checks`);
		// The System updates row has its own guide link, and its command is code.
		const upd = card.locator('li[data-shield-check="updates"]');
		await expect(upd.getByRole('link', { name: 'How to update the server safely (opens the website) : System updates', exact: true })).toHaveAttribute('href', GUIDE);
		await expect(upd.locator('code')).toHaveText(['sudo serverdock host-updates enable', 'sudo apt upgrade']);
		// The other rows have no guide link.
		await expect(card.locator('li[data-shield-check="firewall"]').getByRole('link', { name: /How to update/ })).toHaveCount(0);
		await expectNoAxeViolations(page, 'ShieldDock, Restart needed warning');
	});

	test('E2: not checked says Unknown, never OK; the summary counts five checks', async ({ page, server, admin }) => {
		await setup(page, status(check('restart-needed', 'unknown', 'Restart needed', 'Not checked on this system: ServerDock runs in a container, so it cannot see the host\'s restart flag.', true)));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const row = page.getByTestId('host-checks').locator('li[data-shield-check="restart-needed"]');
		await expect(row).toHaveAttribute('data-state', 'unknown');
		await expect(row.locator('.st')).toHaveText('Unknown');
		await expect(row).toContainText('Not checked on this system');
		await expect(row).not.toContainText('OK');
		await expectNoAxeViolations(page, 'ShieldDock, Restart needed unknown');
	});

	test('E4: the Overview lists the entry with the package text, its button and the guide, and no Dismiss; it is absent when ok or unknown', async ({ page, server, admin }) => {
		await setup(page, status(check('restart-needed', 'warning', 'Restart needed', RESTART, true)));
		await mockAction(page, 'host.updates_status', { state: 'on', hostname: 'vps-1' });
		await mockActivity(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const entry = attentionKind(page, 'shield');
		await expect(entry).toHaveCount(1);
		await expect(entry).toContainText('Restart needed: Updates were installed that need a restart of the server to finish: linux-image-6.8.0-51-generic, libc6, systemd and 2 more.');
		await expect(entry.locator('.sr').first()).toHaveText('Warning:');
		const shown = await entry.innerText();
		expect(shown).toContain('…'); // the detail is cut
		expect(shown).not.toContain('start them again');
		await expect(entry.getByRole('link', { name: 'Restart server', exact: true })).toHaveAttribute('href', '/servers/local/updates');
		await expect(entry.getByRole('link')).toHaveCount(2);
		await expect(entry.locator('code')).toHaveCount(0);
		const guide = entry.getByRole('link', { name: GUIDE_NAME, exact: true });
		await expect(guide).toHaveAttribute('href', GUIDE);
		await expect(guide).toHaveAttribute('rel', 'noopener noreferrer');
		// No Dismiss: the only button hides it until it changes.
		await expect(entry.getByRole('button')).toHaveAccessibleName(/^Hide until it changes/);
		for (const l of await entry.getByRole('link').all()) expect((await l.boundingBox())!.height).toBeGreaterThanOrEqual(target(page));
		await expectNoHorizontalScroll(page);
		await expectNoAxeViolations(page, 'Overview, Restart needed entry');
		for (const state of ['ok', 'unknown']) {
			await page.unroute('**/api/v1/actions/shield.status');
			await mockAction(page, 'shield.status', status(check('restart-needed', state, 'Restart needed', 'x', true)));
			await page.goto(`${server.baseURL}/`);
			await homeLoaded(page);
			await expect(attentionKind(page, 'shield')).toHaveCount(0);
		}
	});

	test('E5: Recent activity shows the restart lines with their own times', async ({ page, server, admin }) => {
		await setup(page, status(check('restart-needed', 'ok', 'Restart needed', 'No restart is needed.', true)));
		await mockActivity(page, [
			{ kind: 'restart_checked', at: '2026-12-11T10:06:00Z', by: 'serverdock', result: 'failed', count: 2 },
			{ kind: 'docker_restarted', at: '2026-12-11T10:05:00Z', by: 'serverdock' },
			{ kind: 'docker_reconnected', at: '2026-12-11T10:03:00Z', by: 'serverdock' },
			{ kind: 'server_restarted', at: '2026-12-11T10:02:00Z', by: 'serverdock' },
			{ kind: 'restart_checked', at: '2026-12-11T10:01:00Z', by: 'serverdock', result: 'ok' },
			{ kind: 'server_restarted', at: '2026-12-11T10:00:00Z', by: 'serverdock', time_unknown: true },
			{ kind: 'docker_reconnected', at: '2026-12-11T09:58:00Z', by: 'serverdock', time_unknown: true },
			{ kind: 'restart_checked', at: '2026-12-11T09:57:00Z', by: 'serverdock', result: 'failed' },
			{ kind: 'restart_checked', at: '2026-12-11T09:56:00Z', by: 'serverdock', result: 'incomplete' },
			{ kind: 'restart_docker_down', at: '2026-12-11T09:59:00Z', by: 'serverdock', result: 'failed' }
		]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/infrastructure`);
		const act = page.getByTestId('activity-card');
		await expect(act.locator('li')).toHaveCount(10);
		const text = await act.innerText();
		for (const want of [
			'2 services did not come back healthy after the restart',
			'Docker restarted',
			'Docker connection lost and restored (ServerDock could not tell whether Docker restarted)',
			'Server restarted',
			'Every service came back healthy after the restart',
			'restart time not known; this is when ServerDock noticed it',
			'Some services did not come back healthy after the restart',
			'Restart check: result not known',
			'Docker did not answer after the restart, so the services were not checked'
		]) expect(text).toContain(want);
		expect(text).not.toContain('(failed)');
		// time_unknown says its words for a restart only: not for the connection line, and not once for a known time.
		expect(text.split('restart time not known').length - 1).toBe(1);
		await expect(act.locator('time').nth(1)).toHaveText(/10:05 UTC$/);
		await expect(act.locator('time').nth(1)).toHaveAttribute('datetime', '2026-12-11T10:05:00Z');
		await expectNoAxeViolations(page, 'Overview, restart activity');
	});

	test('E7: a guide that is not https gives no link, on ShieldDock or on the Overview', async ({ page, server, admin }) => {
		const bad = { ...check('restart-needed', 'warning', 'Restart needed', RESTART), guide: 'http://example.test/guide' };
		await setup(page, status(bad));
		await mockActivity(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const row = page.getByTestId('host-checks').locator('li[data-shield-check="restart-needed"]');
		await expect(row.locator('.st')).toHaveText('Warning');
		await expect(row.getByRole('link', { name: /How to update/ })).toHaveCount(0);
		await page.goto(`${server.baseURL}/`);
		const entry = attentionKind(page, 'shield');
		await expect(entry).toHaveCount(1);
		await expect(entry.getByRole('link', { name: /How to update/ })).toHaveCount(0);
	});

	test('E6: the alerts list labels host_restart as "Restart check"', async ({ page, server, admin }) => {
		await mockAction(page, 'notify.list', { channels: [] });
		await mockAction(page, 'alerts.recent', {
			alerts: [{ kind: 'host_restart', title: 'Docker restarted: 2 services did not come back', detail: 'Docker restarted at 10:04 UTC.', first_at: '2026-12-11T10:06:00Z', last_at: '2026-12-11T10:06:00Z', count: 1, needs_action: true, handled: false, suppressed: 0 }]
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/notifications`);
		const recent = page.getByTestId('recent-alerts');
		await expect(recent.getByText('Restart check').filter({ visible: true }).first()).toBeVisible();
		await expect(recent.getByText('Docker restarted: 2 services did not come back').filter({ visible: true }).first()).toBeVisible();
	});
});
