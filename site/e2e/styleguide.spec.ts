import { expect, test } from './fixtures';

test.describe('styleguide components', () => {
	test('deploy stages: an ol with hidden state words, no role=img, no aria-live', async ({ page }) => {
		await page.goto('/styleguide/');
		await expect(page.locator('figure.stages-figure > ol')).toHaveCount(1);
		await expect(page.locator('.stages li').first().locator('.sr-only')).toHaveText(/done/);
		expect(await page.locator('.stages-figure [role=img], .stages-figure [aria-live]').count()).toBe(0);
	});

	test('table region: labelled, focusable, native table display, cue only below 37.5rem', async ({ page, viewport }) => {
		await page.goto('/styleguide/');
		const region = page.locator('.table-region');
		await expect(region).toHaveAttribute('role', 'region');
		await expect(region).toHaveAttribute('tabindex', '0');
		const label = await region.getAttribute('aria-labelledby');
		await expect(page.locator(`#${label}`)).toHaveText('Example figures');
		expect(await page.locator('.table-region table').evaluate((t) => getComputedStyle(t).display)).toBe('table');
		const narrow = (viewport?.width ?? 1280) < 600;
		expect(await page.locator('.scroll-cue').isVisible()).toBe(narrow);
	});

	test('table region: the sticky first column is at most 40% of the region at 320 px', async ({ page, viewport }) => {
		test.skip((viewport?.width ?? 1280) > 340, '320 px only');
		await page.goto('/styleguide/');
		const m = await page.evaluate(() => {
			const region = document.querySelector('.table-region')!.getBoundingClientRect();
			const th = document.querySelector('.table-region tbody th')!;
			return { region: region.width, th: th.getBoundingClientRect().width, pos: getComputedStyle(th).position };
		});
		expect(m.pos).toBe('sticky');
		expect(m.th).toBeLessThanOrEqual(m.region * 0.4 + 1);
	});

	test('the docs sidebar comes before main in the DOM', async ({ page }) => {
		await page.goto('/styleguide/');
		expect(await page.evaluate(() => document.querySelector('.docs-nav')!.compareDocumentPosition(document.querySelector('main')!) & Node.DOCUMENT_POSITION_FOLLOWING)).toBeTruthy();
	});

	// Computed styles only: this cannot see how Windows high contrast or Firefox forced colours
	// actually render. Checklist rows 9 and 10 stay manual.
	test('forced colours: frames, band items, cards, buttons and wireframes keep real borders', async ({ page }, info) => {
		test.skip(info.project.name !== 'forced-colors', 'forced-colors project only');
		await page.goto('/styleguide/');
		const m = await page.evaluate(() => {
			const bs = (sel: string) => { const c = getComputedStyle(document.querySelector(sel)!); return ['Top', 'Right', 'Bottom', 'Left'].map((d) => c.getPropertyValue(`border-${d.toLowerCase()}-style`)).find((v) => v !== 'none') ?? 'none'; };
			return ['.frame', '.band > li', '.features > li', '.btn-secondary', '.table-region', 'figure.wireframe', '.preview-badge'].map((sel) => [sel, bs(sel)]);
		});
		for (const [sel, style] of m) expect(style, sel).not.toBe('none');
	});

	test('the buttons and the pill: primary has a fill and a border, the pill is not a link', async ({ page }, info) => {
		test.skip(info.project.name === 'forced-colors', 'colours are system colours there');
		await page.goto('/styleguide/');
		await expect(page.locator('.pill-status')).toHaveText('Pre-release · Phase 1 · not ready for production yet');
		expect(await page.locator('.pill-status a').count()).toBe(0);
		const b = await page.locator('.btn-primary').evaluate((el) => { const s = getComputedStyle(el); return { border: s.borderTopWidth, bg: s.backgroundColor, h: el.getBoundingClientRect().height }; });
		expect(b.border).toBe('1px');
		expect(b.bg, 'the accent token of the redesign (#C8F36A)').toBe('rgb(200, 243, 106)');
		expect(b.h).toBeGreaterThanOrEqual(48);
	});

	test('reduced motion: nothing animates', async ({ page }, info) => {
		test.skip(info.project.name !== 'reduced-motion', 'reduced-motion project only');
		await page.goto('/styleguide/');
		const anim = await page.evaluate(() => [...document.querySelectorAll('*')].filter((e) => getComputedStyle(e).animationName !== 'none').length);
		expect(anim).toBe(0);
		expect(await page.evaluate(() => getComputedStyle(document.documentElement).scrollBehavior)).toBe('auto');
	});
});

