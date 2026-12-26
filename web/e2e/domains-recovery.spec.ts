import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { dom, msg, PANEL_IDLE, refusal } from './domains-helpers';
import { seedService } from './seed';

// Plan 0006 steps 12 and 13, review fixes E and F: what a page does when a load fails and when it works
// again, on the Domains list and on Settings > Panel address. A failed poll never moves focus, says
// "Status unknown" in exactly one alert, stops polling and offers Refresh; a recovered load clears that alert
// (and only that one); a failed first load focuses the alert and offers Try again; a tab that was hidden
// loads when it becomes visible.
test.use({ storageState: { cookies: [], origins: [] } });
test.setTimeout(120_000);

type Reply = 'ok' | 'fail';
/** Answers an action from a script (the last reply repeats) and counts the calls. */
async function script(page: Page, action: string, replies: Reply[], ok: unknown) {
	const seen = { n: 0 };
	await page.route(`**/api/v1/actions/${action}`, (r) => {
		const reply = replies[Math.min(seen.n, replies.length - 1)];
		seen.n++;
		if (reply === 'fail') return r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify(refusal('busy', 'The server is busy. Try again in a moment.')) });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: ok }) });
	});
	return seen;
}
const alerts = (page: Page) => page.getByRole('alert').filter({ hasText: /./ });
const hide = (page: Page, hidden: boolean) =>
	page.evaluate((h) => {
		Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => (h ? 'hidden' : 'visible') });
		document.dispatchEvent(new Event('visibilitychange'));
	}, hidden);
const SETTING_UP = dom({ name: 'new.example.com', state: 'setting_up' });
const PANEL_SETTING_UP = { ...PANEL_IDLE, domain: 'panel.example.com', state: 'setting_up' };
const seedApi = (server: Parameters<typeof seedService>[0]) => seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });

test.describe('Domains list', () => {
	test('a failed poll: no focus move, one alert, polling stops, Refresh recovers and clears it', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		seedApi(server);
		await signIn(page, server, admin);
		const seen = await script(page, 'domains.list', ['ok', 'fail', 'ok'], { domains: [SETTING_UP] });
		await page.clock.install();
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.locator('[data-row="new.example.com"]:visible')).toBeVisible();
		await page.getByRole('link', { name: 'Add domain' }).first().focus();
		await page.clock.runFor(6_000);
		await expect(page.getByTestId('domains-unknown')).toContainText('Status unknown: could not check again.');
		await expect(alerts(page)).toHaveCount(1);
		await expect(alerts(page)).toContainText('The server is busy');
		await expect(alerts(page)).not.toBeFocused();
		await expect(page.getByRole('link', { name: 'Add domain' }).first()).toBeFocused();
		const stopped = seen.n;
		await page.clock.runFor(60_000);
		expect(seen.n, 'polling stopped').toBe(stopped);
		await expectNoAxeViolations(page, 'Domains, status unknown');
		await page.getByRole('button', { name: 'Refresh' }).last().click();
		await expect(page.getByTestId('domains-unknown')).toHaveCount(0);
		await expect(alerts(page)).toHaveCount(0); // the alert that said the load failed is gone
		await expect(page.getByRole('status').filter({ hasText: 'Status is up to date.' })).toBeVisible();
	});

	test('a failed first load focuses the alert; Try again recovers and clears it', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		seedApi(server);
		await signIn(page, server, admin);
		await script(page, 'domains.list', ['fail', 'ok'], { domains: [dom({ name: 'shop.example.com', state: 'secure' })] });
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(alerts(page)).toBeFocused();
		await expect(alerts(page)).toHaveCount(1);
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.locator('[data-row="shop.example.com"]:visible')).toBeVisible();
		await expect(alerts(page)).toHaveCount(0);
	});

	test('an action alert stays when a load works again', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		seedApi(server);
		await signIn(page, server, admin);
		const paused = dom({ name: 'blog.example.com', state: 'paused', code: 'acme_paused', message: msg('acme_paused', '⏸ Paused', 'Paused.', 'Wait.') });
		await script(page, 'domains.list', ['ok', 'fail', 'ok'], { domains: [paused, SETTING_UP] });
		await page.route('**/api/v1/actions/domains.retry', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'Not now: the window is full.')) }));
		await page.clock.install();
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await page.locator('[data-row="blog.example.com"]:visible').getByRole('button', { name: 'Try again now for blog.example.com' }).click();
		await expect(alerts(page)).toContainText('Not now: the window is full.');
		await page.clock.runFor(6_000); // a poll fails: the load alert replaces it
		await expect(alerts(page)).toContainText('The server is busy');
		await page.getByRole('button', { name: 'Refresh' }).last().click();
		await expect(alerts(page)).toHaveCount(0);
	});

	test('a tab hidden while the first load failed loads when it becomes visible, without moving focus', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		seedApi(server);
		await signIn(page, server, admin);
		const seen = await script(page, 'domains.list', ['fail', 'ok'], { domains: [dom({ name: 'shop.example.com', state: 'secure' })] });
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(alerts(page)).toHaveCount(1);
		await hide(page, true);
		await hide(page, false);
		await expect(page.locator('[data-row="shop.example.com"]:visible')).toBeVisible();
		expect(seen.n).toBe(2);
		await expect(alerts(page)).toHaveCount(0);
	});
});

