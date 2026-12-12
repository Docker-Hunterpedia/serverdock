import { expect, test } from './fixtures';

// The drift pin (plan 0014 R4-12): computed values on Home, not pixels, so fonts cannot make it flaky.
// Home is the approved 2026-12-12 design: a centred hero, then bands. Its h1 clamp has a 4.75rem (76 px) maximum.
test.describe('design drift pin', () => {
	test.beforeEach(({}, info) => test.skip(info.project.name !== 'desktop', 'desktop project only'));

	for (const size of [{ width: 1280, height: 800 }, { width: 1440, height: 900 }]) {
		test(`Home at ${size.width} x ${size.height}`, async ({ page }) => {
			await page.setViewportSize(size);
			await page.goto('/');
			const m = await page.evaluate(() => {
				const px = (s: string, p: string) => parseFloat(getComputedStyle(document.querySelector(s)!).getPropertyValue(p));
				const lefts = (sel: string) => new Set([...document.querySelectorAll(sel)].map((e) => Math.round(e.getBoundingClientRect().left))).size;
				const inner = document.querySelector('.hm-shot')!;
				const cs = getComputedStyle(inner);
				return {
					h1: px('h1', 'font-size'),
					h2: px('section h2', 'font-size'),
					box: inner.getBoundingClientRect().width - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight),
					flowCols: lefts('.flow > *'),
					gridCols: lefts('.hm-grid > li'),
					stripCols: lefts('.hm-strip > figure'),
					footerCols: lefts('.site-footer-in > *:not(.footer-base)'),
					overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
				};
			});
			expect(m.h1, 'the Home h1 is at its maximum, 4.75rem').toBe(76);
			expect(m.h2, 'an h2 is 44 px (2.75rem)').toBe(44);
			expect(m.box, 'the content column is at most 1136 px').toBeLessThanOrEqual(1136);
			expect(m.flowCols, 'the flow is five columns: sources, line, ServerDock, line, server').toBe(5);
			expect(m.gridCols, 'the feature grid has 4 columns').toBe(4);
			expect(m.stripCols, 'the screenshot strip has 3 columns').toBe(3);
			expect(m.footerCols, 'the footer has 4 columns').toBe(4);
			expect(m.overflow, 'no sideways scroll').toBeLessThanOrEqual(0);
		});
	}
});
