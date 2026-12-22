import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { expect, test } from './fixtures';

// Specs for the markup of the redesigned pages (Features, Roadmap, Docs hub, Benchmarks, 404, footer).
// Desktop, phone and 320 px only (plan 0014, footprint rule 3); axe, structure and forced-colours specs cover the rest.
const EXTRA = ['desktop', 'phone', 'phone-320'];
type Milestone = { id: string; title: string; state: string };
const status = JSON.parse(readFileSync(resolve(process.cwd(), 'src/data/status.json'), 'utf8')) as { stage: string; phase: string; as_of: string; early_usable: string; release: null | { version: string; date: string }; milestones: Milestone[] };
// Done, Built (not closed) and Next, by state; a column with no milestone is left out (src/lib/status.ts).
const COLUMNS = [['done', 'Done'], ['built', 'Built, not closed'], ['next', 'Next']] as const;
const columns = COLUMNS.map(([state, title]) => [title, status.milestones.filter((m) => m.state === state)] as const).filter(([, items]) => items.length > 0);
const DEMO = 'Demo data: the states are staged with seeded rows and mocked API responses.';

test.describe('redesigned pages', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('Features: six rows from one array, each with its own real screenshot marked as demo data, and a jump index that resolves', async ({ page }) => {
		await page.goto('/features/');
		const rows = page.locator('article.feature-row');
		await expect(rows).toHaveCount(6);
		for (const row of await rows.all()) {
			await expect(row.locator('h3')).toHaveCount(1);
			await expect(row).toHaveAccessibleName(await row.locator('h3').innerText());
			await expect(row.locator('figure.screen')).toHaveCount(1);
			await expect(row.locator('figure.screen .badge-demo')).toHaveText('Demo data');
			await expect(row.locator('figure.screen figcaption')).toContainText(DEMO);
		}
		const links = await page.$$eval('nav.jump a', (as) => as.map((a) => [a.getAttribute('href')!, a.textContent!.trim()]));
		expect(links.map((l) => l[1])).toEqual([...(await page.locator('article.feature-row h3').allTextContents()), 'Service settings', 'Safety and recovery']);
		for (const [href, text] of links) await expect(page.locator(href), `jump target for "${text}"`).toHaveCount(1);
		await expect(page.locator('nav.jump')).toHaveAttribute('aria-label', 'Features that work today');
	});

	test('Features: section order, the Safety and recovery cards, and planned work grouped by phase with nothing that looks available', async ({ page }) => {
		await page.goto('/features/');
		expect(await page.locator('main h2').allTextContents()).toEqual(['Works today (M1 to M3b)', 'Safety and recovery', 'Built, not closed', 'Planned', 'Built with AI, led by a human', 'What’s next']);
		const safety = page.locator('section[aria-labelledby="safety"]');
		await expect(safety.locator('ul.card-grid > li.card')).toHaveCount(6);
		for (const c of await safety.locator('li.card').all()) await expect(c.locator('h3')).toHaveCount(1);
		const groups = page.locator('section[aria-labelledby="planned-title"] .phase-group');
		await expect(groups).toHaveCount(status.release ? 4 : 5); // the Phase 1 group is empty once the first release is out
		for (const g of await groups.all()) {
			await expect(g.locator('h3')).toHaveCount(1);
			await expect(g).toHaveAccessibleName(await g.locator('h3').innerText());
			const items = g.locator('ul.planned > li');
			expect(await items.count()).toBeGreaterThan(0);
			for (const li of await items.all()) await expect(li.locator('.tag')).toHaveText('Planned');
		}
		await expect(page.locator('section[aria-labelledby="planned-title"] .section-lead')).toContainText('None of this is built yet.');
		// Planned work carries no screenshot, no button and no link to something to run or install.
		expect(await page.locator('section[aria-labelledby="planned-title"] :is(figure, img, .btn, button)').count()).toBe(0);
		expect(await page.locator('section[aria-labelledby="planned-title"] .phase-group a').count()).toBe(0);
		// The work that exists is not repeated as planned, and planned items are not on the "works today" side.
		expect(await page.locator('section[aria-labelledby="today-title"] .tag, section[aria-labelledby="safety"] .tag').count()).toBe(0);
		await expect(page.locator('main')).not.toContainText(/\b(install script is available|available now|download now)\b/i);
	});

	test('Features: the release wording is on the page, and What’s next lists the built, not closed milestones in order', async ({ page }) => {
		await page.goto('/features/');
		await expect(page.locator('.page-head .lead')).toContainText(status.release ? `ServerDock v${status.release.version} is the current release.` : 'ServerDock is pre-release.');
		await expect(page.locator('.page-head .lead')).toContainText('Nothing planned is shown as available.');
		const got = await page.locator('section[aria-labelledby="next-title"] ol.milestones li').evaluateAll((lis) => lis.map((l) => l.textContent!.replace(/\s+/g, ' ').trim()));
		expect(got).toEqual(status.milestones.filter((m) => m.state === 'built').map((m) => `${m.id} ${m.title}`));
	});

	test('Roadmap: the facts come from status.json, the cards hold every milestone once, and the early usable one is marked', async ({ page }) => {
		await page.goto('/roadmap/');
		const facts = page.locator('section[aria-labelledby="status"] dl.facts');
		await expect(facts.locator('dt')).toHaveText(['Stage', 'Phase', 'Release', 'As of']);
		await expect(facts.locator('dd').nth(0)).toHaveText(status.stage);
		await expect(facts.locator('dd').nth(1)).toContainText(status.phase);
		await expect(facts.locator('dd').nth(2)).toContainText(status.release ? `v${status.release.version}, published ${status.release.date}` : `Not published yet. The installer and signed releases are built (milestone ${status.early_usable}), but no release is published, so there is nothing to install.`);
		await expect(facts.locator('dd').nth(3).locator('time')).toHaveAttribute('datetime', status.as_of);
		const cards = page.locator('ol.road > li.road-card');
		await expect(cards).toHaveCount(columns.length);
		const want = columns;
		for (let i = 0; i < want.length; i++) {
			const [title, items] = want[i];
			await expect(cards.nth(i).locator('h3')).toContainText(title);
			await expect(cards.nth(i).locator('h3 .road-count')).toHaveText(String(items.length));
			await expect(cards.nth(i).locator('h3 .sr-only')).toHaveText(`, ${items.length} ${items.length === 1 ? 'milestone' : 'milestones'}`);
			expect(await cards.nth(i).locator('ol.milestones li b').allTextContents(), title).toEqual(items.map((m) => m.id));
		}
		const early = page.locator('ol.road li', { has: page.locator('b', { hasText: new RegExp(`^${status.early_usable}$`) }) });
		await expect(early.locator('.note')).toHaveText('(the early usable version)');
		await expect(page.locator('.road .note')).toHaveCount(1);
		await expect(page.locator('main h2').first()).toHaveText('Project status');
		// The "nothing is done early" promise is in the page lead only, not repeated in the section lead.
		await expect(page.locator('.page-head .lead')).toContainText('Nothing is shown as done before its milestone closes.');
		await expect(page.locator('section[aria-labelledby="status"] .section-lead')).not.toContainText('Nothing is shown as done');
	});

	test('Docs hub: named sections, every ADR listed once in order, GitHub-only records say so, and no link goes nowhere', async ({ page }) => {
		await page.goto('/docs/');
		await expect(page.locator('.hub > section.card > h2')).toHaveText(['Start here', 'Security', 'Design', 'Reference', 'Decisions', 'Engineering records']);
		for (const s of await page.locator('.hub > section.card').all()) await expect(s).toHaveAccessibleName(await s.locator('h2').innerText());
		const adrs = await page.locator('ol.adr-list li').evaluateAll((lis) => lis.map((l) => [l.querySelector('.adr-n')!.textContent, l.querySelector('a')!.getAttribute('href')]));
		expect(adrs.length).toBeGreaterThanOrEqual(13);
		expect(adrs.map((a) => a[0])).toEqual([...adrs.map((a) => a[0])].sort());
		expect(new Set(adrs.map((a) => a[1])).size).toBe(adrs.length);
		for (const [, href] of adrs) expect(href).toMatch(/^\/docs\/decisions\/\d{4}-[a-z0-9-]+\/$/);
		const gh = page.locator('section[aria-labelledby="records"] a');
		await expect(gh).toHaveCount(3);
		for (const a of await gh.all()) {
			await expect(a.locator('.sr-only')).toHaveText(' (on GitHub)');
			await expect(a.locator('.ext')).toHaveAttribute('aria-hidden', 'true');
			expect(await a.getAttribute('href')).toMatch(/^https:\/\/github\.com\//);
		}
		const hrefs = await page.$$eval('.hub a[href^="/"]', (as) => as.map((a) => a.getAttribute('href')!));
		for (const h of new Set(hrefs)) expect((await page.request.get(h)).status(), h).toBe(200);
	});

	test('Benchmarks: section heads, the Method list, the Not measured yet callout and the Table B note', async ({ page }) => {
		await page.goto('/benchmarks/');
		expect(await page.locator('main h2').allTextContents()).toEqual(['Method', 'Table A: ServerDock', 'Table B: other panels']);
		for (const id of ['method', 'table-a', 'table-b']) {
			const head = page.locator(`section[aria-labelledby="${id}"] > header.section-head`);
			await expect(head.locator(`h2#${id}`)).toHaveCount(1);
			expect((await head.locator('.section-lead').innerText()).length).toBeGreaterThan(20);
		}
		await expect(page.locator('ul.method > li')).toHaveCount(4);
		await expect(page.locator('section[aria-labelledby="table-b"] .section-lead')).toContainText('not our measurements');
		await expect(page.locator('section[aria-labelledby="table-b"] p.table-note')).toContainText('not a measurement');
		await expect(page.locator('.callout', { hasText: 'Not measured yet' })).toBeVisible();
	});

	test('404: answers 404, is not indexed, says what happened and offers Home and Docs as 48 px buttons', async ({ page }) => {
		const res = await page.goto('/this-page-does-not-exist/');
		expect(res?.status()).toBe(404);
		await expect(page.locator('h1')).toHaveText('Page not found');
		await expect(page.locator('meta[name="robots"]')).toHaveAttribute('content', /noindex/);
		const btns = page.locator('.notfound .cta a');
		await expect(btns).toHaveText(['Home', 'Docs']);
		await expect(btns.nth(0)).toHaveAttribute('href', '/');
		await expect(btns.nth(1)).toHaveAttribute('href', '/docs/');
		for (const b of await btns.all()) expect((await b.boundingBox())!.height).toBeGreaterThanOrEqual(48);
	});

	test('footer: brand, "Product", "Documentation" and "Trust" navs named by their h2s, a base row, and the honest hosting and tracking line', async ({ page }) => {
		await page.goto('/');
		const foot = page.locator('footer.site-footer');
		await expect(foot.locator('nav')).toHaveCount(3);
		for (const name of ['Product', 'Documentation', 'Trust']) await expect(foot.getByRole('navigation', { name })).toHaveCount(1);
		await expect(foot.locator('nav h2')).toHaveText(['Product', 'Documentation', 'Trust']);
		await expect(foot.locator('.footer-base')).toContainText('No tracking, no cookies, no third-party scripts.');
		for (const a of await foot.locator('a[href^="https://github.com"]').all()) await expect(a.locator('.sr-only')).toHaveText(' (on GitHub)');
	});
});

