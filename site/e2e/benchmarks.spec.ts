import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { IDLE_CPU, IDLE_RAM_MB } from '../src/config';
import { expect, test } from './fixtures';

// Extra per-page specs run on desktop and phone only (plan 0014, footprint rule 3); phone-320 adds the narrowest width.
const EXTRA = ['desktop', 'phone', 'phone-320'];
const data = JSON.parse(readFileSync(resolve(process.cwd(), 'src/data/benchmarks.json'), 'utf8'));

test.describe('Benchmarks', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('two tables, each a captioned table in a labelled, focusable region with scope attributes', async ({ page }) => {
		await page.goto('/benchmarks/');
		const regions = page.locator('.table-region');
		await expect(regions).toHaveCount(2);
		for (const id of ['cap-a', 'cap-b']) {
			const region = page.locator(`.table-region[aria-labelledby="${id}"]`);
			await expect(region).toHaveAttribute('role', 'region');
			await expect(region).toHaveAttribute('tabindex', '0');
			await expect(region.locator(`table > caption#${id}`)).toHaveCount(1);
			expect(await region.locator('thead th:not([scope="col"])').count()).toBe(0);
			expect(await region.locator('tbody tr').evaluateAll((rs) => rs.filter((r) => r.querySelector('th[scope="row"]') === null).length)).toBe(0);
			expect(await region.locator('table').evaluate((t) => getComputedStyle(t).display)).toBe('table');
		}
		await expect(page.locator('h2#table-a')).toHaveCount(1);
		await expect(page.locator('h2#table-b')).toHaveCount(1);
	});

	test('every Table A and Table B row is shown with its value, and unmeasured cells say so', async ({ page }) => {
		await page.goto('/benchmarks/');
		const a = page.locator('.table-region[aria-labelledby="cap-a"] tbody tr');
		await expect(a).toHaveCount(data.tableA.length + data.notMeasured.length);
		for (const r of data.tableA) await expect(page.locator('.table-region[aria-labelledby="cap-a"] tbody th', { hasText: r.label })).toBeVisible();
		await expect(page.locator('.table-region[aria-labelledby="cap-b"] tbody tr')).toHaveCount(data.tableB.length);
		for (const r of data.notMeasured) {
			const row = a.filter({ has: page.locator('th', { hasText: r.label }) });
			await expect(row).toContainText('Not measured yet');
			expect(await row.locator('td').evaluateAll((tds) => tds.filter((td) => td.textContent!.trim() === '').length)).toBe(0);
		}
		await expect(page.locator('.callout', { hasText: 'Not measured yet' })).toBeVisible();
		await expect(page.locator('main')).toContainText('not our measurements');
	});

	test('Table A shows the Home figures, and Home links to the table anchors', async ({ page }) => {
		const ram = data.tableA.find((r: { id: string }) => r.id === 'idle-ram');
		await page.goto('/benchmarks/');
		await expect(page.locator('.table-region[aria-labelledby="cap-a"] tbody tr').first()).toContainText(ram.value);
		await expect(page.locator('.table-region[aria-labelledby="cap-a"]')).toContainText(IDLE_CPU);
		await page.goto('/philosophy/');
		await expect(page.locator('.pg-tiles li').nth(0)).toContainText(`${IDLE_RAM_MB}\u00a0MB`);
		await expect(page.locator('.pg-tiles li').nth(1)).toContainText(IDLE_CPU);
		await expect(page.locator('a[href="/benchmarks/"]')).not.toHaveCount(0);
	});

	test('the scroll cue shows below 37.5rem, and the sticky first column keeps row labels visible while scrolling', async ({ page, viewport }) => {
		await page.goto('/benchmarks/');
		const narrow = (viewport?.width ?? 1280) < 600;
		await expect(page.locator('.scroll-cue').first()).toHaveText('Scroll sideways for more columns');
		expect(await page.locator('.scroll-cue').first().isVisible()).toBe(narrow);
		test.skip(!narrow, 'sticky column: phone widths only');
		for (const id of ['cap-a', 'cap-b']) {
			const region = page.locator(`.table-region[aria-labelledby="${id}"]`);
			const m = await region.evaluate((el) => {
				const r = el.getBoundingClientRect();
				const th = el.querySelector('tbody th')!;
				const heights = [...el.querySelectorAll('tbody tr')].map((tr) => tr.getBoundingClientRect().height);
				// The label's own text, not the cell: a th stretches to its row's height, which the row check covers.
				const thHeights = [...el.querySelectorAll('tbody th')].map((x) => { const range = document.createRange(); range.selectNodeContents(x); return range.getBoundingClientRect().height; });
				return { px: th.getBoundingClientRect().width, w: th.getBoundingClientRect().width / r.width, pos: getComputedStyle(th).position, scrolls: el.scrollWidth > el.clientWidth, row: Math.max(...heights), thh: Math.max(...thHeights), table: el.querySelector('table')!.getBoundingClientRect().height };
			});
			expect(m.pos).toBe('sticky');
			expect(m.w, 'the first column takes at most 40% of the region').toBeLessThanOrEqual(0.41);
			expect(m.px, 'the first column is wide enough to read, not collapsed').toBeGreaterThanOrEqual(96);
			expect(m.row, 'no row is a tall strip of one-character lines').toBeLessThan(250);
			expect(m.thh, 'no row label wraps into a tall strip').toBeLessThan(200);
			expect(m.scrolls, 'the table scrolls sideways').toBe(true);
			await region.evaluate((el) => { el.scrollLeft = el.scrollWidth; });
			// Scrolled to the far end, every row label is still inside the region and not clipped.
			const labels = await region.evaluate((el) => {
				const r = el.getBoundingClientRect();
				return [...el.querySelectorAll('tbody th')].map((th) => {
					const b = th.getBoundingClientRect();
					return { text: th.textContent!.trim(), inside: b.left >= r.left - 1 && b.right <= r.right + 1, scrollW: th.scrollWidth <= th.clientWidth + 1 };
				});
			});
			expect(labels.length).toBeGreaterThan(0);
			for (const l of labels) expect(l, `row label "${l.text}" stays visible`).toMatchObject({ inside: true, scrollW: true });
		}
	});

	test('a link focused after scrolling is not hidden under the sticky first column (WCAG 2.4.11)', async ({ page, viewport }) => {
		test.skip((viewport?.width ?? 1280) >= 600, 'sticky column: phone widths only');
		await page.goto('/benchmarks/');
		const region = page.locator('.table-region[aria-labelledby="cap-a"]');
		await region.evaluate((el) => { el.scrollLeft = 0; });
		const last = region.locator('tbody tr').first().locator('a').last();
		await last.focus();
		const m = await last.evaluate((a) => {
			const row = a.closest('tr')!;
			const th = row.querySelector('th')!.getBoundingClientRect();
			const b = a.getBoundingClientRect();
			const r = a.closest('.table-region')!.getBoundingClientRect();
			return { left: b.left, thRight: th.right, right: b.right, regionRight: r.right };
		});
		expect(m.left, 'the focused link starts after the sticky column').toBeGreaterThanOrEqual(m.thRight - 1);
		expect(m.right).toBeLessThanOrEqual(m.regionRight + 1);
	});

	test('Home and Compare show the idle figure from the data, and Table A has the crash-points row', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.hm-hero .lead')).toContainText(`${IDLE_RAM_MB}\u00a0MB`);
		await page.goto('/compare/');
		await expect(page.locator('.cmp tbody tr', { hasText: 'Panel memory when idle' }).locator('td').first()).toContainText(`${IDLE_RAM_MB} MB`);
		await page.goto('/benchmarks/');
		const row = page.locator('.table-region[aria-labelledby="cap-a"] tbody tr', { has: page.locator('th', { hasText: 'Crash recovery: kill -9 test stages' }) });
		await expect(row).toHaveCount(1);
		await expect(row).toContainText('20 stages, 3 runs');
		expect(await row.evaluate((tr) => tr.getBoundingClientRect().height)).toBeLessThan(250);
	});

	test('external source links carry the visible cue and a hidden destination', async ({ page }) => {
		await page.goto('/benchmarks/');
		const n = await page.locator('.table-region td a').count();
		expect(await page.locator('.table-region td a .ext[aria-hidden="true"]').count()).toBe(n);
		const hidden = await page.$$eval('.table-region td a .sr-only', (els) => els.map((e) => e.textContent!));
		for (const h of hidden) expect(h).toMatch(/\((on GitHub|external site)\)$/);
		expect(hidden.some((h) => h.includes('external site'))).toBe(true);
	});

	test('no style attributes, and every source link has a unique accessible name', async ({ page }) => {
		await page.goto('/benchmarks/');
		expect(await page.locator('[style]').count()).toBe(0);
		const names = await page.$$eval('.table-region td a', (as) => as.map((a) => a.textContent!.replace(/\s+/g, ' ').trim()));
		expect(new Set(names).size).toBe(names.length);
		for (const n of names) expect(n).toMatch(/^(Source|[0-9a-f]{7,40}) for /);
	});
});
