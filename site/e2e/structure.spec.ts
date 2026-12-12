import { expect, test } from './fixtures';
import { runsIn, sitePaths } from './pages';

const TARGETS = [
	'.site-header a', '.site-header summary', '.site-footer a', '.docs-nav a', '.docs-nav summary',
	'.toc a', '.evidence', 'a.edit', 'a.source', 'summary', '.btn', '.link-strong', '.block-link', '.band-source a', '.prerelease',
	'.screen-full a', '.card a', '.hub-list a', '.jump a', '.phase-group a', '.road-card a', '.planned a', '.gh-links a',
].join(', ');

for (const path of sitePaths()) {
	test.describe(path, () => {
		test.beforeEach(({}, info) => {
			test.skip(!runsIn(path, info.project.name), 'reduced matrix for generated doc pages');
		});

		test('skip link is the first tab stop and moves focus to main', async ({ page, browserName }) => {
			test.skip(browserName === 'webkit' && process.platform === 'darwin', 'WebKit on macOS does not Tab to links by default (Safari needs Option+Tab)');
			await page.goto(path);
			await page.keyboard.press('Tab');
			const first = await page.evaluate(() => (document.activeElement as HTMLElement).className);
			expect(first).toBe('skip-link');
			await expect(page.locator('.skip-link')).toBeInViewport();
			await page.keyboard.press('Enter');
			expect(await page.evaluate(() => document.activeElement?.id)).toBe('main');
		});

		test('focus is visible on every link and summary', async ({ page, browserName }) => {
			test.skip(browserName === 'webkit' && process.platform === 'darwin', 'WebKit on macOS does not Tab to links by default');
			await page.goto(path);
			const n = await page.locator('a:visible, summary:visible').count();
			for (let i = 0; i < n + 1; i++) {
				await page.keyboard.press('Tab');
				const ring = await page.evaluate(() => {
					const el = document.activeElement as HTMLElement;
					if (!el || el === document.body) return null;
					const s = getComputedStyle(el);
					return { tag: el.tagName, text: el.textContent?.trim().slice(0, 30), style: s.outlineStyle, width: parseFloat(s.outlineWidth), offset: parseFloat(s.outlineOffset) };
				});
				if (ring) expect(ring.style !== 'none' && ring.width >= 2, JSON.stringify(ring)).toBe(true);
			}
		});

		test('one h1 and no skipped heading levels', async ({ page }) => {
			await page.goto(path);
			const levels = await page.$$eval('h1,h2,h3,h4,h5,h6', (hs) => hs.map((h) => Number(h.tagName[1])));
			expect(levels.filter((l) => l === 1)).toHaveLength(1);
			expect(levels[0]).toBe(1);
			for (let i = 1; i < levels.length; i++) expect(levels[i] - levels[i - 1], `heading order ${levels.join(',')}`).toBeLessThanOrEqual(1);
		});

		test('no horizontal scroll outside table regions and code blocks, and the header is not sticky', async ({ page }) => {
			await page.goto(path);
			const r = await page.evaluate(() => ({
				over: document.documentElement.scrollWidth - document.documentElement.clientWidth,
				pos: getComputedStyle(document.querySelector('header')!).position,
			}));
			expect(r.over).toBeLessThanOrEqual(0);
			expect(['static', 'relative']).toContain(r.pos);
		});

		test('one main nav is in the accessibility tree and links with the same name go to the same place', async ({ page }) => {
			await page.goto(path);
			// The narrow header keeps its nav in a closed <details>; open it so the one that shows at this width is in the tree.
			await page.$$eval('details', (ds) => ds.forEach((d) => d.setAttribute('open', '')));
			// A nav is named by aria-label or by the heading its aria-labelledby points at (the footer's "Product" and "Project").
			const navs = await page.$$eval('nav', (ns) => ns.filter((n) => n.getClientRects().length > 0).map((n) => {
				const ids = (n.getAttribute('aria-labelledby') ?? '').split(/\s+/).filter(Boolean);
				const byRef = ids.map((id) => document.getElementById(id)?.textContent?.replace(/\s+/g, ' ').trim() ?? '').join(' ');
				return (n.getAttribute('aria-label') ?? byRef).trim();
			}));
			for (const n of navs) expect(n, `every visible nav has an accessible name: ${navs}`).not.toBe('');
			expect(new Set(navs).size, `visible navs ${navs}`).toBe(navs.length);
			expect(navs.filter((n) => n === 'Main' || n === 'Main menu'), 'one main nav (wide, or the narrow menu)').toHaveLength(1);
			// The rule covers the site's own links. Links inside a rendered doc (.doc) are the doc's prose,
			// which repeats a file name for different anchors ("security.md"); they follow the in-context rule.
			const links = await page.$$eval('a:not(.skip-link)', (as) => as.filter((a) => a.getClientRects().length > 0 && !a.closest('.doc')).map((a) => [a.textContent!.replace(/\s+/g, ' ').trim(), (a as HTMLAnchorElement).getAttribute('href')]));
			const byName = new Map<string, Set<string>>();
			for (const [name, href] of links) byName.set(name!, (byName.get(name!) ?? new Set()).add(href!));
			for (const [name, hrefs] of byName) expect(hrefs.size, `link name "${name}" is used for ${[...hrefs]}`).toBe(1);
		});

		test('the narrow menu opens with Enter and Space', async ({ page, viewport }) => {
			test.skip((viewport?.width ?? 1280) >= 768, 'the Menu is shown below 48rem only');
			await page.goto(path);
			const summary = page.locator('.nav-narrow summary');
			await summary.focus();
			await page.keyboard.press('Enter');
			await expect(page.locator('.nav-narrow')).toHaveAttribute('open', '');
			await page.keyboard.press('Space');
			await expect(page.locator('.nav-narrow')).not.toHaveAttribute('open', '');
			await page.keyboard.press('Space');
			await expect(page.locator('.nav-narrow')).toHaveAttribute('open', '');
		});

		test('targets are at least 44x44 px, and in-text links at least 24 px', async ({ page, viewport }) => {
			test.skip((viewport?.width ?? 1280) > 700, 'checked at phone, 320 px and 400% zoom widths');
			await page.goto(path);
			// open every <details> so the narrow-nav links are laid out
			await page.$$eval('details', (ds) => ds.forEach((d) => d.setAttribute('open', '')));
			const small = await page.$$eval(TARGETS, (els) =>
				els.filter((e) => e.getClientRects().length > 0).map((e) => {
					const r = e.getBoundingClientRect();
					return { text: e.textContent!.trim().slice(0, 30), w: Math.round(r.width), h: Math.round(r.height) };
				}).filter((r) => r.w < 44 || r.h < 44));
			expect(small).toEqual([]);
			const inText = await page.$$eval('main p a:not([class]), main li a:not([class])', (els) =>
				els.filter((e) => e.getClientRects().length > 0).map((e) => ({ text: e.textContent!.trim().slice(0, 30), h: Math.round(e.getBoundingClientRect().height) })).filter((r) => r.h < 24));
			expect(inText).toEqual([]);
		});

		test('text spacing (WCAG 1.4.12) clips and overlaps nothing', async ({ browser, baseURL, browserName }, info) => {
			test.skip(info.project.name !== 'desktop' && info.project.name !== 'phone-320' && browserName !== 'webkit', 'run at desktop, 320 px and WebKit');
			const ctx = await browser.newContext({ bypassCSP: true, viewport: info.project.use.viewport ?? { width: 1280, height: 800 }, baseURL });
			try {
				const page = await ctx.newPage();
				await page.goto(path);
				await page.addStyleTag({ content: '*{line-height:1.5 !important;letter-spacing:.12em !important;word-spacing:.16em !important} p{margin-bottom:2em !important}' });
				await page.$$eval('details', (ds) => ds.forEach((d) => d.setAttribute('open', '')));
				const clipped = await page.$$eval('body *', (els) =>
					els.filter((e) => {
						// The window frame's path is aria-hidden decoration, truncated with an ellipsis by design (R4-7).
						if (e.closest('.sr-only') || e.classList.contains('sr-only') || e.closest('svg') || e.classList.contains('frame-path')) return false;
						// The Home hero crops its screenshot on purpose (max height 32rem, overflow hidden on the <picture>): an image is not text, so nothing readable is clipped.
						if (e.tagName === 'PICTURE' && e.closest('.hero-fig')) return false;
						const s = getComputedStyle(e);
						const clips = ['hidden', 'clip'].includes(s.overflowX) || ['hidden', 'clip'].includes(s.overflowY);
						return clips && (e.scrollHeight > e.clientHeight + 1 || e.scrollWidth > e.clientWidth + 1);
					}).map((e) => e.tagName + '.' + e.className));
				expect(clipped).toEqual([]);
				const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
				expect(over).toBeLessThanOrEqual(0);
			} finally {
				await ctx.close();
			}
		});
	});
}

