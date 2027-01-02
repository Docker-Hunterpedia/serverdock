import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockServiceDetail, mockServices, serviceFixture } from './seed';

// Plan 0052: Stop and Start on a service's page and in the list of services. A test server has no Docker, so the
// service and the two actions are answered here; what they do is tested in Go.
test.use({ storageState: { cookies: [], origins: [] } });

const live = [deployFixture({ number: 1, active: true, was_live: true })];
const domains = [{ name: 'shop.example.com', service: 'shop/api', source: 'automatic', state: 'secure', primary: true }];
const running = serviceFixture({ project: 'shop', name: 'api', domains });
const stopped = serviceFixture({ project: 'shop', name: 'api', domains, state: 'stopped', stop: { at: '2026-11-20T14:02:00.000Z' } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

const sent = (page: Page, name: string) => page.waitForRequest((r) => r.url().endsWith(`/api/v1/actions/${name}`));

test('Stop asks first, says what goes away and who uses it, and claims only that it is queued', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, running, live);
	await mockAction(page, 'projects.links', { links: [{ from: 'worker', to: 'api', names: ['API_URL'] }], unread: [] });
	await mockAction(page, 'services.stop', { service: 'shop/api', job: 7, status: 'queued' });
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('button', { name: 'Stop', exact: true }).click();
	const dlg = page.getByRole('dialog', { name: 'Stop shop/api?' });
	await expect(dlg).toContainText('shop.example.com');
	await expect(dlg).toContainText('These services use it and may fail: worker.');
	await sound(page, 'the question before a Stop');
	const request = sent(page, 'services.stop');
	await dlg.getByRole('button', { name: 'Stop', exact: true }).click();
	expect((await request).postDataJSON()).toEqual({ service: 'shop/api' });
	const said = page.getByRole('status').filter({ hasText: 'Stop queued for shop/api.' });
	await expect(said).toBeVisible();
	// The button that was used may be gone: focus is on what says the outcome.
	await expect(said).toBeFocused();
});

test('A stopped service says so, offers Start, and a redeploy says that it starts it', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, stopped, live);
	await mockAction(page, 'services.start', { service: 'shop/api', job: 8, status: 'queued' });
	await mockAction(page, 'services.runtime', { service: 'shop/api', sampled_at: '2026-11-20T15:00:00Z', containers: [{ name: 'sd-shop-api-d1-a1', role: 'live', state: 'exited', started_at: '2026-11-18T14:02:00Z', restart_count: 0 }] });
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.locator('h1')).toContainText('Stopped');
	// Docker still knows when the stopped container was started: that is no running time.
	await expect(page.getByTestId('card-running')).toContainText('Not running');
	await expect(page.getByTestId('card-running')).not.toContainText('2 days');
	await expect(page.getByTestId('stopped')).toContainText('This service is stopped.');
	await expect(page.getByTestId('stopped').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/stop-and-start\/$/);
	await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Stop', exact: true })).toHaveCount(0);
	await sound(page, 'a stopped service');
	await page.getByRole('button', { name: 'Redeploy', exact: true }).click();
	const dlg = page.getByRole('dialog');
	await expect(dlg).toContainText('It is stopped: this also starts it.');
	await dlg.getByRole('button', { name: 'Cancel' }).click();
	const request = sent(page, 'services.start');
	await page.getByRole('button', { name: 'Start', exact: true }).click();
	expect((await request).postDataJSON()).toEqual({ service: 'shop/api' });
	await expect(page.getByRole('status').filter({ hasText: 'Start queued for shop/api.' })).toBeVisible();
});

test('While a service is stopping, neither Start nor Stop is offered', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'stopping', stop: { at: '2026-11-20T14:02:00.000Z' } }), live);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.getByTestId('stopping')).toBeVisible();
	await expect(page.getByRole('button', { name: 'Start', exact: true })).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Stop', exact: true })).toHaveCount(0);
});

test('A Stop that failed gives the reason and can be retried', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'stop_failed', stop: { at: '2026-11-20T14:02:00.000Z', reason: 'a container could not be stopped' } }), live);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.locator('h1')).toContainText('Failed to stop');
	await expect(page.getByTestId('stopped')).toContainText('a container could not be stopped');
	await expect(page.getByRole('button', { name: 'Retry stop', exact: true })).toBeVisible();
	await sound(page, 'a Stop that failed');
});