test.describe('screenshot figures (Screen)', () => {
	test('the figure has a decorative badge, dimensions, a caption ending in the Demo data sentence and a picture source for light', async ({ page }) => {
		await page.goto('/styleguide/');
		const fig = page.locator('figure.screen').first();
		await expect(fig.locator('.frame-head')).toHaveAttribute('aria-hidden', 'true');
		await expect(fig.locator('.badge-demo')).toHaveText('Demo data');
		const img = fig.locator('img');
		for (const a of ['width', 'height', 'alt']) expect(await img.getAttribute(a), a).toBeTruthy();
		await expect(img).toHaveAttribute('decoding', 'async');
		await expect(fig.locator('source')).toHaveAttribute('media', 'print');
		await expect(fig.locator('figcaption')).toContainText('Demo data: the states are staged with seeded rows and mocked API responses.');
		expect((await fig.locator('figcaption').innerText()).trim().endsWith('mocked API responses.')).toBe(true);
	});

	test('one full-size link, to the dark file, with a unique name, in the same tab and at least 44 px tall', async ({ page }) => {
		await page.goto('/styleguide/');
		const link = page.locator('figure.screen').first().locator('.screen-full a');
		await expect(link).toHaveCount(1);
		await expect(link).toContainText('Open the full-size image file');
		expect(await link.getAttribute('href')).toMatch(/dark-\d+\.webp$/);
		expect(await link.getAttribute('target')).toBeNull();
		expect((await link.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	});

	test('the phone figure has no full-size link and is at most 300 px wide', async ({ page }) => {
		await page.goto('/styleguide/');
		const fig = page.locator('figure.screen--phone');
		await expect(fig.locator('.screen-full')).toHaveCount(0);
		expect((await fig.boundingBox())!.width).toBeLessThanOrEqual(301);
	});

	test('only the eager image loads on the first view at 320 px; lazy images wait', async ({ page }, info) => {
		test.skip(info.project.name !== 'phone-320', '320 px only');
		// The lazy figure is far below the first screen, so a browser that honours loading="lazy" never requests it
		// without scrolling. Browsers may fetch lazy images near the viewport, so the request count alone could pass or
		// fail by layout: assert the markup (the lasting guarantee) and then the count, and keep the lazy figure far down.
		const seen: string[] = [];
		page.on('request', (r) => {
			if (r.url().includes('/styleguide/screens/')) seen.push(new URL(r.url()).pathname);
		});
		await page.goto('/styleguide/');
		await page.waitForLoadState('load');
		await page.waitForTimeout(300);
		const imgs = page.locator('figure.screen img');
		expect(await imgs.count()).toBe(2);
		expect(await imgs.nth(0).getAttribute('loading'), 'the eager image has no loading attribute').toBeNull();
		expect(await imgs.nth(0).getAttribute('fetchpriority')).toBe('high');
		expect(await imgs.nth(1).getAttribute('loading')).toBe('lazy');
		const below = await imgs.nth(1).evaluate((el) => el.getBoundingClientRect().top - window.innerHeight);
		// Chromium loads a lazy image within 3,000 px of the viewport when it does not know the connection type.
		expect(below, 'the lazy figure is beyond the browser lazy-load distance').toBeGreaterThan(3000);
		expect(seen, 'screenshot requests before any scrolling').toHaveLength(1);
		expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
	});
});
