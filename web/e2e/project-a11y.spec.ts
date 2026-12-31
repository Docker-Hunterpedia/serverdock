import type { Page } from '@playwright/test';
import { expect, signIn, test } from './fixtures';
import { mockAction, serviceFixture } from './seed';

// The accessibility review of plan 0051: each test fails without the change it names.
test.use({ storageState: { cookies: [], origins: [] } });

const svc = (name: string, over: Record<string, unknown> = {}) => serviceFixture({ project: 'shop', name, active_deploy: 1, ...over });
const json = (data: unknown) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });

async function fake(page: Page, list: () => object[] = () => [svc('api'), svc('db', { database: true, image_ref: 'postgres:17' })], positions: object[] = []) {
	await page.route('**/api/v1/actions/services.list', (r) => r.fulfill(json({ services: list() })));
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop', created_at: '2026-01-01T00:00:00Z', services: 2, environment: 'production' }] });
	await page.route('**/api/v1/actions/projects.links', (r) => r.fulfill(json({ project: 'shop', links: [], unread: [], positions })));
	await page.route('**/api/v1/actions/projects.layout_set', (r) => r.fulfill(json({ project: 'shop', saved: 1 })));
}
const card = (page: Page, name: string) => page.locator(`#main li[data-service="${name}"]`);
const create = async (page: Page, entry: string) => {
	await page.getByRole('button', { name: 'Create', exact: true }).first().click();
	await page.getByRole('button', { name: entry }).click();
};

test('1: Back closes a dialog and the page stays; a link away asks first', async ({ page, server, admin }) => {
	await fake(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/grid`);
	await page.getByRole('navigation', { name: 'Project pages' }).getByRole('link', { name: 'Canvas' }).click();
	await create(page, 'Application');
	const d = page.getByRole('dialog', { name: 'New application' });
	const ask = page.getByRole('dialog', { name: 'Close and lose what you typed?' });
	await d.getByLabel('Name', { exact: true }).fill('web');
	await d.getByRole('link', { name: 'Open full page' }).click();
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(d.getByLabel('Name', { exact: true })).toHaveValue('web');
	await page.goBack();
	await ask.getByRole('button', { name: 'Close', exact: true }).click();
	await expect(d).toBeHidden();
	await expect(page).toHaveURL(/\/projects\/shop$/);
	// Choosing a kind is not typing: nothing to lose.
	await create(page, 'Application');
	await d.getByLabel('Git repository').check();
	await d.getByRole('button', { name: 'Close', exact: true }).click();
	await expect(d).toBeHidden();
});

test('2: what is created in a dialog is shown on the page, with focus', async ({ page, server, admin }) => {
	let made = false;
	await fake(page, () => [svc('api'), ...(made ? [svc('pg', { database: true, image_ref: 'postgres:18' })] : [])]);
	await mockAction(page, 'databases.list', { databases: [] });
	await page.route('**/api/v1/actions/databases.create', (r) => {
		made = true;
		return r.fulfill(json({ database: { service: 'shop/pg' }, warnings: [] }));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await create(page, 'Database');
	const d = page.getByRole('dialog', { name: 'New database' });
	await d.getByLabel('Name', { exact: true }).fill('pg');
	await d.getByRole('button', { name: /^Create/ }).click();
	await expect(d).toBeHidden();
	await expect(page).toHaveURL(/\/projects\/shop$/);
	await expect(card(page, 'pg').getByRole('link', { name: 'pg' })).toBeFocused();
	await expect(page.getByRole('status').filter({ hasText: 'pg created.' })).toBeVisible();
});

test('3: a refused variable or code is said, and the field has focus', async ({ page, server, admin }) => {
	await fake(page);
	await mockAction(page, 'projects.variables', { project: 'shop', stale: [], scopes: [{ scope: 'project', version: 1, variables: [{ name: 'TOKEN', used_by: [] }] }, { scope: 'environment', version: 0, variables: [] }] });
	await page.route(/projects\.variables_(set|reveal)$/, (r) => r.fulfill({ status: 409, contentType: 'application/json', body: '{"error":{"code":"conflict","message":"the server said no"}}' }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/variables`);
	await expect(page.getByText('All services run with the current values.')).toBeVisible();
	await page.getByRole('button', { name: 'Reveal values of project variables' }).click();
	const code = page.getByRole('dialog', { name: 'Show the values?' });
	await code.getByLabel('6-digit code').fill('123456');
	await code.getByRole('button', { name: 'Show values' }).click();
	await expect(code).toContainText('the server said no');
	await expect(code.getByLabel('6-digit code')).toBeFocused();
	await code.getByRole('button', { name: 'Cancel' }).click();

	await page.getByRole('button', { name: 'Add variable' }).click();
	const add = page.getByRole('dialog', { name: 'Add variable' });
	await add.getByLabel('Name').fill('1bad');
	await add.getByRole('button', { name: 'Save variable' }).click();
	await expect(add.getByLabel('Name')).toBeFocused();
	await add.getByLabel('Name').fill('GOOD');
	await add.getByLabel('Value').fill('a long value');
	await add.getByRole('button', { name: 'Save variable' }).click();
	await expect(add.getByRole('alert').filter({ hasText: 'the server said no' })).toBeVisible();
	await expect(add.getByLabel('Name')).not.toHaveAttribute('aria-invalid', 'true');
});