test('After a Stop that failed the list does not call the running service stopped', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const last_deploy = deployFixture({ number: 2, status: 'failed', app_safe: 'yes' });
	await mockServices(page, [serviceFixture({ project: 'shop', name: 'api', state: 'stop_failed', stop: { at: '2026-11-20T14:02:00.000Z' }, last_deploy })]);
	await page.goto(server.baseURL);
	await expect(page.locator('main')).toContainText('It was asked to stop and still runs');
	await expect(page.locator('main')).toContainText('Last deploy #2 failed (the previous version kept serving).');
	await expect(page.locator('main')).not.toContainText('still stopped');
});

test('The list of services offers Stop or Start in the menu of a row, by keyboard', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServices(page, [running, serviceFixture({ project: 'shop', name: 'web', state: 'stopped', stop: { at: '2026-11-20T14:02:00.000Z' } })]);
	await page.goto(`${server.baseURL}/services`);
	await expect(page.locator('main')).toContainText('1 stopped');
	const menu = page.getByRole('button', { name: 'Actions for shop/web' });
	await menu.focus();
	await page.keyboard.press('Enter');
	await page.keyboard.press('ArrowDown');
	await expect(page.getByRole('button', { name: 'Start', exact: true })).toBeFocused();
	await expect(page.getByRole('button', { name: 'Stop', exact: true })).toHaveCount(0);
	await sound(page, 'the list with a menu open');
});

test('A Start that failed is said in the badge and the banner, whatever the containers do', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const instances = [{ name: 'web.1', process: 'web', number: 1, state: 'exited' }, { name: 'worker.1', process: 'worker', number: 1, state: 'exited' }];
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'start_failed', instances, stop: { reason: 'it was not healthy within 5 seconds.' } }), live);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.locator('h1')).toContainText('Failed to start');
	await expect(page.getByTestId('start-failed')).toContainText('it was not healthy within 5 seconds. Press Start to try again.');
});

test('A member finds the reason an administrator\u2019s Stop is not theirs to end, by keyboard, at 320 px', async ({ page, server, admin }) => {
	await page.setViewportSize({ width: 320, height: 568 });
	await signIn(page, server, admin);
	await page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['services.list', 'services.get', 'services.start', 'system.info'] } });
	});
	await mockServices(page, [serviceFixture({ project: 'shop', name: 'web', state: 'stopped', stop: { at: '2026-11-20T14:02:00.000Z', by_admin: true } })]);
	await page.goto(`${server.baseURL}/services`);
	const menu = page.getByRole('button', { name: 'Actions for shop/web' });
	await menu.focus();
	await page.keyboard.press('Enter');
	await page.keyboard.press('ArrowDown');
	const start = page.getByRole('button', { name: /^Start/ });
	await expect(start).toBeFocused();
	await expect(start).toHaveAttribute('aria-disabled', 'true');
	await expect(start).toContainText('An administrator stopped this service; ask one to start it.');
	expect(await page.evaluate(() => [...document.querySelectorAll('.pop')].every((p) => p.scrollWidth <= p.clientWidth))).toBe(true);
	await sound(page, 'a refused Start in the menu');
});

test('Leaving the page while the question before a Stop is being read asks nothing later', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, running, live);
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	await page.route('**/api/v1/actions/projects.links', async (route) => {
		await held;
		await route.fulfill({ json: { data: { links: [], unread: [] } } });
	});
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('button', { name: 'Stop', exact: true }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Checking which services use shop/api' })).toBeVisible();
	// Another page of the same service: what asked is still there, so only its own note of leaving holds the question back.
	await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }).click();
	await expect(page).toHaveURL(`${server.baseURL}/services/shop/api/deploys`);
	const answered = page.waitForResponse((r) => r.url().endsWith('/api/v1/actions/projects.links'));
	release();
	await answered;
	// Long enough for a dialog to open, were it going to.
	await page.waitForTimeout(500);
	await expect(page.getByRole('dialog')).toHaveCount(0);
});