test('forced colours: Features cards and phase groups, and Roadmap facts and cards keep borders', async ({ page }, info) => {
	test.skip(info.project.name !== 'forced-colors', 'forced-colors project only');
	const bordered = (sel: string) => page.evaluate((s) => {
		const el = document.querySelector(s);
		if (!el) return `missing ${s}`;
		const c = getComputedStyle(el);
		return ['top', 'right', 'bottom', 'left'].some((d) => parseFloat(c.getPropertyValue(`border-${d}-width`)) > 0 && c.getPropertyValue(`border-${d}-style`) !== 'none');
	}, sel);
	await page.goto('/features/');
	for (const sel of ['.card', '.phase-group', '.jump a', '.tag', '.stages-figure']) expect(await bordered(sel), sel).toBe(true);
	await page.goto('/roadmap/');
	for (const sel of ['dl.facts', '.road-card']) expect(await bordered(sel), sel).toBe(true);
	await page.goto('/docs/');
	expect(await bordered('.hub .card'), '.hub .card').toBe(true);
});

test('more contrast: the primary button and the pill keep a visible border', async ({ page }, info) => {
	test.skip(info.project.name !== 'contrast-more', 'contrast-more project only');
	await page.goto('/');
	for (const sel of ['.btn-primary', '.btn-secondary', '.pill-status']) {
		const w = await page.locator(sel).first().evaluate((el) => parseFloat(getComputedStyle(el).borderTopWidth));
		expect(w, sel).toBeGreaterThanOrEqual(1);
	}
});