test('4: how a restart ended is said', async ({ page, server, admin }) => {
	let reads = 0;
	await fake(page, () => [svc('api', { state: ++reads > 1 ? 'running' : 'restarting' })]);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await expect(page.getByRole('status').filter({ hasText: 'api: running.' })).toBeVisible({ timeout: 10_000 });
});

test('5: Tab goes across the canvas by place, not in list order', async ({ page, server, admin }) => {
	await fake(page, undefined, [{ service: 'api', x: 600, y: 0 }, { service: 'db', x: 0, y: 0 }]);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await expect(page.locator('[data-testid="project-map"] li')).toHaveCount(2);
	await expect.poll(() => page.locator('[data-testid="project-map"] li').evaluateAll((els) => els.map((e) => (e as HTMLElement).dataset.service))).toEqual(['db', 'api']);
});

test('6: forced colours show which tab of a project is open', async ({ page, server, admin }) => {
	await fake(page);
	await page.emulateMedia({ forcedColors: 'active' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/grid`);
	const tabs = page.getByRole('navigation', { name: 'Project pages' });
	const line = (name: string) => tabs.getByRole('link', { name }).evaluate((e) => getComputedStyle(e).borderBottomColor);
	await expect(tabs.getByRole('link')).toHaveText(['Canvas', 'Grid', 'Variables', 'Previews', 'Settings']);
	expect(await line('Grid')).not.toBe(await line('Canvas'));
});

test('7: a delete that is not confirmed is not called a failed one', async ({ page, server, admin }) => {
	await fake(page, () => [svc('api')]);
	await mockAction(page, 'services.get', svc('api'));
	await mockAction(page, 'environments.get', { project: 'shop', production_missing: false, environments: [{ project: 'shop', environment: 'production', server: 'local', services: [{ name: 'api' }] }] });
	await mockAction(page, 'projects.variables', { project: 'shop', stale: [], scopes: [] });
	await mockAction(page, 'services.delete', { service: 'shop/api', job: 1, status: 'queued' });
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/settings`);
	await page.getByRole('button', { name: 'Delete project' }).click();
	const d = page.getByRole('dialog', { name: 'Delete the project shop?' });
	await d.getByLabel('Type shop to confirm').fill('shop');
	await d.getByRole('button', { name: 'Delete shop' }).click();
	const beside = page.getByRole('status').filter({ hasText: 'Deleting api, 1 of 1.' });
	await expect(beside).toBeVisible();
	for (let i = 0; i < 160; i++) {
		await page.clock.runFor(2000);
		await page.waitForTimeout(15);
	}
	await expect(page.getByRole('alert')).toContainText('ServerDock has not confirmed that api is deleted. It may still be running.');
	await expect(page.locator('main')).not.toContainText('was not deleted');
});

test('the smaller points: moves say the way, zoom and card buttons say their state, Clear keeps focus, Stop is last', async ({ page, server, admin }) => {
	await fake(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	const api = card(page, 'api').getByRole('link', { name: 'api', exact: true });
	await expect(card(page, 'db')).toContainText('Postgres 17');
	await api.focus();
	await page.keyboard.press('ArrowLeft');
	await expect(page.getByRole('status').filter({ hasText: 'api moved left.' })).toBeAttached();
	await expect(page.getByRole('button', { name: /%, set zoom to 100 %$/ })).toBeVisible();
	const dots = card(page, 'api').getByRole('button', { name: 'Actions for api' });
	await expect(dots).toHaveAttribute('aria-expanded', 'false');
	await dots.click();
	await expect(dots).toHaveAttribute('aria-expanded', 'true');
	const items = page.getByRole('menu', { name: 'Actions for api' }).getByRole('menuitem');
	const words = (await items.allInnerTexts()).map((t) => t.trim());
	expect(words.indexOf('Stop')).toBe(words.indexOf('Delete') - 1);
	await page.keyboard.press('Escape');

	await page.locator('[data-testid="project-map"]').click({ button: 'right', position: { x: 5, y: 200 } });
	await page.getByRole('menuitem', { name: 'Create...' }).click();
	await expect(page.getByRole('menu', { name: 'Create' }).getByRole('menuitem', { name: 'Application' })).toBeFocused();
	await page.keyboard.press('Escape');

	await page.goto(`${server.baseURL}/projects/shop/grid`);
	await page.getByRole('searchbox', { name: 'Search services' }).fill('nothing like this');
	await page.getByRole('button', { name: 'Clear the filters' }).click();
	await expect(page.getByRole('searchbox', { name: 'Search services' })).toBeFocused();
});

test('the filters of the grid look like the app\'s fields, and the variables use the width of the page', async ({ page, server, admin }) => {
	await fake(page);
	await mockAction(page, 'projects.variables', { project: 'shop', stale: [], scopes: [{ scope: 'project', version: 1, variables: [] }, { scope: 'environment', version: 0, variables: [] }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/grid`);
	for (const control of [page.getByRole('searchbox', { name: 'Search services' }), page.getByLabel('Type'), page.getByLabel('Sort by')]) await expect(control).toHaveCSS('border-top-left-radius', '8px');
	await page.goto(`${server.baseURL}/projects/shop/variables`);
	const panel = page.getByRole('region', { name: 'Project variables' });
	const tabs = page.getByRole('navigation', { name: 'Project pages' });
	await expect(panel).toBeVisible();
	expect((await panel.boundingBox())!.width).toBeGreaterThan((await tabs.boundingBox())!.width - 2);
});
