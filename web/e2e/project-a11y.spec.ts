import type { Page } from '@playwright/test';
import { expect, signIn, test } from './fixtures';
import { mockAction, serviceFixture, mockServiceDetail } from './seed';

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
	await expect(tabs.getByRole('link')).toHaveText(['Canvas', 'Grid', 'Variables', 'Networks', 'Previews', 'Settings']);
	expect(await line('Grid')).not.toBe(await line('Canvas'));
});

test('7: a delete is one request for the whole project, and queued is not called deleted', async ({ page, server, admin }) => {
	const asked: unknown[] = [];
	await fake(page, () => [svc('db', { database: true }), svc('api')]);
	await page.route('**/api/v1/actions/services.get', (r) => r.fulfill(json(svc(r.request().postDataJSON().service.split('/')[1], { volumes: [{ kind: 'volume', name: 'data', target: '/d' }] }))));
	await mockAction(page, 'environments.get', { project: 'shop', production_missing: false, environments: [{ project: 'shop', environment: 'production', server: 'local', services: [{ name: 'api' }] }] });
	await mockAction(page, 'projects.variables', { project: 'shop', stale: [], scopes: [] });
	await page.route('**/api/v1/actions/projects.delete', (r) => {
		asked.push(r.request().postDataJSON());
		return r.fulfill(json({ project: 'shop', queued: [{ service: 'shop/api', job: 1, status: 'queued' }, { service: 'shop/db', job: 2, status: 'queued' }] }));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/settings`);
	await page.getByRole('button', { name: 'Delete project' }).click();
	const d = page.getByRole('dialog', { name: 'Delete the project shop?' });
	await expect(d).toContainText('volumes data (kept unless ticked below)');
	await d.getByLabel('Also delete volumes').check();
	// The dialog's title and button now say that data goes too.
	const data = page.getByRole('dialog', { name: 'Delete shop and its data?' });
	await data.getByLabel('Type shop to confirm').fill('shop');
	await data.getByRole('button', { name: 'Delete shop and its volumes' }).click();
	await expect(page.locator('#settings-said')).toContainText('Delete queued for api, db. They are not deleted yet.');
	await expect(page.locator('#settings-said')).toBeFocused();
	expect(asked).toEqual([{ project: 'shop', services: ['api', 'db'], delete_volumes: true, volumes: ['api/data', 'db/data'] }]);
});

test('from staging, "Deploy N services" leaves production alone and never starts a stopped service', async ({ page, server, admin }) => {
	const at = (name: string, over: Record<string, unknown> = {}) => svc(name, { service: `shop-staging/${name}`, project: 'shop-staging', git: { repo_url: 'https://example.com/a/b', branch: 'main' }, ...over });
	await fake(page, () => [at('api'), at('worker', { state: 'exited', stop: { at: '2026-01-01T00:00:00Z', by: 'x' } })]);
	await mockAction(page, 'projects.variables', { project: 'shop-staging', scopes: [], stale: [{ service: 'shop-staging/api' }, { service: 'shop-staging/worker' }, { service: 'shop/api' }] });
	const deployed: string[] = [];
	await page.route(/services\.deploy$|builds\.start$/, (r) => {
		deployed.push(r.request().postDataJSON().service);
		return r.fulfill(json({}));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop-staging/variables`);
	await expect(page.getByRole('link', { name: 'shop/api' })).toHaveAttribute('href', '/projects/shop/variables');
	await expect(page.locator('main')).toContainText('worker is stopped and is not deployed here.');
	await page.getByRole('button', { name: 'Deploy 1 service' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Deploy', exact: true }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Queued for api.' })).toBeVisible();
	expect(deployed).toEqual(['shop-staging/api']);
});

