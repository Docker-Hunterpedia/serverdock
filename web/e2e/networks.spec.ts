import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0053: the Networks page of a project. A test server has no Docker, so the actions are answered here, and each
// test says what the server answers next.
test.use({ storageState: { cookies: [], origins: [] } });

const m = (service: string, project = 'shop') => ({ project, service });
const service = (name: string, more: object = {}) => ({ name, kind: 'app', port: 8080, no_internet: false, internet: 'yes', pending: false, public: [], warnings: [], ...more });
const SEPARATED = {
	project: 'shop',
	server: '',
	preview: false,
	services: [service('web', { public: ['shop.example.com'] }), service('api'), service('db', { kind: 'database', no_internet: true, internet: 'no' })],
	networks: [
		{ id: 1, name: 'app', shared: false, members: [m('web'), m('api')], foreign: [] },
		{ id: 2, name: 'database', shared: false, members: [m('api'), m('db')], foreign: [] }
	],
	elsewhere: []
};

type Sent = { name: string; body: Record<string, unknown> };
async function fake(page: Page, view: () => unknown = () => SEPARATED) {
	const sent: Sent[] = [];
	await page.route(/\/api\/v1\/actions\/(projects\.networks|networks\.|services\.networks_set|docker\.networks)/, (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		const body = route.request().postDataJSON() ?? {};
		sent.push({ name, body });
		const reply = (status: number, json: unknown) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(json) });
		const data = (d: unknown) => reply(200, { audit: 'recorded', data: d });
		if (name === 'projects.networks') return data(view());
		if (name === 'networks.test') return data({ result: 'not_found', name: 'db', port: 5432, ms: 3 });
		if (!body.confirm) return reply(409, { error: { code: 'confirm_reach', message: 'confirm what this changes' }, names: ['shop/web and shop/db will reach each other'] });
		return data({ pending: [{ project: 'shop', service: 'db', message: 'Docker did not answer' }] });
	});
	return sent;
}
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('Networks', () => {
	test('it shows who reaches whom, fits, and axe finds nothing', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/networks`);
		await expect(page.getByRole('heading', { name: 'Networks', level: 1 })).toBeVisible();
		if ((page.viewportSize()?.width ?? 0) > 640) {
			const matrix = page.getByRole('group', { name: 'Who can reach whom' });
			const row = (from: string) => matrix.getByRole('row', { name: new RegExp(`^${from}`) }).getByRole('cell');
			await expect(row('web')).toHaveText(['Itself', 'Yes', 'No']);
			await expect(row('db')).toHaveText(['No', 'Yes', 'Itself']);
		} else await expect(page.getByTestId('reach-list').getByRole('listitem').first()).toContainText('Does not reach: db.');
		await expect(page.getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/networks\/$/);
		// A service with a domain cannot lose the internet, and the page says why.
		await expect(page.getByText('Cannot be cut off: reachable from outside at shop.example.com.')).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the networks of a project');
	});

	test('a change that opens access is named first, sent back unchanged, and what is not applied is said', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/networks`);
		await page.getByRole('button', { name: /Open project/ }).click();
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText('shop/web and shop/db will reach each other');
		await expectNoAxeViolations(page, 'the confirmation');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Nothing was changed.' })).toBeVisible();
		await page.getByRole('button', { name: /Open project/ }).click();
		await dlg.getByRole('button', { name: 'Open the project' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved, but not applied yet: shop/db (Docker did not answer).' })).toBeVisible();
		expect(sent.filter((s) => s.name === 'networks.preset').map((s) => s.body)).toEqual([
			{ project: 'shop', preset: 'open' },
			{ project: 'shop', preset: 'open' },
			{ project: 'shop', preset: 'open', confirm: ['shop/web and shop/db will reach each other'] }
		]);
	});

	test('a connection test says what was found', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/networks`);
		await page.getByLabel('From').selectOption('shop/web');
		await page.getByLabel('To').selectOption('shop/db');
		await page.getByRole('button', { name: 'Test', exact: true }).click();
		await expect(page.getByText('web cannot find db by the name db.')).toBeVisible();
		expect(sent.find((s) => s.name === 'networks.test')?.body).toEqual({ from: m('web'), to: m('db') });
	});

	test('a change that is not applied is "Not yet", never "No", also on a 320 px screen', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, () => ({ ...SEPARATED, services: SEPARATED.services.map((s) => (s.name === 'db' ? { ...s, pending: true } : s)) }));
		await page.setViewportSize({ width: 320, height: 640 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/networks`);
		const first = page.getByTestId('reach-list').getByRole('listitem').first();
		await expect(first).toContainText('Not yet: db.');
		await expect(first).not.toContainText('Does not reach');
		await expect(page.getByText('Not yet: The change is not applied to db yet.')).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the networks on a narrow screen');
	});

	test('a refused save keeps the dialog and what was typed, by keyboard', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await page.route(/\/api\/v1\/actions\/networks\.save/, (route) =>
			route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'a project has at most 8 networks of its own' } }) })
		);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/networks`);
		await page.getByRole('button', { name: 'Add network' }).press('Enter');
		const dlg = page.getByRole('dialog', { name: 'Add network' });
		await dlg.getByRole('button', { name: 'Save network' }).press('Enter');
		await expect(dlg.getByLabel('Name')).toBeFocused();
		await dlg.getByLabel('Name').fill('extra');
		await dlg.getByLabel('api').check();
		await dlg.getByRole('button', { name: 'Save network' }).press('Enter');
		await expect(dlg.getByRole('alert')).toContainText('at most 8 networks');
		await expect(dlg.getByLabel('Name')).toHaveValue('extra');
		await expect(dlg.getByLabel('api')).toBeChecked();
	});

	test('after a network is removed the focus is on the list of them', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/networks`);
		await page.getByRole('button', { name: 'Actions for database' }).click();
		await page.getByRole('button', { name: 'Remove', exact: true }).click();
		const confirm = page.getByRole('dialog', { name: 'Remove network database from shop?' });
		await confirm.getByRole('button', { name: 'Remove network' }).click();
		await expect(page.getByRole('heading', { name: 'Your networks' })).toBeFocused();
	});

	test('Docker › Networks names what ServerDock made', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await page.route(/\/api\/v1\/actions\/docker\.networks/, (route) =>
			route.fulfill({
				contentType: 'application/json',
				body: JSON.stringify({ audit: 'recorded', data: { networks: [{ docker_name: 'serverdock-1234abcd-off', kind: 'web_off', members: [m('db')] }], services: [] } })
			})
		);
		// A test server has no Docker, and the Docker page shows nothing without its inventory.
		const none = { total: 0 };
		await page.route(/\/api\/v1\/actions\/docker\.inventory/, (route) =>
			route.fulfill({
				contentType: 'application/json',
				body: JSON.stringify({ audit: 'recorded', data: { sampled_at: new Date().toISOString(), containers: [], images: [], volumes: [], networks: [], containers_info: none, images_info: none, volumes_info: none, networks_info: none, cleanup: {} } })
			})
		);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/docker/networks`);
		await expect(page.getByText('Website access, without internet')).toBeVisible();
		await expect(page.getByText('serverdock-1234abcd-off')).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'Docker networks');
	});
});
