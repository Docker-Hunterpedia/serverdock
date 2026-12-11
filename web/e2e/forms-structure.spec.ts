import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { dom, mockDomains } from './domains-helpers';
import { seedService } from './seed';

// Plan 0016 batch E: New service, Environment and Domains keep one h1, no skipped levels, links (not tabs) for the
// service sections, and the chosen kind is said by a radio.
test.use({ storageState: { cookies: [], origins: [] } });

/** The heading levels in main, in order. */
async function outline(page: Page): Promise<number[]> {
	return page.getByRole('main').getByRole('heading').evaluateAll((els) => els.map((e) => Number(e.tagName[1])));
}
function expectNoSkips(levels: number[]) {
	expect(levels.filter((l) => l === 1), 'one h1').toHaveLength(1);
	expect(levels[0]).toBe(1);
	for (let i = 1; i < levels.length; i++) expect(levels[i] - levels[i - 1], `level step at ${i}: ${levels.join(',')}`).toBeLessThanOrEqual(1);
}

test('New service: the kind is a radio group, Docker image is checked, later kinds are disabled and say their phase', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/new`);
	const group = page.getByRole('group', { name: 'What are you deploying?' });
	await expect(group.getByRole('radio')).toHaveCount(4);
	await expect(group.getByRole('radio', { name: /^Docker image/ })).toBeChecked();
	await expect(group.getByRole('radio', { name: /^Docker image/ })).toBeEnabled();
	for (const n of ['Git repository', 'Docker Compose', 'Database']) {
		const r = group.getByRole('radio', { name: new RegExp(`^${n}`) });
		await expect(r).toBeDisabled();
		await expect(r).not.toBeChecked();
		await expect(r).toHaveAccessibleDescription(/Later version/);
	}
	expectNoSkips(await outline(page));
	await expect(page.getByRole('tab')).toHaveCount(0);
	await expect(page.locator('main').getByRole('region')).toHaveCount(0); // the shell's Appearance section is outside main
	await expectNoAxeViolations(page, 'New service, restyled');
});

test('Environment and Domains: one h1, no skipped levels, section links and not tabs', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/environment`);
	await expect(page.getByRole('heading', { name: 'Environment variables', level: 2 })).toBeVisible();
	await expect(page.getByTestId('env-intro')).toBeVisible();
	expectNoSkips(await outline(page));
	await expect(page.getByRole('tab')).toHaveCount(0);
	const nav = page.getByRole('navigation', { name: 'Service sections' });
	await expect(nav.getByRole('link', { name: 'Environment' })).toHaveAttribute('aria-current', 'page');

	await mockDomains(page, [dom({ name: 'shop.example.com', state: 'secure', primary: true })]);
	await page.goto(`${server.baseURL}/services/shop/api/domains`);
	await expect(page.getByRole('heading', { name: 'Domains', level: 2 })).toBeVisible();
	await expect(page.getByRole('link', { name: 'Details for shop.example.com' }).first()).toBeVisible();
	expectNoSkips(await outline(page));
	await expect(page.getByRole('tab')).toHaveCount(0);
	await expect(nav.getByRole('link', { name: 'Domains' })).toHaveAttribute('aria-current', 'page');
});

test('Domain pages: one h1, no skipped levels, a breadcrumb that ends on the page', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, [dom({ name: 'shop.example.com', state: 'secure', primary: true })]);
	for (const path of ['', '/certificate']) {
		await page.goto(`${server.baseURL}/services/shop/api/domains/shop.example.com${path}`);
		await expect(page.getByRole('navigation', { name: 'Breadcrumb' }).locator('[aria-current="page"]')).toBeVisible();
		expectNoSkips(await outline(page));
	}
	await mockDomains(page, []);
	await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
	await expect(page.getByRole('heading', { name: 'Add domain', level: 1 })).toBeVisible();
	expectNoSkips(await outline(page));
	await expectNoAxeViolations(page, 'Add domain, restyled');
});