test('a code dialog that was cancelled never shows the values', async ({ page, server, admin }) => {
	await fake(page);
	await mockAction(page, 'projects.variables', { project: 'shop', stale: [], scopes: [{ scope: 'project', version: 1, variables: [{ name: 'TOKEN', used_by: [] }] }, { scope: 'environment', version: 1, variables: [{ name: 'OTHER', used_by: [] }] }] });
	let answer = () => {};
	await page.route('**/api/v1/actions/projects.variables_reveal', async (r) => {
		await new Promise<void>((done) => (answer = done));
		await r.fulfill(json({ project: 'shop', scope: 'project', version: 1, variables: [{ name: 'TOKEN', value: 'canary-late-value' }] }));
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/variables`);
	await page.getByRole('button', { name: 'Reveal values of project variables' }).click();
	const code = page.getByRole('dialog', { name: 'Show the values?' });
	await code.getByLabel('6-digit code').fill('123456');
	await code.getByRole('button', { name: 'Show values' }).click();
	await code.getByRole('button', { name: 'Cancel' }).click();
	await page.getByRole('button', { name: 'Reveal values of environment variables' }).click();
	const late = page.waitForResponse('**/projects.variables_reveal');
	answer();
	await late;
	await page.waitForTimeout(300);
	await expect(page.locator('main')).not.toContainText('canary-late-value');
	await expect(code).toBeVisible();
});

test('a service that restarts for ever is not read for ever', async ({ page, server, admin }) => {
	let reads = 0;
	await fake(page, () => (reads++, [svc('api', { state: 'restarting' })]));
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await expect(card(page, 'api')).toBeVisible();
	await page.clock.fastForward('09:58');
	for (let i = 0; i < 3; i++) {
		await page.clock.runFor(4000);
		await page.waitForTimeout(100);
	}
	await expect(page.getByRole('status').filter({ hasText: 'this page stopped reading' })).toBeVisible();
	const then = reads;
	await page.clock.runFor(30_000);
	await page.waitForTimeout(200);
	expect(reads).toBe(then);
});

test("after a card was moved here, another person's place for it is shown on the next read", async ({ page, server, admin }) => {
	const places = [{ service: 'api', x: 0, y: 0 }];
	await fake(page, () => [svc('api')], places);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	const li = page.locator('[data-testid="project-map"] li[data-service="api"]');
	const saved = page.waitForResponse('**/projects.layout_set');
	await li.getByRole('link', { name: 'api', exact: true }).focus();
	await page.keyboard.press('ArrowRight');
	await saved;
	const mine = await li.getAttribute('style');
	places[0] = { service: 'api', x: 400, y: 200 };
	await page.getByRole('button', { name: 'Refresh' }).first().click();
	await expect.poll(() => li.getAttribute('style')).not.toBe(mine);
});

test('second look: Enter in a field with an error gives the field a new focus, so the error is read', async ({ page, server, admin }) => {
	await fake(page);
	await mockAction(page, 'projects.variables', { project: 'shop', stale: [], scopes: [{ scope: 'project', version: 1, variables: [{ name: 'TOKEN', used_by: [] }] }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/variables`);
	const enterAndCount = (id: string) =>
		page.locator(id).evaluate((el) => {
			(window as unknown as { focused: number }).focused = 0;
			el.addEventListener('focus', () => (window as unknown as { focused: number }).focused++);
		});
	const count = () => page.evaluate(() => (window as unknown as { focused: number }).focused);
	await page.getByRole('button', { name: 'Reveal values of project variables' }).click();
	await page.locator('#var-code').fill('12');
	await enterAndCount('#var-code');
	await page.locator('#var-code').press('Enter');
	await expect.poll(count).toBe(1);
	await expect(page.locator('#var-code')).toBeFocused();
	await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();
	await page.getByRole('button', { name: /^Add variable/ }).first().click();
	await page.locator('#v-name').fill('1 bad name');
	await enterAndCount('#v-name');
	await page.locator('#v-name').press('Enter');
	await expect.poll(count).toBe(1);
});

test('second look: a restart that ends on a service with an older failed deploy is not told as a failed deploy', async ({ page, server, admin }) => {
	let reads = 0;
	const last = { number: 3, status: 'failed', trigger: 'manual', created_at: '2026-01-01T00:00:00Z', finished_at: '2026-01-01T00:01:00Z' };
	await fake(page, () => [svc('api', { state: reads++ ? 'running' : 'restarting', last_deploy: last })]);
	await page.clock.install();
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await expect(card(page, 'api')).toBeVisible();
	await page.clock.runFor(4500);
	await expect(page.getByRole('status').filter({ hasText: 'api: running.' })).toBeAttached();
	await expect(page.locator('main')).not.toContainText('deploy #3 failed');
});

test('second look: a delete that stopped halfway is said on the card', async ({ page, server, admin }) => {
	await fake(page, () => [svc('api', { needs_attention: 'delete_interrupted' }), svc('db', { needs_attention: 'delete_confirm_again' })]);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await expect(card(page, 'api')).toContainText('A delete was interrupted');
	await expect(card(page, 'db')).toContainText('Delete asks to be confirmed again');
});

test('second look: "Who can reach" does not say the internet cannot, where ports may be published', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', active_deploy: 1, container_port: 80, public_port: null }), []);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.locator('main')).toContainText('No domain and no public port. Published ports and access from outside are not listed here.');
});

