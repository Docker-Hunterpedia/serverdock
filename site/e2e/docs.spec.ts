import { expect, test } from './fixtures';
import { runsIn, sitePaths } from './pages';

// The generated doc pages (plan 0014 step 3). axe, heading order, targets, focus and the no-other-host
// and CSP checks already run on every sitemap page (axe.spec.ts, structure.spec.ts); this file adds the
// checks that only apply to rendered docs.
const docPaths = sitePaths().filter((p) => p.startsWith('/docs/') || p === '/security/' || p === '/contributing/' || p === '/roadmap/');

test('the sitemap lists the generated pages', () => {
	expect(docPaths).toEqual(expect.arrayContaining(['/docs/', '/docs/vision/', '/docs/security/', '/docs/security-evidence/', '/docs/security-risks/', '/docs/security-unattended/', '/docs/decisions/0001-license/', '/security/', '/contributing/', '/roadmap/']));
});

for (const path of docPaths) {
	test.describe(path, () => {
		test.beforeEach(({}, info) => {
			test.skip(!runsIn(path, info.project.name), 'reduced matrix for generated doc pages');
		});

		test('tables are labelled scroll regions, code blocks are focusable, images have a size and load', async ({ page }) => {
			await page.goto(path);
			const regions = await page.$$eval('.table-region', (rs) => rs.map((r) => ({
				role: r.getAttribute('role'),
				tab: r.getAttribute('tabindex'),
				label: document.getElementById(r.getAttribute('aria-labelledby') ?? '')?.textContent ?? '',
				table: r.firstElementChild?.tagName,
				display: getComputedStyle(r.querySelector('table')!).display,
			})));
			for (const r of regions) expect(r).toMatchObject({ role: 'region', tab: '0', table: 'TABLE', display: 'table' });
			for (const r of regions) expect(r.label.length).toBeGreaterThan(3);
			expect(await page.$$eval('pre', (ps) => ps.filter((p) => p.getAttribute('tabindex') !== '0').length)).toBe(0);
			expect(await page.$$eval('main input, main button, main select, main textarea', (e) => e.length)).toBe(0);
			const imgs = await page.$$eval('main img', (is) => is.map((i) => ({ w: i.getAttribute('width'), h: i.getAttribute('height'), lazy: i.getAttribute('loading'), alt: i.getAttribute('alt') })));
			for (const i of imgs) expect(i).toMatchObject({ lazy: 'lazy' });
			for (const i of imgs) expect(Number(i.w) > 0 && Number(i.h) > 0 && !!i.alt).toBe(true);
			await page.$$eval('img', (is) => is.forEach((i) => ((i as HTMLImageElement).loading = 'eager')));
			await page.waitForLoadState('load');
			expect(await page.$$eval('main img', (is) => is.filter((i) => !(i as HTMLImageElement).complete || (i as HTMLImageElement).naturalWidth === 0).length)).toBe(0);
		});

		test('the sidebar comes before main on /docs/ pages, and the page names its source and its edit link', async ({ page }) => {
			await page.goto(path);
			if (path.startsWith('/docs/')) {
				const order = await page.evaluate(() => {
					const nav = document.querySelector('nav[aria-label="Docs"], nav[aria-label="Docs pages"]');
					const main = document.querySelector('main');
					return !!nav && !!main && !!(nav.compareDocumentPosition(main) & Node.DOCUMENT_POSITION_FOLLOWING);
				});
				expect(order).toBe(true);
			}
			if (path !== '/docs/') {
				await expect(page.locator('a.source')).toHaveCount(1);
				await expect(page.locator('a.edit')).toHaveCount(1);
				expect(await page.locator('a.edit').innerText()).toMatch(/^Edit .+ on GitHub$/);
			}
		});
	});
}

test('/roadmap/: #status exists, the header Pre-release link leads to it, and the milestones are listed in order', async ({ page }) => {
	await page.goto('/roadmap/#status');
	await expect(page.locator('h2#status')).toBeVisible();
	const ids = await page.$$eval('.milestones li b', (bs) => bs.map((b) => b.textContent));
	expect(ids).toEqual(['M1', 'M2', 'M3a', 'M3b', 'M4a', 'M7a', 'M7b', 'M5', 'M6', 'M4b', 'M8', 'M9']);
	await page.goto('/');
	await page.locator('.site-header .prerelease').click();
	await expect(page).toHaveURL(/\/roadmap\/#status$/);
});

test('the roadmap chart sits in a figure with a caption that says when it was drawn', async ({ page }) => {
	await page.goto('/docs/roadmap/');
	const fig = page.locator('figure.chart');
	await expect(fig.locator('img')).toHaveAttribute('alt', /ServerDock phases 0 to 5/);
	await expect(fig.locator('figcaption')).toContainText('can lag the checklists below');
	expect(await fig.locator('p a').count()).toBeGreaterThanOrEqual(6);
});

test('a task-list mark has a hidden word, and the drawn mark is not read', async ({ page }) => {
	await page.goto('/docs/roadmap/');
	const li = page.locator('.doc li', { has: page.locator('.task-done') }).first();
	await expect(li.locator('.sr-only').first()).toHaveText('Done: ');
	await expect(li.locator('.task-mark')).toHaveAttribute('aria-hidden', 'true');
	await expect(page.locator('.doc li', { has: page.locator('.task-open') }).first().locator('.sr-only').first()).toHaveText('Not done yet: ');
});

test('GitHub links in a doc say so for screen readers and stay in the same tab', async ({ page }) => {
	await page.goto('/docs/roadmap/');
	const a = page.locator('.doc a[href*="/blob/main/"]').first();
	await expect(a.locator('.sr-only')).toHaveText(' (on GitHub)');
	expect(await a.getAttribute('target')).toBeNull();
});

test('every link that says "(on GitHub)" has the visible, hidden-from-readers arrow', async ({ page }) => {
	for (const path of ['/docs/', '/docs/roadmap/', '/docs/security/', '/security/', '/contributing/', '/docs/decisions/0001-license/']) {
		await page.goto(path);
		const bad = await page.$$eval('a', (as) =>
			as
				.filter((a) => [...a.querySelectorAll('.sr-only')].some((s) => (s.textContent ?? '').trim().endsWith('(on GitHub)')))
				.filter((a) => !a.querySelector('.ext[aria-hidden="true"]'))
				.map((a) => a.getAttribute('href')));
		expect(bad, `${path}: GitHub links without the arrow`).toEqual([]);
	}
});
