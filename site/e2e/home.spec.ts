import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { expect, test } from './fixtures';

// Extra per-page specs run on desktop and phone only (plan 0014, footprint rule 3); axe and structure.spec.ts
// already run Home and Features in every project.
const EXTRA = ['desktop', 'phone', 'phone-320'];

test.describe('Home', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('the h1 fits in two lines at 320 px', async ({ page, viewport }) => {
		test.skip((viewport?.width ?? 1280) > 340, '320 px only');
		await page.goto('/');
		const h = await page.locator('h1').evaluate((el) => {
			const lh = parseFloat(getComputedStyle(el).lineHeight);
			return { lines: Math.round(el.getBoundingClientRect().height / lh), size: parseFloat(getComputedStyle(el).fontSize) };
		});
		expect(h.lines).toBeLessThanOrEqual(2);
		expect(h.size, 'the h1 stays larger than body text').toBeGreaterThanOrEqual(20);
	});

	test('the h1, the sub line and the chips come before the hero image', async ({ page }) => {
		await page.goto('/');
		const order = await page.evaluate(() => {
			const y = (s: string) => document.querySelector(s)!.getBoundingClientRect();
			return { h1: y('h1').top, lead: y('.lead').top, img: y('.hero-shot img').top, left: y('.hero-text').left, imgLeft: y('.hero-shot').left };
		});
		expect(order.h1).toBeLessThan(order.lead);
		const stacked = order.imgLeft <= order.left + 1;
		if (stacked) expect(order.lead).toBeLessThan(order.img);
	});

	test('the meter: a decorative SVG rect with a width attribute, text carries the meaning', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.meter svg')).toHaveAttribute('aria-hidden', 'true');
		await expect(page.locator('.meter .fill')).toHaveAttribute('width', '5.3');
		await expect(page.locator('.meter-text')).toHaveText('54 MB of 1 GB');
	});

	test('eight detail cards, each with a unique Evidence link; the Light card says research, not measurement', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.cards .card')).toHaveCount(8);
		const names = await page.$$eval('.card a.evidence', (as) => as.map((a) => a.textContent!.replace(/\s+/g, ' ').trim()));
		expect(names).toHaveLength(8);
		expect(new Set(names).size).toBe(8);
		await expect(page.locator('.card', { hasText: 'Light' }).first()).toContainText('not our measurement');
	});

	test('the status callout, the stage list and the works-today heading are honest', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.callout')).toContainText('there is no install script yet');
		await expect(page.locator('.callout a[href="/roadmap/"]')).toHaveCount(1);
		await expect(page.locator('.stages li')).toHaveCount(8);
		await expect(page.locator('.stages-figure figcaption')).toHaveText('Example of a blue-green deploy in ServerDock, not a live deploy');
		await expect(page.getByRole('heading', { name: 'What works today (M1–M3a)' })).toBeVisible();
		await expect(page.locator('#next-title + p + ol li').first()).toContainText('M3b');
	});

	test('exactly one eager image on Home, and no style attributes', async ({ page }) => {
		await page.goto('/');
		const eager = await page.$$eval('main img', (is) => is.filter((i) => i.getAttribute('loading') !== 'lazy').length);
		expect(eager).toBe(1);
		expect(await page.locator('[style]').count()).toBe(0);
	});
});

test.describe('Features', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('works today, then Planned items with a text tag and no tick', async ({ page }) => {
		await page.goto('/features/');
		await expect(page.getByRole('heading', { name: 'Works today (M1 to M3a)' })).toBeVisible();
		const planned = page.locator('ul.planned li');
		expect(await planned.count()).toBeGreaterThan(10);
		for (const li of await planned.all()) await expect(li.locator('.tag')).toHaveText('Planned');
		expect(await page.locator('ul.planned .task-mark, ul.planned .dot').count()).toBe(0);
		await expect(page.locator('a[href="/docs/features/"]')).toHaveCount(1);
	});

	test('one eager image, six figures with the demo caption, no style attributes', async ({ page }) => {
		await page.goto('/features/');
		const eager = await page.$$eval('main img', (is) => is.filter((i) => i.getAttribute('loading') !== 'lazy').length);
		expect(eager).toBe(1);
		await expect(page.locator('figure.screen')).toHaveCount(6);
		expect(await page.locator('[style]').count()).toBe(0);
	});
});

test('Home and Features have no style attributes in their HTML', ({}, info) => {
	test.skip(info.project.name !== 'desktop', 'one project is enough: this reads files');
	for (const f of ['index.html', 'features/index.html']) {
		const html = readFileSync(resolve(process.cwd(), 'dist-test', f), 'utf8');
		expect(/\sstyle\s*=/i.test(html), f).toBe(false);
	}
});
