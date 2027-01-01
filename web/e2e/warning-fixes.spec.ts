import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test, target } from './fixtures';
import { attentionKind, mockAction, mockActivity, mockChecks, mockExposure, mockServices } from './seed';

// A server warning leads to the button that fixes it: Install updates and Restart server when server updates from the
// panel can be used, the command and the reason when they cannot, and Clean up for low disk space. Every answer is mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const DOCS = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md';
const GUIDE = 'https://serverdock.oday-bakkour.com/docs/guides/safe-server-updates/';
const check = (id: string, title: string, detail: string) => ({ id, state: 'warning', title, detail, source: 'service', docs: `${DOCS}#${id}`, guide: GUIDE });
const opened = (key: string) => ({ source: 'host_check', key, title: 'x', opened_at: '2026-12-11T10:00:00Z', needs_action: true, handled: false });
const SHIELD = {
	checks: [
		check('updates', 'System updates', '3 updates pending, 1 security update. Automatic security updates are off.'),
		check('restart-needed', 'Restart needed', 'Updates were installed that need a restart of the server to finish: libc6.')
	],
	access: { enabled: false, entries: 0, pending: false, unreadable: false },
	alerts_delivered: true,
	app_protection: 'not_available',
	alerts: [opened('updates'), opened('restart-needed')]
};
const HREF = '/servers/local/updates';

const UNREAD = 'Could not read whether the panel can do this.';
const OFF = 'Server updates from the panel are turned off. Turn them on with sudo serverdock host-updates enable';
const UNAVAILABLE = 'Not available on this system (it needs Debian or Ubuntu, installed with sudo).';
const NOT_SET_UP = 'Not set up on this server yet. Run sudo serverdock upgrade on the server.';
/** Each state of host.updates_status without buttons: the exact words for updates and for restart. */
const CASES: [string, Record<string, unknown> | undefined, string, string][] = [
	['off', { state: 'off', hostname: 'vps-1' }, `${OFF}, or update from the server with sudo apt upgrade.`, `${OFF}, or restart from the server with sudo reboot.`],
	['not set up', { state: 'not_set_up', hostname: 'vps-1' }, NOT_SET_UP, NOT_SET_UP],
	['unavailable', { state: 'unavailable', hostname: 'vps-1' }, `${UNAVAILABLE} Update from the server with sudo apt upgrade.`, `${UNAVAILABLE} Restart from the server with sudo reboot.`],
	['unread', undefined, `${UNREAD} Update from the server with sudo apt upgrade.`, `${UNREAD} Restart from the server with sudo reboot.`],
	['no server name', { state: 'on', hostname: '' }, 'The server name is unknown, so the panel cannot confirm it. Update from the server with sudo apt upgrade.', 'The server name is unknown, so the panel cannot confirm it. Restart from the server with sudo reboot.']
];

async function setup(page: Page, host: Record<string, unknown> | undefined) {
	await mockServices(page, []);
	await mockExposure(page, []);
	await mockActivity(page, []);
	await mockAction(page, 'shield.status', SHIELD);
	if (host) await mockAction(page, 'host.updates_status', host);
	else await page.route('**/api/v1/actions/host.updates_status', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'down' } }) }));
}
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const row = (page: Page, id: string) => page.locator(`li[data-shield-check="${id}"]`);
const entry = (page: Page, title: string) => attentionKind(page, 'shield').filter({ hasText: `${title}:` });

