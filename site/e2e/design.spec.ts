import { expect, test } from './fixtures';

// The drift pin (plan 0014 R4-12): computed values on Home, not pixels, so fonts cannot make it flaky.
// The h1 maximum is 76 px (4.75rem); see the R4-B record in the plan for the size measured on macOS.
test.describe('design drift pin', () => {
	test.beforeEach(({}, info) => test.skip(info.project.name !== 'desktop', 'desktop project only'));

	for (const size of [{ width: 1280, height: 800 }, { width: 1440, height: 900 }]) {
		test(`Home at ${size.width} x ${size.height}`, async ({ page }) => {
			await page.setViewportSize(size);
			await page.goto('/');
			const m = await page.evaluate(() => {
				const px = (s: string, p: string) => parseFloat(getComputedStyle(document.querySelector(s)!).getPropertyValue(p));
				const lefts = (sel: string) => new Set([...document.querySelectorAll(sel)].map((e) => Math.round(e.getBoundingClientRect().left))).size;
				const tops = (sel: string) => new Set([...document.querySelectorAll(sel)].map((e) => Math.round(e.getBoundingClientRect().top))).size;
				const main = document.querySelector('main')!;
				const cs = getComputedStyle(main);
				return {
					h1: px('h1', 'font-size'),
					h2: px('section h2', 'font-size'),
					mainBox: main.getBoundingClientRect().width - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight),
					hero: document.querySelector('.hero-fig')!.getBoundingClientRect().width,
					bandRows: tops('.band > li'),
					cardCols: lefts('.features > li'),
					splitCols: lefts('.split > *'),
				};
			});
			// 1280: the preferred value 0.6rem + 6vw is 86 px, so the maximum applies at both sizes.
			expect(m.h1, 'the h1 is --fs-hero at its maximum').toBe(76);
			expect(m.h2, 'an h2 is 44 px').toBe(44);
			expect(m.mainBox).toBeLessThanOrEqual(1200);
			expect(m.hero).toBeLessThanOrEqual(800);
			expect(m.bandRows, 'the band items share one row').toBe(1);
			expect(m.cardCols, 'the feature grid has 3 columns').toBe(3);
			expect(m.splitCols, 'the section 6 split has 2 columns').toBe(2);
		});
	}
});