// ---- Revision 4: header at narrow widths, colour scheme, screenshot markup ----

test('the header at 320 px and 400% zoom: no sideways scroll, "Pre-release" visible without the menu, no overlap, tab order', async ({ page, browserName }, info) => {
	test.skip(!['phone-320', 'zoom-400'].includes(info.project.name), '320 px and 400% zoom only');
	await page.goto('/');
	const m = await page.evaluate(() => {
		const box = (sel: string) => {
			const r = document.querySelector(sel)!.getBoundingClientRect();
			return { l: r.left, t: r.top, r: r.right, b: r.bottom, w: r.width, h: r.height };
		};
		const header = document.querySelector('header')!;
		return { scroll: header.scrollWidth, client: header.clientWidth, brand: box('.brand'), link: box('.prerelease'), summary: box('.nav-narrow summary'), visible: document.querySelector('.prerelease')!.getClientRects().length > 0 };
	});
	expect(m.scroll).toBeLessThanOrEqual(m.client);
	expect(m.visible).toBe(true);
	expect(m.link.w).toBeGreaterThanOrEqual(44);
	expect(m.link.h).toBeGreaterThanOrEqual(44);
	const overlap = (a: typeof m.brand, b: typeof m.brand) => a.l < b.r - 1 && b.l < a.r - 1 && a.t < b.b - 1 && b.t < a.b - 1;
	expect(overlap(m.brand, m.link)).toBe(false);
	expect(overlap(m.brand, m.summary)).toBe(false);
	expect(overlap(m.link, m.summary)).toBe(false);
	test.skip(browserName === 'webkit' && process.platform === 'darwin', 'WebKit on macOS does not Tab to links by default');
	const order: string[] = [];
	await page.keyboard.press('Tab'); // the skip link
	for (let i = 0; i < 3; i++) {
		await page.keyboard.press('Tab');
		order.push(await page.evaluate(() => (document.activeElement as HTMLElement).className || document.activeElement!.tagName));
	}
	expect(order).toEqual(['brand', 'prerelease', 'SUMMARY']);
});

