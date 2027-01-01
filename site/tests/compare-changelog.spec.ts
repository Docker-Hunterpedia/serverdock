// The compare page's chooser (plan 0073) and the changelog page (plan 0076).
import AxeBuilder from '@axe-core/playwright';
import { expect, test, type Page } from '@playwright/test';

const TOOLS = ['Coolify', 'Dokploy', 'CapRover', 'Dokku'];
const table = (page: Page) => page.getByRole('table');
const sideways = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
/** The tools whose cells show in the first row. */
const shown = (page: Page) => page.locator('.cmp tbody tr:has(td)').first().locator('td:visible').evaluateAll((c) => c.map((x) => x.getAttribute('data-who')));
const violations = async (page: Page) => (await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21aa', 'wcag22aa']).analyze()).violations.map((v) => v.id);

for (const js of [true, false]) {
	test.describe(js ? 'compare' : 'compare without JavaScript', () => {
		test.use({ javaScriptEnabled: js });
		test('on a phone one tool at a time, or all four', async ({ page }, info) => {
			test.skip(info.project.name !== 'phone');
			await page.goto('/compare/');
			expect(await shown(page)).toEqual(['ServerDock', 'Coolify']);
			for (const tool of [...TOOLS, 'All four']) {
				await page.getByRole('radio', { name: tool }).check();
				expect(await shown(page)).toEqual(tool === 'All four' ? ['ServerDock', ...TOOLS] : ['ServerDock', tool]);
				expect(await sideways(page), tool).toBeLessThanOrEqual(0);
				// Stacked by CSS, it is still a table.
				await expect(table(page)).toHaveCount(1);
			}
			await page.getByRole('radio', { name: 'Coolify' }).focus();
			await page.keyboard.press('ArrowRight');
			await expect(page.getByRole('radio', { name: 'Dokploy' })).toBeChecked();
			await expect(page.getByRole('radio', { name: 'Dokploy' })).toBeFocused();
			if (!js) return;
			for (const tool of ['Dokku', 'All four']) {
				await page.getByRole('radio', { name: tool }).check();
				expect(await violations(page), tool).toEqual([]);
			}
		});
	});
}

test('compare on a wide screen has five tools, no chooser and no sideways scroll', async ({ page }, info) => {
	test.skip(info.project.name !== 'desktop');
	for (const width of [1024, 1440]) {
		await page.setViewportSize({ width, height: 900 });
		await page.goto('/compare/');
		await expect(page.getByRole('radio')).toHaveCount(0);
		expect(await shown(page)).toEqual(['ServerDock', ...TOOLS]);
		expect(await sideways(page), String(width)).toBeLessThanOrEqual(0);
		expect(await page.locator('.table-region').evaluate((e) => e.scrollWidth - e.clientWidth), String(width)).toBeLessThanOrEqual(0);
	}
	// Every row names a source for each of the other four.
	const rows = await page.locator('#sources + *, [aria-labelledby="sources"] .text ul li').allInnerTexts();
	for (const row of rows.filter((r) => !r.startsWith('ServerDock cells'))) for (const t of TOOLS) expect(row, row.slice(0, 40)).toContain(t);
});

test('a link to a section of an old version opens it', async ({ page }) => {
	await page.goto('/changelog/#v0.2.0-fixed');
	await expect(page.locator('#v0\\.2\\.0-fixed')).toBeVisible();
	await expect(page.locator('#v0\\.2\\.0-fixed')).toBeInViewport();
	expect(await sideways(page)).toBeLessThanOrEqual(0);
});
