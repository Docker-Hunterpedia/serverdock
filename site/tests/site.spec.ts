import { existsSync, readFileSync } from 'node:fs';
import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

if (!existsSync('dist/sitemap.xml')) throw new Error('run `npm run build` first');
const PAGES = [...readFileSync('dist/sitemap.xml', 'utf8').matchAll(/<loc>https:\/\/[^/]+([^<]*)<\/loc>/g)].map((m) => m[1]);

for (const path of [...PAGES, '/no-such-page/']) {
	test(path, async ({ page }) => {
		const errors: string[] = [];
		page.on('console', (m) => m.type() === 'error' && !m.text().includes('404') && errors.push(m.text()));
		page.on('pageerror', (e) => errors.push(e.message));
		const res = await page.goto(path);
		expect(res!.status()).toBe(path === '/no-such-page/' ? 404 : 200);
		await expect(page.locator('h1')).toHaveCount(1);
		expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), 'sideways scroll').toBeLessThanOrEqual(0);
		// The long template list is checked once per card style; axe over 400 equal cards takes minutes.
		const axe = new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']);
		if (path === '/templates/') axe.exclude('.cat:nth-of-type(n+2)');
		const { violations } = await axe.analyze();
		expect(violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target).join(' ')}`)).toEqual([]);
		expect(errors).toEqual([]);
	});
}

test('copy button, tabs and the template filter work', async ({ page, context }) => {
	await context.grantPermissions(['clipboard-read', 'clipboard-write']);
	await page.goto('/');
	await page.locator('[data-copy="install-cmd"]').click();
	await expect(page.locator('[data-copy="install-cmd"]')).toHaveText('Copied');
	expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(await page.locator('#install-cmd').textContent());
	await page.getByRole('tab', { name: 'REST' }).focus();
	await page.keyboard.press('ArrowRight');
	await expect(page.getByRole('tab', { name: 'CLI' })).toHaveAttribute('aria-selected', 'true');
	await expect(page.locator('#api-cli')).toBeVisible();
	await expect(page.locator('#api-rest')).toBeHidden();
	await page.goto('/templates/');
	await page.getByRole('searchbox').fill('wordpress');
	await expect(page.getByRole('heading', { name: 'WordPress', exact: true })).toBeVisible();
	await expect(page.locator('#found')).toContainText('found');
});

test('the menu opens on a phone', async ({ page }, info) => {
	test.skip(info.project.name !== 'phone');
	await page.goto('/');
	await page.locator('.menu summary').click();
	await expect(page.getByRole('navigation', { name: 'Menu' }).getByRole('link', { name: 'Features' })).toBeVisible();
});

test.describe('without JavaScript', () => {
	test.use({ javaScriptEnabled: false });
	test('every code block shows and no dead button is left', async ({ page }) => {
		await page.goto('/');
		for (const id of ['api-rest', 'api-cli', 'api-mcp', 'api-gha']) await expect(page.locator(`#${id}`)).toBeVisible();
		await expect(page.locator('#install-cmd')).toBeVisible();
		await expect(page.locator('[data-copy]:visible')).toHaveCount(0);
	});
});