test('the site is dark under any colour-scheme setting, and the page says so', async ({ browser, baseURL }, info) => {
	test.skip(info.project.name !== 'desktop', 'one project is enough: it sets its own colour scheme');
	for (const colorScheme of ['light', 'no-preference'] as const) {
		const ctx = await browser.newContext({ colorScheme, baseURL });
		try {
			const page = await ctx.newPage();
			await page.goto('/');
			expect(await page.evaluate(() => getComputedStyle(document.body).backgroundColor), colorScheme).toBe('rgb(9, 13, 18)');
			await expect(page.locator('meta[name="color-scheme"]')).toHaveAttribute('content', 'dark');
		} finally { await ctx.close(); }
	}
});

test('forced colours: the page does not force a light theme of its own', async ({ page }, info) => {
	test.skip(info.project.name !== 'forced-colors', 'forced-colors project only');
	await page.goto('/');
	await expect(page.locator('meta[name="color-scheme"]')).toHaveAttribute('content', 'dark');
	expect(await page.evaluate(() => matchMedia('(forced-colors: active)').matches)).toBe(true);
});

test('screenshot markup: the default image is the dark capture, light files appear only in <source media="print">', async ({ page }, info) => {
	test.skip(info.project.name !== 'desktop', 'markup is the same in every project');
	for (const path of ['/', '/features/']) {
		await page.goto(path);
		const m = await page.$$eval('figure.screen', (figs) => figs.map((f) => ({
			src: f.querySelector('img')!.getAttribute('src')!,
			srcset: f.querySelector('img')!.getAttribute('srcset')!,
			sources: [...f.querySelectorAll('source')].map((x) => ({ media: x.getAttribute('media'), srcset: x.getAttribute('srcset')! })),
			links: [...f.querySelectorAll('.screen-full a')].map((a) => a.getAttribute('href')!),
			light: /Light theme\./.test(f.querySelector('figcaption')?.textContent ?? ''),
		})));
		expect(m.length, path).toBeGreaterThan(0);
		for (const f of m) {
			// A figure whose caption says "Light theme." (the Home strip's Overview) shows the light capture on purpose.
			expect(f.src).toContain(f.light ? '-light-' : '-dark-');
			if (!f.light) expect(f.srcset).not.toContain('-light-');
			for (const x of f.sources) expect(x.media === 'print' && x.srcset.includes('-light-') && !x.srcset.includes('-dark-')).toBe(true);
			for (const l of f.links) expect(l).toContain(f.light ? '-light-' : '-dark-');
		}
	}
});

