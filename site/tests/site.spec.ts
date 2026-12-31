import { existsSync, readdirSync, readFileSync } from 'node:fs';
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

test('the guide search and the guide sidebar work', async ({ page }, info) => {
	await page.goto('/guides/');
	await page.getByRole('searchbox').fill('cloudflare');
	await expect(page.locator('#found')).toHaveText('2 found');
	await expect(page.getByRole('heading', { name: 'Manage DNS with Cloudflare' })).toBeVisible();
	await expect(page.getByRole('heading', { name: 'Add a server' })).toBeHidden();
	await page.getByRole('searchbox').fill('databases and backups');
	await expect(page.locator('#found')).toHaveText('4 found');
	await page.getByRole('searchbox').fill('zzzz');
	await expect(page.locator('#found')).toContainText('No matches');
	await page.getByRole('searchbox').fill('');
	await page.locator('main a[href="/docs/guides/mcp/"]').click();
	if (info.project.name === 'phone') await page.locator('.side-narrow > details > summary').click();
	const side = page.getByRole('navigation', { name: /^Guides/ });
	await expect(side.locator('[aria-current="page"]')).toHaveText('Connect an AI client with MCP');
	await expect(side.getByRole('link', { name: 'All guides' })).toBeVisible();
	await expect(page.getByRole('navigation', { name: 'More guides' }).getByRole('link')).toContainText(['Use the command line and CI']);
});

test('guide pictures keep their shape and open at full size', async ({ page, request }) => {
	await page.goto('/docs/guides/first-deploy/');
	const links = page.locator('.shot-link');
	await expect(links).toHaveCount(3);
	for (const link of await links.all()) {
		const img = link.locator('img');
		await link.scrollIntoViewIfNeeded();
		await expect.poll(() => img.evaluate((i: HTMLImageElement) => i.complete && i.naturalWidth)).toBeGreaterThan(0);
		// The size the build wrote is the file's own size, and the picture is not stretched.
		const s = await img.evaluate((i: HTMLImageElement) => ({ nw: i.naturalWidth, nh: i.naturalHeight, w: i.width, h: i.height, aw: Number(i.getAttribute('width')), ah: Number(i.getAttribute('height')) }));
		expect([s.aw, s.ah]).toEqual([s.nw, s.nh]);
		expect(Math.abs(s.h - (s.w * s.nh) / s.nw)).toBeLessThanOrEqual(2);
		const res = await request.get((await link.getAttribute('href'))!);
		expect(res.headers()['content-type']).toContain('image/webp');
	}
});

test('the changelog shows each version with its breaking changes', async ({ page }) => {
	await page.goto('/');
	await page.locator('.foot').getByRole('link', { name: 'Changelog' }).click();
	await expect(page).toHaveURL(/\/changelog\/$/);
	const { release } = JSON.parse(readFileSync('src/data/status.json', 'utf8'));
	const names = await page.locator('.rel h2').allTextContents();
	expect(names[0]).toBe(`v${release.version}`);
	const order = names.map((n) => n.slice(1).split('.').reduce((s, x) => s * 1000 + Number(x), 0));
	expect(order).toEqual([...order].sort((a, b) => b - a));
	await expect(page.locator('.rel-tag')).toHaveCount(1);
	for (const n of names) await expect(page.getByRole('region', { name: `Breaking changes in ${n}` })).toBeVisible();
	expect((await page.locator('main').innerText()).toLowerCase()).not.toContain('unreleased');
	// Through the versions, from the newest to the oldest and back.
	await page.getByRole('link', { name: `Everything in ${names[0]}` }).click();
	for (const n of names.slice(1)) await page.getByRole('link', { name: `Older version ${n}` }).click();
	await expect(page.getByRole('heading', { level: 1 })).toHaveText(`ServerDock ${names.at(-1)}`);
	await expect(page.getByRole('link', { name: /^Older version/ })).toHaveCount(0);
	await page.getByRole('link', { name: `Newer version ${names.at(-2)}` }).click();
	await expect(page.getByRole('heading', { level: 1 })).toHaveText(`ServerDock ${names.at(-2)}`);
});

test('the header fits at tablet widths', async ({ page }, info) => {
	test.skip(info.project.name !== 'desktop');
	for (const width of [768, 896, 1024]) {
		await page.setViewportSize({ width, height: 800 });
		await page.goto('/guides/');
		const box = (await page.locator('.top > .wrap').boundingBox())!;
		const end = (await page.locator('.top-end').boundingBox())!;
		expect(box.height, `one row at ${width}`).toBeLessThan(80);
		expect(end.x + end.width, `inside at ${width}`).toBeLessThanOrEqual(width);
		expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);
	}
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
	test('the changelog is complete and its lists open', async ({ page }, info) => {
		await page.goto('/changelog/');
		for (const b of await page.locator('.rel-break').all()) await expect(b).toBeVisible();
		await page.goto('/changelog/v0.2.0/');
		if (info.project.name === 'phone') for (const s of ['.side-narrow summary', '.toc-narrow summary']) await page.locator(s).click();
		await expect(page.getByRole('navigation', { name: 'Versions', exact: true }).getByRole('link', { name: 'v0.2.1' })).toBeVisible();
		await page.getByRole('navigation', { name: /^On this page/ }).getByRole('link', { name: 'Upgrade notes' }).click();
		await expect(page).toHaveURL(/#upgrade-notes$/);
	});
	test('the guides list is complete and no search box is shown', async ({ page }) => {
		await page.goto('/guides/');
		await expect(page.locator('.guides a:visible')).toHaveCount(readdirSync('../docs/guides').filter((n) => n.endsWith('.md')).length);
		await expect(page.getByRole('searchbox')).toHaveCount(0);
	});
});
