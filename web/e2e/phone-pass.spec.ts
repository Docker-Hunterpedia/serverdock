import { expect, expectNoAxeViolations, signIn, test, target } from './fixtures';
import { seedService } from './seed';

// Plan 0016 step 12: the phone pass. The top bar names a service page, the page keeps its one h1, no shell route
// scrolls sideways at 320 px, and the stacked actions are full width and 44 px high.
test.use({ storageState: { cookies: [], origins: [] } });

const ROUTES = [
	'/',
	'/services',
	'/services/new',
	'/services/shop/api',
	'/services/shop/api/environment',
	'/services/shop/api/domains',
	'/services/shop/api/domains/new',
	'/services/shop/api/settings',
	'/services/shop/api/deploys/1',
	'/settings/security',
	'/settings/registries',
	'/settings/https',
	'/settings/panel'
];

test('no shell route scrolls sideways at 320 px', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await page.setViewportSize({ width: 320, height: 568 });
	await signIn(page, server, admin);
	for (const route of ROUTES) {
		await page.goto(`${server.baseURL}${route}`);
		await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
		await page.waitForTimeout(300);
		const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
		expect(wide, `${route} scrolls sideways by ${wide}px`).toBeLessThanOrEqual(0);
	}
});

test('on a phone the top bar names the service and its state, and the page keeps one h1', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await page.setViewportSize({ width: 390, height: 844 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const bar = page.getByRole('banner');
	await expect(bar.locator('p.bar-title')).toHaveText('shop/api');
	await expect(bar.getByRole('heading')).toHaveCount(0);
	await expect(bar.getByRole('button', { name: 'Menu', exact: true })).toBeVisible();
	await expect(page.getByRole('main').getByRole('heading', { level: 1 })).toHaveCount(1);
	await expectNoAxeViolations(page, 'phone top bar on a service page');
	// off a service page the bar goes back to the product name
	await page.goto(`${server.baseURL}/services`);
	await expect(bar.locator('p.bar-title')).toHaveCount(0);
	await expect(bar).toContainText('ServerDock');
});

test('the deploy page actions stack on a phone: full width, 44 px high', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await page.setViewportSize({ width: 390, height: 844 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/deploys/1`);
	const redeploy = page.getByTestId('redeploy');
	await expect(redeploy).toBeVisible();
	const box = await redeploy.boundingBox();
	const main = await page.getByRole('main').boundingBox();
	expect(box!.height).toBeGreaterThanOrEqual(target(page));
	expect(box!.width).toBeGreaterThan(main!.width - 48);
});

test('Settings at 390 px: the Back link and every sub-page link are 44 px high, and a card opens its section', async ({ page, server, admin }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/security`);
	await expect(page.getByRole('link', { name: 'Back to Settings' })).toBeVisible();
	const subs = page.getByRole('navigation', { name: 'Security pages' });
	await expect(subs.getByRole('link', { name: /Overview/ })).toHaveAttribute('aria-current', 'page');
	for (const link of [page.getByRole('link', { name: 'Back to Settings' }), ...(await subs.getByRole('link').all())]) {
		const box = await link.boundingBox();
		expect(box!.height, await link.innerText()).toBeGreaterThanOrEqual(target(page));
	}
	await page.getByRole('link', { name: 'Back to Settings' }).click();
	await expect(page).toHaveURL(/\/settings$/);
	for (const card of await page.locator('a.scard').all()) expect((await card.boundingBox())!.height).toBeGreaterThanOrEqual(target(page));
	await page.getByRole('link', { name: /^Registries/ }).first().click();
	await expect(page.getByRole('heading', { level: 1, name: 'Registries' })).toBeVisible();
	await expectNoAxeViolations(page, 'Settings on a phone');
});