test('no transition or animation runs under reduced motion on Home', async ({ page }, info) => {
	test.skip(info.project.name !== 'reduced-motion', 'reduced-motion project only');
	await page.goto('/');
	const n = await page.evaluate(() => [...document.querySelectorAll('*')].filter((e) => { const s = getComputedStyle(e); return s.animationName !== 'none' || parseFloat(s.transitionDuration) > 0; }).length);
	expect(n).toBe(0);
});

test('the current page is shown without colour: bold, a 2px underline, and a marker on the docs sidebar', async ({ page }, info) => {
	test.skip(!['desktop', 'forced-colors', 'contrast-more'].includes(info.project.name), 'desktop, forced colours and more contrast');
	await page.goto('/docs/architecture/');
	const cur = page.locator('.nav-wide a[aria-current="page"]');
	await expect(cur).toHaveText('Docs');
	const m = await cur.evaluate((el) => { const s = getComputedStyle(el); return { weight: Number(s.fontWeight), line: s.textDecorationLine, thick: parseFloat(s.textDecorationThickness) }; });
	expect(m.weight).toBeGreaterThanOrEqual(700);
	expect(m.line).toContain('underline');
	expect(m.thick).toBeGreaterThanOrEqual(2);
	const other = await page.locator('.nav-wide a:not([aria-current]):not(.btn-github)').first().evaluate((el) => { const s = getComputedStyle(el); return { weight: Number(s.fontWeight), line: s.textDecorationLine }; });
	expect(other.weight).toBeLessThan(700);
	expect(other.line).toBe('none');
	const side = await page.$$eval('.docs-nav-wide a', (as) => as.map((a) => { const s = getComputedStyle(a); return { cur: a.getAttribute('aria-current'), style: s.borderInlineStartStyle, width: parseFloat(s.borderInlineStartWidth), weight: Number(s.fontWeight) }; }));
	expect(side.filter((x) => x.cur === 'page')).toHaveLength(1);
	for (const x of side) {
		if (x.cur === 'page') {
			expect(x.weight).toBe(700);
			expect(x.width).toBeGreaterThanOrEqual(2);
		} else expect(x.style === 'none' || x.width === 0, 'a non-current docs link has no border').toBe(true);
	}
});
