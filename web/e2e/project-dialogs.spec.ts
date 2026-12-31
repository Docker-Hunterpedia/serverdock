import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, serviceFixture } from './seed';

// Plan 0051 D14: creating and a service's logs, variables and terminal open over the project's page.
test.use({ storageState: { cookies: [], origins: [] } });

async function fake(page: Page) {
	const svc = serviceFixture({ project: 'shop', name: 'api' });
	await mockAction(page, 'services.list', { services: [svc] });
	await mockAction(page, 'services.get', svc);
	await mockAction(page, 'deploys.list', { deploys: [] });
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop', created_at: '2026-01-01T00:00:00Z', services: 1, environment: 'production' }] });
	await mockAction(page, 'services.env_get', { service: 'shop/api', version: 0, vars: [] });
	await page.route('**/api/v1/actions/projects.links', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { project: 'shop', links: [], unread: [], positions: [] } }) }));
}
const create = async (page: Page, entry: string) => {
	await page.getByRole('button', { name: 'Create', exact: true }).first().click();
	await page.getByRole('button', { name: entry }).click();
};
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('create opens over the canvas, asks before typed text is lost, and links to the full page', async ({ page, server, admin }) => {
	await fake(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	await create(page, 'Application');
	const d = page.getByRole('dialog', { name: 'New application' });
	await expect(d.getByRole('link', { name: 'Open full page' })).toHaveAttribute('href', '/services/new?project=shop');
	await d.getByLabel('Git repository').check();
	await expect(d.getByLabel('Repository address')).toBeVisible();
	await expect(d.getByRole('link', { name: 'Open full page' })).toHaveAttribute('href', '/services/new?project=shop&from=git');
	await noScroll(page);
	await expectNoAxeViolations(page, 'new application over the canvas');
	await d.getByLabel('Name', { exact: true }).fill('web');
	await page.keyboard.press('Escape');
	const ask = page.getByRole('dialog', { name: 'Close and lose what you typed?' });
	await page.keyboard.press('Escape'); // the question's own Escape: nothing is closed
	await expect(ask).toBeHidden();
	await expect(d.getByLabel('Name', { exact: true })).toHaveValue('web');
	await d.getByRole('button', { name: 'Close', exact: true }).click();
	await ask.getByRole('button', { name: 'Close', exact: true }).click();
	await expect(d).toBeHidden();
	await expect(page).toHaveURL(/\/projects\/shop$/);

	for (const [entry, title] of [['Database', 'New database'], ['Compose', 'Compose stack']]) {
		await create(page, entry);
		const form = page.getByRole('dialog', { name: title });
		await expect(form.getByRole('textbox').first()).toBeVisible();
		await form.getByRole('button', { name: 'Close', exact: true }).click();
		await expect(form).toBeHidden();
	}
});

test('variables and logs of a service open from its card, and focus comes back to the card', async ({ page, server, admin }) => {
	await fake(page);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/projects/shop`);
	const dots = page.locator('[data-testid="project-map"] li[data-service="api"]').getByRole('button', { name: 'Actions for api' });
	for (const [entry, title, inside, kind] of [['Variables', 'Variables of api', 'Environment variables', 'environment'], ['View logs', 'Logs of api', 'Live output', 'logs']]) {
		await dots.click();
		await page.getByRole('menuitem', { name: entry }).click();
		const d = page.getByRole('dialog', { name: title });
		await expect(d.getByRole('heading', { name: inside })).toBeVisible();
		await expect(d.getByRole('link', { name: 'Open full page' })).toHaveAttribute('href', `/services/shop/api/${kind}`);
		await noScroll(page);
		await expectNoAxeViolations(page, `${title} over the canvas`);
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
		await expect(dots).toBeFocused();
	}
});