test.describe('Warnings lead to their fix', () => {
	test('updates on: a button on ShieldDock and on Projects, no command, and it lands on the updates', async ({ page, server, admin }) => {
		await setup(page, { state: 'on', hostname: 'vps-1', checked: false, pending: 0, security: 0, restart_needed: 'on', automatic: 'off' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		for (const [id, name] of [['updates', 'Install updates'], ['restart-needed', 'Restart server']]) {
			await expect(row(page, id).getByRole('link', { name, exact: true })).toHaveAttribute('href', HREF);
			await expect(row(page, id).locator('code')).toHaveCount(0);
			await expect(row(page, id).getByTestId('fix-note')).toHaveCount(0);
			await expect(row(page, id).getByRole('link', { name: /How to update/ })).toHaveCount(1);
		}
		await noScroll(page);
		await expectNoAxeViolations(page, 'ShieldDock, updates on');

		await page.goto(`${server.baseURL}/`);
		// The alerts of the two listed checks are not said a second time.
		await expect(attentionKind(page, 'shield')).toHaveCount(2);
		for (const [title, name] of [['System updates', 'Install updates'], ['Restart needed', 'Restart server']]) {
			const e = entry(page, title);
			await expect(e.getByRole('link', { name, exact: true })).toHaveAttribute('href', HREF);
			await expect(e.locator('code')).toHaveCount(0);
			await expect(e.getByRole('link', { name: `How to update the server safely (opens the website) : ${title}`, exact: true })).toHaveAttribute('href', GUIDE);
			for (const l of await e.getByRole('link').all()) expect((await l.boundingBox())!.height).toBeGreaterThanOrEqual(target(page));
		}
		await noScroll(page);
		await expectNoAxeViolations(page, 'Projects, updates on');

		await entry(page, 'Restart needed').getByRole('link', { name: 'Restart server', exact: true }).click();
		await expect(page).toHaveURL(`${server.baseURL}${HREF}`);
		await expect(page.getByRole('heading', { level: 1, name: /This server/ })).toBeFocused();
		await expect(page.getByRole('heading', { name: 'Waiting updates' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Restart server' })).toBeVisible();
	});

	for (const [name, host, updates, restart] of CASES) {
		test(`updates ${name}: no button, the reason and the command`, async ({ page, server, admin, allow5xx }) => {
			if (!host) allow5xx(); // the state cannot be read: the 503 is the case under test
			await setup(page, host);
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}/shield`);
			await expect(row(page, 'updates').getByTestId('fix-note')).toHaveText(updates);
			await expect(row(page, 'restart-needed').getByTestId('fix-note')).toHaveText(restart);
			await expect(page.getByRole('link', { name: /^(Install updates|Restart server)$/ })).toHaveCount(0);
			await noScroll(page);
			await expectNoAxeViolations(page, `ShieldDock, updates ${name}`);

			await page.goto(`${server.baseURL}/`);
			await expect(entry(page, 'System updates').getByTestId('fix-note')).toHaveText(updates);
			await expect(entry(page, 'Restart needed').getByTestId('fix-note')).toHaveText(restart);
			await expect(page.getByRole('link', { name: /^(Install updates|Restart server)$/ })).toHaveCount(0);
			await noScroll(page);
			await expectNoAxeViolations(page, `Projects, updates ${name}`);
		});
	}

	test('nothing to fix: the state of server updates is not asked for', async ({ page, server, admin }) => {
		await setup(page, { state: 'on', hostname: 'vps-1' });
		await mockAction(page, 'shield.status', { ...SHIELD, checks: [], alerts: [] });
		let asked = 0;
		page.on('request', (r) => r.url().endsWith('/actions/host.updates_status') && asked++);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByRole('button', { name: 'Refresh', exact: true })).not.toHaveAttribute('aria-disabled', 'true');
		await expect(page.getByTestId('needs-attention').locator('li[data-kind="shield"]')).toHaveCount(0);
		expect(asked).toBe(0);
	});

	test('low disk space: Clean up on both pages, no command, and it lands on the servers disk page', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the page it lands on asks Docker, which this server does not have
		await setup(page, undefined);
		await mockAction(page, 'shield.status', { ...SHIELD, checks: [], alerts: [] });
		await mockChecks(page, 'disk_warning');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const own = page.locator('li[data-check="disk-data"]');
		await expect(own.getByRole('link', { name: 'Clean up disk space', exact: true })).toHaveAttribute('href', '/servers/local/disk');
		await expect(own).not.toContainText('docker image prune');
		await noScroll(page);
		await expectNoAxeViolations(page, 'ShieldDock, low disk');

		await page.goto(`${server.baseURL}/`);
		const e = attentionKind(page, 'check');
		const link = e.getByRole('link', { name: 'Clean up disk space', exact: true });
		await expect(e.getByRole('link')).toHaveCount(1);
		expect((await link.boundingBox())!.height).toBeGreaterThanOrEqual(target(page));
		await expect(e).not.toContainText('docker image prune');
		await link.click();
		await expect(page).toHaveURL(`${server.baseURL}/servers/local/disk`);
		await expect(page.getByRole('heading', { level: 1, name: /This server/ })).toBeFocused();
		await expect(page.getByRole('heading', { name: 'Free space', exact: true })).toBeVisible();
	});
});
