import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0044, E6: the catalog, an install up to "claimed" and an update, without Docker: nothing is deployed here.

const noHorizontalScroll = async (page: Page) => {
	const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
	expect(over).toBeLessThanOrEqual(0);
};

test('the catalog, an install with a site login up to "claimed", and an update; axe', async ({ page, server, admin }) => {
	test.slow(); // six axe passes in one story
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates`);
	await expect(page.getByRole('heading', { level: 1, name: 'Templates' })).toBeVisible();
	await expect(page.getByRole('link', { name: 'WordPress' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, catalog');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-catalog.png`, fullPage: true });
	await noHorizontalScroll(page);

	page.on('console', (m) => console.log('CONSOLE', m.text()));
	page.on('pageerror', (e) => console.log('PAGEERROR', e.message));
	await page.getByRole('link', { name: 'WordPress' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Install WordPress' })).toBeVisible();
	await page.getByLabel("New project's name").fill('Blog!');
	await expectNoAxeViolations(page, 'templates, install form');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-install-form.png`, fullPage: true });
	await noHorizontalScroll(page);

	// A name ServerDock would refuse: nothing is sent, and the summary has the focus.
	await page.getByRole('button', { name: 'Install', exact: true }).click();
	await expect(page.getByRole('alert')).toContainText('1 problem. Nothing was installed.');
	await expectNoAxeViolations(page, 'templates, install refused');

	// Without a domain there is no address and so no site login. (A domain needs Docker: the next test.)
	await page.getByLabel("New project's name").fill('blog');
	await page.getByRole('checkbox', { name: 'Deploy now' }).uncheck();
	await page.getByRole('button', { name: 'Install', exact: true }).click();

	await expect(page).toHaveURL(`${server.baseURL}/templates/installed/blog`);
	await expect(page.getByRole('heading', { level: 1, name: 'blog' })).toBeVisible();
	await expect(page.getByText('Not claimed yet.')).toBeVisible();
	await expect(page.getByRole('button', { name: 'Check for changes' })).toHaveAttribute('aria-disabled', 'true');
	await expectNoAxeViolations(page, 'templates, unclaimed');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-unclaimed.png`, fullPage: true });
	await noHorizontalScroll(page);

	await page.getByRole('button', { name: 'The account is claimed' }).click();
	await expect(page.getByRole('heading', { name: 'The first account' })).toBeFocused();
	await expect(page.getByRole('status').filter({ hasText: 'The account is claimed.' })).toBeVisible();

	await page.getByRole('button', { name: 'Check for changes' }).click();
	await expect(page.getByRole('heading', { name: 'What the update changes' })).toBeFocused();
	await expect(page.getByText('Back up before you update:')).toBeVisible();
	await expectNoAxeViolations(page, 'templates, update checked');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-update-checked.png`, fullPage: true });
	await noHorizontalScroll(page);
	await page.getByRole('checkbox', { name: 'Deploy what changed' }).uncheck();
	await page.getByRole('button', { name: 'Update', exact: true }).click();
	await expect(page.getByRole('heading', { name: 'Update', exact: true })).toBeFocused();

	await page.goto(`${server.baseURL}/templates`);
	await expect(page.getByRole('link', { name: 'blog' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, with an installed project');
	await noHorizontalScroll(page);
});

test('an address before the first account is claimed asks for a site login, with a generated password', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	let sent: Record<string, unknown> | undefined;
	await page.route('**/api/v1/actions/templates.install', (route) => {
		sent = route.request().postDataJSON() as Record<string, unknown>;
		return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'the services of vault are saved, but the domain failed: it is in use' } }) });
	});
	await page.goto(`${server.baseURL}/templates/vaultwarden`);
	await expect(page.getByRole('heading', { level: 1, name: 'Install Vaultwarden' })).toBeVisible();
	// The order of the three steps, and why, is read before anything is installed.
	await expect(page.getByRole('region', { name: 'The first account' })).toContainText('remove the site login');
	await page.getByLabel('Domain', { exact: true }).fill('vault.example.com');
	await page.getByRole('button', { name: 'Generate a password' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Password generated' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, site login');
	await noHorizontalScroll(page);
	await page.getByRole('button', { name: 'Install', exact: true }).click();
	await expect(page.getByRole('alert')).toContainText('the domain failed');
	expect(sent).toMatchObject({ template: 'vaultwarden', project: 'vaultwarden', domain: 'vault.example.com', login_user: 'owner', deploy: true });
	expect(String(sent!.login_password)).toMatch(/^[A-Za-z0-9_-]{32}$/);
});