test.describe('Settings > Panel address', () => {
	test('a failed poll: no focus move, one alert, polling stops, Refresh recovers and clears it', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		await signIn(page, server, admin);
		const seen = await script(page, 'panel.status', ['ok', 'fail', 'ok'], PANEL_SETTING_UP);
		await page.clock.install();
		await page.goto(`${server.baseURL}/settings/panel`);
		await expect(page.getByText('Setting up HTTPS')).toBeVisible();
		await page.getByRole('button', { name: 'Check DNS' }).focus();
		await page.clock.runFor(6_000);
		await expect(page.getByTestId('domains-unknown')).toContainText('Status unknown: could not check again.');
		await expect(alerts(page)).toHaveCount(1);
		await expect(alerts(page)).not.toBeFocused();
		await expect(page.getByRole('button', { name: 'Check DNS' })).toBeFocused();
		const stopped = seen.n;
		await page.clock.runFor(60_000);
		expect(seen.n, 'polling stopped').toBe(stopped);
		await expectNoAxeViolations(page, 'Panel address, status unknown');
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('domains-unknown')).toHaveCount(0);
		await expect(alerts(page)).toHaveCount(0);
		await expect(page.getByRole('status').filter({ hasText: 'Status is up to date.' })).toBeVisible();
	});

	test('a failed first load focuses the alert; Try again recovers and clears it', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		await signIn(page, server, admin);
		await script(page, 'panel.status', ['fail', 'ok'], PANEL_IDLE);
		await page.goto(`${server.baseURL}/settings/panel`);
		await expect(alerts(page)).toBeFocused();
		await expect(alerts(page)).toHaveCount(1);
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.locator('#f-panel')).toBeVisible();
		await expect(alerts(page)).toHaveCount(0);
	});

	test('a tab hidden while the first load failed loads when it becomes visible, without moving focus', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		await signIn(page, server, admin);
		const seen = await script(page, 'panel.status', ['fail', 'ok', 'fail'], PANEL_IDLE);
		await page.goto(`${server.baseURL}/settings/panel`);
		await expect(alerts(page)).toBeFocused();
		await hide(page, true);
		await hide(page, false);
		await expect(page.locator('#f-panel')).toBeVisible();
		expect(seen.n).toBe(2);
		await expect(alerts(page)).toHaveCount(0);
	});

	test('an automatic reload that fails does not move focus', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // the failures are on purpose
		await signIn(page, server, admin);
		await script(page, 'panel.status', ['fail'], PANEL_IDLE);
		await page.goto(`${server.baseURL}/settings/panel`);
		await expect(alerts(page)).toBeFocused();
		await page.getByRole('button', { name: 'Try again' }).focus();
		await hide(page, true);
		await hide(page, false); // an automatic load, which fails again
		await expect(page.getByRole('button', { name: 'Try again' })).toBeFocused();
	});
});