test('the rest: a create from the Previews tab is said there', async ({ page, server, admin }) => {
	await fake(page);
	await page.route(/actions\/services\.create$/, (r) => r.fulfill(json({ service: svc('worker') })));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/previews`);
	await create(page, 'Application');
	const d = page.getByRole('dialog', { name: 'New application' });
	await d.getByLabel('Name', { exact: true }).fill('worker');
	await d.getByLabel('Image', { exact: true }).fill('nginx:1');
	await d.getByRole('button', { name: /^Create/ }).click();
	const said = page.locator('#main [role="status"]').filter({ hasText: 'worker' });
	await expect(said).toBeVisible();
	await expect(said).toBeFocused();
});

test('the rest: the settings list comes before the page when it cannot stand beside it', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', active_deploy: 1 }), []);
	await signIn(page, server, admin);
	await page.setViewportSize({ width: 1280, height: 900 });
	await page.goto(`${server.baseURL}/services/shop/api/settings`);
	const list = page.getByRole('navigation', { name: 'Settings of api' });
	const first = () => list.evaluate((n) => !!(n.compareDocumentPosition(document.querySelector('.pagebody')!) & Node.DOCUMENT_POSITION_FOLLOWING));
	await expect(list).toBeVisible();
	await expect.poll(first).toBe(false);
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await expect.poll(first).toBe(true);
});

test('the rest: the .env buttons and the code dialog; a save after a change by someone else; Escape keeps typed text', async ({ page, server, admin }) => {
	await fake(page);
	let version = 1;
	await page.route('**/api/v1/actions/projects.variables', (r) =>
		r.fulfill(json({ project: 'shop', stale: [], scopes: [{ scope: 'project', version, variables: [{ name: 'TOKEN', used_by: [] }] }, { scope: 'environment', version: 0, variables: [] }] }))
	);
	const bases: number[] = [];
	await page.route('**/api/v1/actions/projects.variables_set', (r) => {
		bases.push(r.request().postDataJSON().base_version);
		if (bases.length > 1) return r.fulfill(json({}));
		version = 2;
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'The variables changed meanwhile.' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop/variables`);
	await expect(page.getByRole('button', { name: /^Edit as \.env ?, project variables$/ })).toBeVisible();
	await expect(page.getByRole('button', { name: /^Edit as \.env ?, environment variables$/ })).toBeVisible();
	await page.getByRole('button', { name: 'Reveal values of project variables' }).click();
	await expect(page.locator('#var-code')).toBeFocused();
	await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();

	await page.getByRole('button', { name: 'Add variable' }).first().click();
	await page.getByRole('dialog').getByLabel('Where').selectOption('project');
	await page.locator('#v-name').fill('OTHER');
	await page.locator('#v-value').fill('long-enough-value');
	await page.getByRole('button', { name: 'Save variable' }).click();
	await expect(page.getByRole('dialog')).toContainText('The variables changed meanwhile.');
	await page.getByRole('button', { name: 'Save variable' }).click();
	await expect.poll(() => bases).toEqual([1, 2]);

	await page.getByRole('button', { name: /^Edit as \.env ?, environment variables$/ }).click();
	const text = page.getByRole('dialog', { name: 'Edit environment variables' });
	await text.getByLabel('One NAME=value per line').fill('A=1');
	await page.keyboard.press('Escape');
	await expect(page.getByRole('dialog', { name: 'Close and lose what you typed?' })).toBeVisible();
});

test('the rest: the public port card says only that there is no public port', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', active_deploy: 1, public_port: null, domains: [{ name: 'api.example.com', unicode: 'api.example.com', primary: true }] }), []);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/settings`);
	await expect(page.locator('#port')).toContainText('It has no public port.');
	await expect(page.locator('#port')).not.toContainText('private');
	await expect(page.locator('#f-s-publicPort-hint, #s-publicPort-hint').first()).toContainText("ServerDock's firewall, when it is on, opens the port by itself");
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
	await expect(items.filter({ hasText: 'Networks' })).toHaveAttribute('href', '/projects/shop/networks');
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
