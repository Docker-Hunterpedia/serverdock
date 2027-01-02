import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test, narrow } from './fixtures';
import { mockAction, serviceFixture } from './seed';

// Plan 0051: the project page. What the services are is answered here; the server under it has none.
test.use({ storageState: { cookies: [], origins: [] } });

const svc = (name: string, over: Record<string, unknown> = {}) => serviceFixture({ project: 'shop', name, ...over });
const THREE = [svc('api', { domains: [{ name: 'shop.example.com', unicode: 'shop.example.com', primary: true }] }), svc('db', { database: true, image_ref: 'postgres:18' }), svc('worker', { state: 'exited' })];

type Sent = { name: string; body: Record<string, unknown> }[];
async function fake(page: Page, services = THREE, links = [{ from: 'api', to: 'db', names: ['DATABASE_URL'] }]): Promise<Sent> {
	const sent: Sent = [];
	await mockAction(page, 'services.list', { services });
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop', created_at: '2026-01-01T00:00:00Z', services: services.length, environment: 'production' }] });
	await page.route('**/api/v1/actions/projects.links', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { project: 'shop', links, unread: [], positions: [] } }) }));
	await page.route(/\/api\/v1\/actions\/(projects\.layout_set|services\.restart)$/, (r) => {
		sent.push({ name: new URL(r.request().url()).pathname.split('/').pop()!, body: r.request().postDataJSON() });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { project: 'shop', saved: 1, status: 'queued' } }) });
	});
	return sent;
}
const card = (page: Page, name: string) => page.locator(`[data-testid="project-map"] li[data-service="${name}"]`);
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('The page of a project', () => {
	test('canvas: cards, what uses what, keys move a card and the place is saved', async ({ page, server, admin }) => {
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop`);
		const api = card(page, 'api').getByRole('link', { name: 'api', exact: true });
		await expect(api).toHaveAccessibleDescription('Uses db');
		await expect(card(page, 'api')).toContainText(/as of \d\d:\d\d UTC/);
		await api.focus();
		await page.keyboard.press('ArrowRight');
		await page.keyboard.press('ArrowDown');
		await expect.poll(() => sent.filter((s) => s.name === 'projects.layout_set').length).toBe(1);
		expect(sent[0].body).toMatchObject({ project: 'shop', positions: [{ service: 'api' }] });
		await noScroll(page);
		await expectNoAxeViolations(page, 'the canvas');
	});

	test('canvas: the menu by keys and by button, Move saves, Restart asks first, focus comes back', async ({ page, server, admin }) => {
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop`);
		const api = card(page, 'api').getByRole('link', { name: 'api', exact: true });
		await api.focus();
		await page.keyboard.press('Shift+F10');
		const menu = page.getByRole('menu', { name: 'Actions for api' });
		await expect(menu.getByRole('menuitem', { name: 'Deploy' })).toBeFocused();
		await expectNoAxeViolations(page, 'the menu of a service');
		await menu.getByRole('menuitem', { name: 'Move left' }).click();
		await expect.poll(() => sent.map((s) => s.name)).toContain('projects.layout_set');
		await expect(api).toBeFocused();

		const dots = card(page, 'api').getByRole('button', { name: 'Actions for api' });
		await dots.focus();
		await page.keyboard.press('Enter');
		await menu.getByRole('menuitem', { name: 'Restart' }).click();
		const dlg = page.getByRole('dialog', { name: 'Restart shop/api?' });
		await expect(dlg).toBeVisible();
		expect(sent.filter((s) => s.name === 'services.restart')).toEqual([]);
		await dlg.getByRole('button', { name: 'Restart now' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Restart queued.' })).toBeVisible();
		await dots.focus();
		await page.keyboard.press('Enter');
		await page.keyboard.press('Escape');
		await expect(dots).toBeFocused();
	});

	test('a preview: the address on its cards opens it in a new tab, on the canvas and in the grid', async ({ page, server, admin }) => {
		const domains = [{ name: 'pr-7-web-shop.preview.example.com', unicode: 'pr-7-web-shop.preview.example.com', primary: true }];
		await fake(page, [svc('web', { project: 'shop-pr-7', domains })], []);
		const ref = (environment: string) => mockAction(page, 'projects.list', { projects: [{ name: 'shop-pr-7', created_at: '2026-01-01T00:00:00Z', services: 1, environment, environment_of: 'shop' }] });
		await ref('pr-7');
		await page.context().route('https://*.preview.example.com/**', (route) => route.fulfill({ contentType: 'text/html', body: '<title>The preview</title>' }));
		await signIn(page, server, admin);
		for (const view of ['', '/grid']) {
			await page.goto(`${server.baseURL}/projects/shop-pr-7${view}`);
			const link = page.getByRole('main').getByRole('link', { name: `${domains[0].name} (opens the preview in a new tab)` });
			await expect(link).toHaveAttribute('href', `https://${domains[0].name}`);
			await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
			const opened = page.context().waitForEvent('page');
			await link.click();
			await expect(await opened).toHaveURL(`https://${domains[0].name}/`);
			await (await opened).close();
			await expect(page).toHaveURL(new RegExp(`/projects/shop-pr-7${view}$`));
			await noScroll(page);
			await expectNoAxeViolations(page, `the cards of a preview${view}`);
		}
		// Another environment's card stays as it is: the address is a part of the card.
		await ref('staging');
		await page.goto(`${server.baseURL}/projects/shop-pr-7/grid`);
		await expect(page.getByText(domains[0].name)).toBeVisible();
		await expect(page.getByRole('link', { name: domains[0].name })).toHaveCount(0);
	});

	test('canvas: a card stops a running service after its question, and starts a stopped one', async ({ page, server, admin }) => {
		await fake(page, [svc('api', { active_deploy: 1 }), svc('worker', { active_deploy: 1, state: 'stopped', stop: { at: '2026-12-01T00:00:00Z' } })], []);
		const sent: string[] = [];
		await page.route(/\/api\/v1\/actions\/services\.(stop|start)$/, (r) => {
			sent.push(`${new URL(r.request().url()).pathname.split('/').pop()} ${r.request().postDataJSON().service}`);
			return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { status: 'queued' } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop`);
		const menu = (name: string) => page.getByRole('menu', { name: `Actions for ${name}` });
		await card(page, 'api').getByRole('button', { name: 'Actions for api' }).click();
		await expect(menu('api').getByRole('menuitem', { name: 'Start', exact: true })).toHaveCount(0);
		await menu('api').getByRole('menuitem', { name: 'Stop', exact: true }).click();
		const dlg = page.getByRole('dialog', { name: 'Stop shop/api?' });
		await expect(dlg).toBeVisible();
		expect(sent).toEqual([]);
		await dlg.getByRole('button', { name: 'Stop', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Stop queued for shop/api.' })).toBeVisible();

		// By key: on a small phone the message above makes the board lower, so this card lies under the zoom buttons until the board is moved.
		await card(page, 'worker').getByRole('button', { name: 'Actions for worker' }).press('Enter');
		await expect(menu('worker').getByRole('menuitem', { name: 'Restart' })).toHaveCount(0);
		await menu('worker').getByRole('menuitem', { name: 'Start', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Start queued for shop/worker.' })).toBeVisible();
		expect(sent).toEqual(['services.stop shop/api', 'services.start shop/worker']);
	});

	test('canvas: a drag moves a card and does not open it', async ({ page, server, admin, isMobile }) => {
		test.skip(isMobile, 'a mouse drag');
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop`);
		await card(page, 'db').scrollIntoViewIfNeeded(); // the raw mouse below does not scroll
		const box = (await card(page, 'db').boundingBox())!;
		await page.mouse.move(box.x + 40, box.y + 20);
		await page.mouse.down();
		await page.mouse.move(box.x - 60, box.y + 120, { steps: 5 });
		await page.mouse.up();
		await expect.poll(() => sent.length).toBe(1);
		await expect(page).toHaveURL(/\/projects\/shop$/);
		expect((await card(page, 'db').boundingBox())!.y).toBeGreaterThan(box.y);
	});

	test('tabs: grid searches and sorts, the old previews address leads to the tab', async ({ page, server, admin }) => {
		await fake(page);
		await mockAction(page, 'previews.list', { previews: [] });
		await mockAction(page, 'previews.settings_get', { configured: false, enabled: false });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop`);
		const tabs = page.getByRole('navigation', { name: 'Project pages' });
		await tabs.getByRole('link', { name: 'Grid' }).focus();
		await page.keyboard.press('Enter');
		await expect(page).toHaveURL(/\/projects\/shop\/grid$/);
		await expect(tabs.locator('[aria-current="page"]')).toHaveText('Grid');
		const grid = page.getByTestId('project-grid');
		await expect(grid.getByRole('listitem')).toHaveCount(3);
		if (narrow(page)) await page.getByRole('button', { name: /^Filters/ }).click();
		await page.getByRole('combobox', { name: 'Type' }).selectOption('data');
		await expect(grid.getByRole('listitem')).toHaveCount(1);
		await page.getByRole('searchbox', { name: 'Search services' }).fill('nothing');
		await page.getByRole('button', { name: 'Clear the filters' }).click();
		await expect(grid.getByRole('listitem')).toHaveCount(3);
		await grid.locator('li[data-service="db"]').click({ button: 'right' });
		await expect(page.getByRole('menu', { name: 'Actions for db' })).toBeVisible();
		await page.keyboard.press('Escape');
		await noScroll(page);
		await expectNoAxeViolations(page, 'the grid');

		await page.goto(`${server.baseURL}/services/previews?project=shop`);
		await expect(page).toHaveURL(/\/projects\/shop\/previews$/);
		await expect(page.getByRole('heading', { name: 'Previews', level: 2 }).first()).toBeVisible();
		await noScroll(page);
	});

	test('200 cards are all there', async ({ page, server, admin }) => {
		const many = Array.from({ length: 200 }, (_, i) => svc(`s${i}`));
		await fake(page, many, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop`);
		await expect(page.locator('[data-testid="project-map"] li[data-service]')).toHaveCount(200);
		await noScroll(page);
	});
});
