import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockServiceDetail, serviceFixture } from './seed';

// Plan 0043, C: a static site is files that the proxy serves. The screens follow the contract (c3-api.md); the server's
// answers are faked until it has static sites.
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what} at 200% text`).toBeLessThanOrEqual(0);
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
}

test('a new static site asks for a folder and sends no container settings', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	let sent: Record<string, unknown> | undefined;
	await page.route('**/api/v1/actions/services.create', (route) => {
		sent = route.request().postDataJSON() as Record<string, unknown>;
		return route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'static.dir must be a folder of the repository, such as dist or site/public' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/new?from=static`);
	await expect(page.getByRole('heading', { level: 1, name: 'Publish a static site' })).toBeVisible();
	await expect(page.locator('#f-container-port')).toHaveCount(0);
	await page.getByRole('radio', { name: 'A Docker image' }).check();
	await page.locator('#f-name').fill('site');
	await page.locator('#f-image').fill('nginx:1.27');
	const create = page.getByRole('button', { name: 'Create and deploy' });
	await create.click();
	await expect(page.locator('#f-dir')).toHaveAttribute('aria-invalid', 'true');
	await page.locator('#f-dir').fill('dist');
	await create.click();
	await expect(page.locator('main')).toContainText('A folder of an image starts with /');
	await page.getByRole('radio', { name: 'A git repository' }).check();
	await page.locator('#f-repo').fill('https://github.com/owner/repo');
	await expect(page.locator('#f-dir')).toHaveAccessibleDescription(/becomes public: backup files, source maps and config files too/);
	await page.getByRole('checkbox', { name: /Single-page app/ }).check();
	await page.getByText('Advanced', { exact: true }).click();
	await expect(page.getByRole('group', { name: 'Health check' })).toHaveCount(0);
	await sound(page, 'the new static site form');
	await create.click();
	await expect(page.locator('main')).toContainText('static.dir must be a folder of the repository');
	expect(sent).toEqual({ project: 'default', name: 'site', image_ref: '', git: { repo_url: 'https://github.com/owner/repo', branch: 'main' }, static: { dir: 'dist', spa: true }, deploy: true });
});

const site = (over: Record<string, unknown> = {}) => serviceFixture({ project: 'shop', name: 'docs', state: 'published', static: { dir: '/usr/share/nginx/html', spa: false }, active_deploy: 1, ...over });
const history = [deployFixture({ number: 1, active: true, was_live: true })];

test('a static site shows its files, not a container, and its settings change the folder', async ({ page, server, admin }) => {
	await mockServiceDetail(page, site(), history);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/docs`);
	const card = page.getByTestId('card-site');
	await expect(card).toContainText('Published: version #1');
	await expect(card).toContainText('/usr/share/nginx/html of the image');
	await expect(page.getByRole('button', { name: 'Restart', exact: true })).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Redeploy', exact: true })).toBeVisible();
	const tabs = page.getByRole('navigation', { name: 'Service sections' });
	await expect(tabs.getByRole('link', { name: 'Logs' })).toHaveCount(0);
	await expect(tabs.getByRole('link', { name: 'Terminal' })).toHaveCount(0);
	await sound(page, 'a published static site');

	await tabs.getByRole('link', { name: 'Settings' }).click();
	const parts = page.getByRole('navigation', { name: 'Settings of docs' });
	await expect(parts.getByRole('link', { name: 'Jobs and commands' })).toBeVisible();
	for (const name of ['Network', 'TCP and UDP ports', 'Copies and workers', 'Service settings']) await expect(page.getByRole('heading', { name, exact: true, includeHidden: true })).toHaveCount(0);
	await page.getByRole('navigation', { name: 'Settings of docs' }).getByRole('link', { name: 'Network and ports' }).click();
	await expect(page.getByRole('heading', { name: 'Public port' })).toBeVisible();
	await page.getByRole('navigation', { name: 'Settings of docs' }).getByRole('link', { name: 'General' }).click();
	let sent: unknown;
	await page.route('**/api/v1/actions/services.set_static', (route) => {
		sent = route.request().postDataJSON();
		return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { service: 'shop/docs', applied: true, notice: 'Saved. Redeploy to use it.' } }) });
	});
	const form = page.getByRole('region', { name: 'Static site' });
	await expect(form.getByLabel('Folder with the files')).toHaveAccessibleDescription(/becomes public/);
	await form.getByLabel('Folder with the files').fill('/srv/www');
	await form.getByRole('button', { name: 'Save settings' }).click();
	await expect(form.getByRole('status')).toContainText('Saved. Redeploy to use it.');
	expect(sent).toEqual({ service: 'shop/docs', dir: '/srv/www', spa: false });
	await sound(page, 'the settings of a static site');
});

test('missing files are said, with Redeploy', async ({ page, server, admin }) => {
	await mockServiceDetail(page, site({ state: 'missing', needs_attention: 'site_files_missing', static: { dir: 'dist', spa: true } }), history);
	await mockAction(page, 'services.redeploy', { service: 'shop/docs', deploy: 2, status: 'queued' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/docs`);
	await expect(page.getByTestId('card-site')).toContainText('The files of the live version are gone.');
	await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Settings' }).click();
	await expect(page.getByRole('navigation', { name: 'Settings of docs' })).toBeVisible();
	await expect(page.getByRole('navigation', { name: 'Settings of docs' }).getByRole('link', { name: 'Jobs and commands' })).toHaveCount(0);
	await page.goBack();
	await page.getByRole('button', { name: 'Redeploy the site' }).click();
	await expect(page.getByRole('dialog', { name: 'Redeploy shop/docs?' })).toContainText('The old files keep being served');
	await sound(page, 'a static site with missing files');
});
