import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, serviceFixture } from './seed';

// Plan 0051: the Variables and Settings tabs of a project. The answers are given here.
test.use({ storageState: { cookies: [], origins: [] } });

const CANARY = 'canary-shared-value';
const SERVICES = [serviceFixture({ project: 'shop', name: 'api' }), serviceFixture({ project: 'shop', name: 'db', database: true, image_ref: 'postgres:18' })];

type Sent = { name: string; body: Record<string, unknown> }[];
async function fake(page: Page): Promise<Sent> {
	const sent: Sent = [];
	await mockAction(page, 'services.list', { services: SERVICES });
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop', created_at: '2026-01-01T00:00:00Z', services: 2, environment: 'production', title: 'The shop' }] });
	const answers: Record<string, unknown> = {
		'projects.links': { project: 'shop', links: [], unread: [], positions: [], title: 'The shop', description: 'Sells things' },
		'projects.variables': {
			project: 'shop',
			stale: [{ service: 'shop/api' }],
			scopes: [
				{ scope: 'project', version: 3, variables: [{ name: 'DB_PASSWORD', used_by: ['shop/api'] }] },
				{ scope: 'environment', version: 0, variables: [] }
			]
		},
		'projects.variables_reveal': { project: 'shop', scope: 'project', version: 3, variables: [{ name: 'DB_PASSWORD', value: CANARY }] },
		'environments.get': {
			project: 'shop',
			production_missing: false,
			environments: [
				{ project: 'shop', environment: 'production', server: 'local', services: [{ name: 'api' }, { name: 'db' }] },
				{ project: 'shop-staging', environment: 'staging', server: 'local', services: [] }
			]
		}
	};
	for (const [name, data] of Object.entries(answers))
		await page.route(`**/api/v1/actions/${name}`, (r) => {
			sent.push({ name, body: r.request().postDataJSON() });
			return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
		});
	await page.route(/\/api\/v1\/actions\/(projects\.variables_set|projects\.about_set|services\.deploy|environments\.delete)$/, (r) => {
		sent.push({ name: new URL(r.request().url()).pathname.split('/').pop()!, body: r.request().postDataJSON() });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: {} }) });
	});
	return sent;
}
const of = (sent: Sent, name: string) => sent.filter((s) => s.name === name).map((s) => s.body);
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('Shared variables and settings of a project', () => {
	test('values are hidden until a code, a variable is added, the stale service is deployed', async ({ page, server, admin }) => {
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/variables`);
		await expect(page.getByRole('heading', { name: 'Project variables' })).toBeVisible();
		await expect(page.locator('main')).not.toContainText(CANARY);
		await noScroll(page);
		await expectNoAxeViolations(page, 'the variables');

		await page.getByRole('button', { name: 'Reveal values' }).click();
		const code = page.getByRole('dialog', { name: 'Show the values?' });
		await code.getByLabel('6-digit code').fill('123456');
		await code.getByRole('button', { name: 'Show values' }).click();
		await expect(page.locator('main')).toContainText(CANARY);
		expect(of(sent, 'projects.variables_reveal')).toEqual([{ project: 'shop', scope: 'project', code: '123456' }]);
		await page.getByRole('button', { name: 'Hide values' }).click();
		await expect(page.locator('main')).not.toContainText(CANARY);

		await page.getByRole('button', { name: 'Add variable' }).click();
		const add = page.getByRole('dialog', { name: 'Add variable' });
		await add.getByLabel('Where').selectOption('project');
		await add.getByLabel('Name').fill('TOKEN');
		await add.getByLabel('Value').fill('short');
		await expect(add).toContainText('A value under 8 characters is not hidden in logs.');
		await add.getByRole('button', { name: 'Save variable' }).click();
		await expect(add).toBeHidden();
		expect(of(sent, 'projects.variables_set')).toEqual([{ project: 'shop', scope: 'project', base_version: 3, set: [{ name: 'TOKEN', value: 'short' }] }]);

		await page.getByRole('button', { name: 'Deploy 1 service' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Deploy', exact: true }).click();
		await expect.poll(() => of(sent, 'services.deploy')).toEqual([{ service: 'shop/api' }]);
	});

	test('settings: title and description are saved, an empty environment is deleted, delete project is closed', async ({ page, server, admin }) => {
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/projects/shop/settings`);
		await expect(page.getByRole('heading', { level: 1, name: 'The shop' })).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the settings of a project');

		await page.getByLabel('Description').fill('Sells more things');
		await page.getByRole('button', { name: 'Save changes' }).click();
		await expect.poll(() => of(sent, 'projects.about_set')).toEqual([{ project: 'shop', title: 'The shop', description: 'Sells more things' }]);

		await expect(page.getByRole('button', { name: 'Delete project' })).toHaveAttribute('aria-disabled', 'true');
		await page.getByRole('button', { name: 'Actions for staging' }).click();
		await page.getByRole('list', { name: 'Actions for staging' }).getByRole('button', { name: 'Delete' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Delete shop-staging' }).click();
		await expect.poll(() => of(sent, 'environments.delete')).toEqual([{ project: 'shop-staging', services: [] }]);
	});
});
