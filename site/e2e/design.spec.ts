import { expect, test } from './fixtures';

// The drift pin (plan 0014 R4-12): computed values on Home, not pixels, so fonts cannot make it flaky.
// Home's h1 has its own clamp (site redesign): its maximum is 68 px (4.25rem), below the shared --fs-hero (76 px),
// because the hero is two columns and the h1 shares its row with the screenshot.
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
					heroCols: lefts('.hero > *'),
					hoodCols: lefts('.hood > *'),
				};
			});
			// At 1280 and 1440 the preferred value is above the maximum, so Home's own clamp stops at 4.25rem.
			expect(m.h1, "the Home h1 is at its own maximum, 4.25rem").toBe(68);
			// main h2 is clamp(1.625rem, ..., 2.25rem): at 1280 and 1440 it is at its 2.25rem maximum.
			expect(m.h2, 'an h2 is 36 px').toBe(36);
			expect(m.mainBox).toBeLessThanOrEqual(1200);
			expect(m.hero).toBeLessThanOrEqual(800);
			expect(m.bandRows, 'the band items share one row').toBe(1);
			expect(m.cardCols, 'the feature grid has 3 columns').toBe(3);
			expect(m.heroCols, 'the hero has 2 columns: copy and screenshot').toBe(2);
			expect(m.hoodCols, 'the architecture section has 2 columns').toBe(2);
		});
	}
});
