import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { IDLE_CPU, IDLE_RAM_MB } from '../src/config';
import { leadingInteger, rowA } from '../src/lib/benchmarks';
import { expect, test } from './fixtures';

// Extra per-page specs run on desktop and phone only (plan 0014, footprint rule 3); axe and structure.spec.ts
// already run Home and Features in every project.
const EXTRA = ['desktop', 'phone', 'phone-320'];
const status = JSON.parse(readFileSync(resolve(process.cwd(), 'src/data/status.json'), 'utf8')) as { early_usable: string; milestones: { id: string; title: string; state: string }[] };
const stages = JSON.parse(readFileSync(resolve(process.cwd(), 'src/data/stages.json'), 'utf8')) as { label: string }[];
const early = status.milestones.find((m) => m.id === status.early_usable)!;
// Done, Built (not closed) and Next, by state; a column with no milestone is left out (src/lib/status.ts).
const COLUMNS = [['done', 'Done'], ['built', 'Built, not closed'], ['next', 'Next']] as const;
const columns = COLUMNS.map(([state, title]) => [title, status.milestones.filter((m) => m.state === state)] as const).filter(([, items]) => items.length > 0);
const H2 = ['More room for your apps.', 'Built for the moments that usually go wrong.', 'Simple architecture.', 'Shipping carefully.', 'Not ready for your production server yet.'];
const nbsp = ' ';
const CARDS = [
	['Blue-green deploys', 'Traffic moves to the new version only after its health check passes. A failing new version never takes traffic.'],
	['Automatic rollback', 'If the health check fails, the old version keeps serving and the deploy rolls back on its own. You can also roll back to an earlier deploy in one click.'],
	['Survives a crash', `In our tests, ServerDock is killed at ${leadingInteger(rowA('crash-points').value)} stages of blue-green and stop-first deploys, and it comes back to a correct state: finished, rolled back or cleaned up.`],
	['Safe by default', 'Typed Docker API calls, never shell strings. 2FA for dangerous actions, an audit log, and secrets kept out of logs.'],
	['Honest status', "The UI says unknown when it doesn't know, and never reports success before the work is done."],
	['Works anywhere you are', 'Works on a phone, at 200% zoom, with forced colours and with a keyboard only.'],
];

test.describe('Home', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('the h1 takes at most two lines per sentence, and stays large', async ({ page }) => {
		await page.goto('/');
		const h = await page.locator('h1').evaluate((el) => {
			const lh = parseFloat(getComputedStyle(el).lineHeight);
			const lines = [...el.querySelectorAll('.h1-line')].map((l) => Math.round(l.getBoundingClientRect().height / lh));
			return { lines, total: Math.round(el.getBoundingClientRect().height / lh), size: parseFloat(getComputedStyle(el).fontSize) };
		});
		expect(h.lines).toHaveLength(2);
		for (const n of h.lines) expect(n).toBeLessThanOrEqual(2);
		expect(h.total).toBeLessThanOrEqual(4);
		expect(h.size, 'the h1 stays larger than body text').toBeGreaterThanOrEqual(28);
	});

	test('hero order: pill, h1, lead and CTAs, then the hero image in the DOM; then the band, the five section headings and the footer from top to bottom', async ({ page }) => {
		await page.goto('/');
		// The hero is two columns on wide screens, so the image can sit above the CTAs on the page: the reading order is the DOM order.
		const dom = await page.evaluate(() => {
			const els = ['.pill-status', 'h1', '.lead', '.cta', '.hero-fig img'].map((s) => document.querySelector(s)!);
			return els.slice(1).map((e, i) => !!(els[i].compareDocumentPosition(e) & Node.DOCUMENT_POSITION_FOLLOWING));
		});
		expect(dom, 'pill, h1, lead, cta, hero image follow each other in the DOM').toEqual([true, true, true, true]);
		// From the band onward the page is one column of sections, so the vertical order holds.
		const tops = await page.evaluate((H) => {
			const y = (s: string) => document.querySelector(s)!.getBoundingClientRect().top;
			const h2 = (t: string) => [...document.querySelectorAll('h2')].find((h) => h.textContent === t)!.getBoundingClientRect().top;
			// The band sits inside the first section, under its heading.
			return [Math.max(y('.cta'), y('.hero-fig img')), h2(H[0]), y('.band'), ...H.slice(1).map(h2), y('footer')];
		}, H2);
		expect(tops).toHaveLength(1 + H2.length + 1 + 1);
		for (let i = 1; i < tops.length; i++) expect(tops[i], `block ${i} comes after block ${i - 1}`).toBeGreaterThan(tops[i - 1]);
	});

	test('the lead names the idle RAM from the data and does not say "fits"', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.lead')).toContainText(`idles at about ${IDLE_RAM_MB}${nbsp}MB in our CI benchmark and is built to run on a 1${nbsp}GB VPS next to your apps`);
		expect(await page.locator('main').innerText()).not.toMatch(/\bfits on a 1/);
		await expect(page.locator('.pill-status')).toHaveText('Pre-release: not ready for production yet');
		await expect(page.locator('.cta a')).toHaveText(['Explore on GitHub (on GitHub)', 'Read the docs']);
		// The facts under the CTAs repeat the same figure: all derived from the one source.
		await expect(page.locator('.hero-facts')).toContainText(`${IDLE_RAM_MB}${nbsp}MB`);
	});

	test('the number band: a list of four, figure first, each equal to its derived value', async ({ page }) => {
		await page.goto('/');
		const band = page.locator('ul.band[role=list]');
		await expect(band.locator('> li')).toHaveCount(4);
		const figures = await band.locator('li strong.stat').allTextContents();
		expect(figures).toEqual([`${IDLE_RAM_MB}${nbsp}MB`, IDLE_CPU, String(leadingInteger(rowA('zero-downtime').value)), String(leadingInteger(rowA('crash-points').value))]);
		for (const li of await band.locator('> li').all()) {
			await expect(li.locator('p > strong.stat + span')).toHaveCount(1);
			expect(await li.locator('a, button, [tabindex]').count(), 'nothing in the band is focusable').toBe(0);
		}
		await expect(band.locator('li').nth(2)).toContainText('blue-green');
		await expect(band.locator('li').nth(2)).toContainText('3 of 3 runs');
		await expect(band.locator('li').nth(3)).toContainText('blue-green and stop-first');
		const src = page.locator('.band-source');
		expect(await src.locator('time').count()).toBeGreaterThanOrEqual(2);
		await expect(src).toContainText('Idle figures: our CI benchmark');
		await expect(src).toContainText('Blue-green deploys under load: our integration test rig');
		await expect(src).toContainText('Crash points: our kill -9 test suite, 3 runs');
		await expect(src.locator('a')).toHaveAttribute('href', '/benchmarks/#table-a');
	});

	test('six feature cards in a list: the texts equal the plan, six unique Evidence links', async ({ page }) => {
		await page.goto('/');
		const list = page.locator('ul.features[role=list]');
		await expect(list.locator('> li')).toHaveCount(6);
		await expect(list.locator('h3')).toHaveCount(6);
		for (let i = 0; i < CARDS.length; i++) {
			await expect(list.locator('> li').nth(i).locator('h3')).toHaveText(CARDS[i][0]);
			await expect(list.locator('> li').nth(i).locator('p')).toHaveText(CARDS[i][1]);
		}
		const names = await list.locator('a.evidence').evaluateAll((as) => as.map((a) => a.textContent!.replace(/\s+/g, ' ').trim()));
		expect(new Set(names).size).toBe(6);
		for (const n of names) expect(n).toMatch(/^Evidence for .+: .+/);
		await expect(page.locator('section[aria-labelledby="details"] .section-lead')).toHaveText('Everything here works today, and each card links to its source.');
	});

	test('the Evidence arrow sits right after the last word, wrapped or not, and the link stays 44 px', async ({ page }) => {
		await page.goto('/');
		const res = await page.locator('ul.features a.evidence').evaluateAll((as) =>
			as.map((a) => {
				const label = a.querySelector('span')!;
				const ext = a.querySelector('.ext');
				if (!ext) return null;
				const range = document.createRange();
				range.selectNodeContents(label);
				const lines = [...range.getClientRects()].filter((r) => r.width > 0);
				const last = lines[lines.length - 1];
				const e = ext.getBoundingClientRect();
				const link = a.getBoundingClientRect();
				return { gap: e.left - last.right, midOffset: Math.abs((e.top + e.bottom) / 2 - (last.top + last.bottom) / 2), lastBottom: last.bottom, extBottom: e.bottom, height: link.height, lines: lines.length };
			}),
		);
		for (const a of await page.locator('ul.features a.evidence:has(.ext)').all()) {
			await expect(a).toHaveAccessibleName(/^Evidence for .+ \(on GitHub\)$/);
			expect(await a.evaluate((el) => el.textContent)).not.toContain('\u2060');
		}
		const ext = res.filter((r) => r !== null);
		expect(ext.length).toBeGreaterThan(0);
		for (const r of ext) {
			expect(r.gap, 'arrow is next to the last word').toBeGreaterThanOrEqual(-1);
			expect(r.gap, 'arrow is next to the last word').toBeLessThanOrEqual(24);
			expect(r.midOffset, 'arrow is on the last line').toBeLessThanOrEqual(12);
			expect(r.height).toBeGreaterThanOrEqual(43.5);
		}
	});

	test('the roadmap cards match status.json: Done, Built (not closed) and Next are the milestone states, and an empty column is left out', async ({ page }) => {
		await page.goto('/');
		const cards = page.locator('ol.road > li');
		await expect(cards).toHaveCount(columns.length);
		const want = columns;
		for (let i = 0; i < want.length; i++) {
			const [title, items] = want[i];
			await expect(cards.nth(i).locator('h3')).toContainText(title);
			await expect(cards.nth(i).locator('h3 .road-count')).toHaveText(String(items.length));
			await expect(cards.nth(i).locator('h3 .road-count')).toHaveAttribute('aria-hidden', 'true');
			await expect(cards.nth(i).locator('h3 .sr-only')).toHaveText(`, ${items.length} ${items.length === 1 ? 'milestone' : 'milestones'}`);
			const got = await cards.nth(i).locator('ol.milestones > li').evaluateAll((lis) => lis.map((l) => l.textContent!.replace(/\s+/g, ' ').trim()));
			expect(got, title).toEqual(items.map((m) => `${m.id} ${m.title}${m.id === status.early_usable ? ' (the early usable version)' : ''}`));
			expect(await cards.nth(i).locator('ol.milestones li b').allTextContents()).toEqual(items.map((m) => m.id));
		}
		expect(want.reduce((n, [, items]) => n + items.length, 0), 'every milestone is on exactly one card').toBe(status.milestones.length);
		await expect(page.locator('a.link-strong[href="/roadmap/"]')).toHaveText('See the full roadmap');
		await expect(page.locator('section[aria-labelledby="shipping"] .section-lead')).toContainText(`milestone ${early.id}: ${early.title}`);
	});

	test('the architecture figure lists the stage labels from stages.json in order', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('figure.term ol li')).toHaveText(stages.map((s) => s.label));
		await expect(page.locator('figure.term')).toHaveAccessibleName('What a blue-green deploy does, in order');
	});

	test('the hero figure has no full-size link; every other Screen figure keeps its link', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.hero-fig figure.screen')).toHaveCount(1);
		await expect(page.locator('.hero-fig .screen-full')).toHaveCount(0);
		await expect(page.locator('.hero-fig a')).toHaveCount(0);
		// A Screen without fullLink={false} still offers the full-size file (Features has six).
		await page.goto('/features/');
		const figs = page.locator('figure.screen:not(.screen--phone)');
		const n = await figs.count();
		expect(n).toBeGreaterThan(0);
		await expect(page.locator('figure.screen:not(.screen--phone) .screen-full a')).toHaveCount(n);
	});

	test('the pre-release band names the early-usable milestone from status.json and links to GitHub and contributing', async ({ page }) => {
		await page.goto('/');
		const band = page.locator('.prerelease-band');
		await expect(band.locator('h2')).toHaveText('Not ready for your production server yet.');
		await expect(band.locator('.text > p')).toHaveText(`No release is published yet, so there is nothing to install. The first usable release comes with milestone ${early.id}: ${early.title}. Follow along on GitHub until then.`);
		const gh = band.locator('a.btn-primary');
		await expect(gh).toHaveAccessibleName('Follow on GitHub (on GitHub)');
		expect(await gh.getAttribute('href')).toMatch(/^https:\/\/github\.com\/[^/]+\/[^/]+$/);
		await expect(band.locator('a[href="/contributing/"]')).toHaveText('Build from source (contributors only)');
	});

	test('the old pieces are gone, and the hero caption says the screenshot is demo data', async ({ page }) => {
		await page.goto('/');
		for (const sel of ['.chips', '.meter', '.stages', '.callout', 'figure.wireframe', '.preview-badge']) expect(await page.locator(sel).count(), sel).toBe(0);
		await expect(page.locator('figure.screen').first().locator('figcaption')).toContainText('Demo data: the states are staged with seeded rows and mocked API responses.');
		const text = await page.locator('main').innerText();
		expect(text).not.toContain('what to do next');
		expect(text).not.toContain('One screen for every service');
		expect(text).not.toContain('Design preview');
	});

	test('layout at every width: band, cards, CTAs and no overflow', async ({ page, viewport }) => {
		await page.goto('/');
		const w = viewport?.width ?? 1280;
		const m = await page.evaluate(() => {
			const lefts = (sel: string) => new Set([...document.querySelectorAll(sel)].map((e) => Math.round(e.getBoundingClientRect().left))).size;
			const tops = (sel: string) => new Set([...document.querySelectorAll(sel)].map((e) => Math.round(e.getBoundingClientRect().top))).size;
			const cta = [...document.querySelectorAll('.cta a')].map((a) => a.getBoundingClientRect());
			const over = [...document.querySelectorAll('main *')].filter((e) => e.getBoundingClientRect().right > document.documentElement.clientWidth + 1 && !e.closest('.table-region, pre')).length;
			return { bandCols: lefts('.band > li'), bandRows: tops('.band > li'), cardCols: lefts('.features > li'), ctaStacked: cta[1].top > cta[0].bottom - 1, ctaH: Math.min(...cta.map((r) => r.height)), over };
		});
		if (w >= 1024) expect([m.bandCols, m.bandRows, m.cardCols]).toEqual([4, 1, 3]);
		if (w < 480) expect([m.bandCols, m.bandRows, m.cardCols, m.ctaStacked]).toEqual([1, 4, 1, true]);
		expect(m.ctaH).toBeGreaterThanOrEqual(48);
		expect(m.over).toBe(0);
	});

	test('exactly one eager image on Home (the hero), no style attributes, and no light file is fetched', async ({ page }) => {
		const seen: string[] = [];
		page.on('request', (r) => { if (/\/(screens|wireframes)\//.test(r.url())) seen.push(new URL(r.url()).pathname); });
		await page.goto('/');
		await page.waitForLoadState('load');
		const imgs = await page.$$eval('main img', (is) => is.map((i) => ({ eager: i.getAttribute('loading') !== 'lazy', hero: !!i.closest('.hero-fig'), priority: i.getAttribute('fetchpriority') })));
		expect(imgs.filter((i) => i.eager)).toEqual([{ eager: true, hero: true, priority: 'high' }]);
		expect(imgs.filter((i) => !i.eager && !i.hero), 'any other image is lazy').toEqual([]);
		expect(await page.locator('[style]').count()).toBe(0);
		expect(seen.filter((u) => /-light-/.test(u)), 'the light capture is for print only').toEqual([]);
	});
});

test('the h1 is larger than the h2, and the h2 larger than the h3, at every width', async ({ page }, info) => {
	test.skip(!['desktop', 'phone-320', 'zoom-400'].includes(info.project.name), 'desktop, 320 px and 400% zoom');
	for (const path of ['/', '/features/']) {
		await page.goto(path);
		const size = (sel: string) => page.locator(sel).first().evaluate((el) => parseFloat(getComputedStyle(el).fontSize));
		expect(await size('h1'), path).toBeGreaterThan(await size('h2'));
		expect(await size('h2'), path).toBeGreaterThan(await size('h3'));
	}
});

test('the Home h1 sentences take at most two lines at 400% zoom', async ({ page }, info) => {
	test.skip(info.project.name !== 'zoom-400', '400% zoom only');
	await page.goto('/');
	const h = await page.locator('h1').evaluate((el) => {
		const lh = parseFloat(getComputedStyle(el).lineHeight);
		return { lines: [...el.querySelectorAll('.h1-line')].map((l) => Math.round(l.getBoundingClientRect().height / lh)), size: parseFloat(getComputedStyle(el).fontSize) };
	});
	for (const n of h.lines) expect(n).toBeLessThanOrEqual(2);
	expect(h.size).toBeGreaterThanOrEqual(28);
});

test.describe('Features', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('works today, then Planned items with a text tag and no tick', async ({ page }) => {
		await page.goto('/features/');
		await expect(page.getByRole('heading', { name: 'Works today (M1 to M3b)' })).toBeVisible();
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

	test('the stage list sits beside the deploy-live figure: 8 stages, hidden step words, named by its caption', async ({ page }) => {
		await page.goto('/features/');
		await expect(page.locator('.stages li')).toHaveCount(8);
		await expect(page.locator('.stages li').first().locator('.sr-only')).toHaveText('step 1: ');
		await expect(page.locator('.stages-figure')).toHaveAccessibleName('Example of a blue-green deploy in ServerDock, not a live deploy');
		await expect(page.locator('.stages-figure figcaption')).toHaveText('Example of a blue-green deploy in ServerDock, not a live deploy');
		await expect(page.locator('main')).toContainText('Traffic switches only after the new version passes its health check');
		const stagesBeforeImage = await page.evaluate(() => {
			const s = document.querySelector('.stages')!.getBoundingClientRect();
			const row = document.querySelector('.stages')!.closest('.feature-row')!;
			const img = row.querySelector('img')!.getBoundingClientRect();
			return img.left > s.left + 1 ? s.right <= img.left + 1 : s.bottom <= img.top + 1;
		});
		expect(stagesBeforeImage).toBe(true);
	});

	test('"Built with AI" has the pipeline and the GitHub links, and "What\'s next" starts with M4a', async ({ page }) => {
		await page.goto('/features/');
		await expect(page.getByRole('heading', { name: 'Built with AI, led by a human' })).toBeVisible();
		await expect(page.locator('ol.pipeline li')).toHaveCount(8);
		await expect(page.locator('.gh-links a')).toHaveCount(2);
		await expect(page.locator('section[aria-labelledby="next-title"] ol.milestones li').first()).toContainText('M4a');
		await expect(page.locator('section[aria-labelledby="next-title"] a.link-strong[href="/roadmap/#status"]')).toHaveCount(1);
	});
});

test('Home and Features have no style attributes in their HTML', ({}, info) => {
	test.skip(info.project.name !== 'desktop', 'one project is enough: this reads files');
	for (const f of ['index.html', 'features/index.html']) {
		const html = readFileSync(resolve(process.cwd(), 'dist-test', f), 'utf8');
		expect(/\sstyle\s*=/i.test(html), f).toBe(false);
	}
});

test('forced colours on Home: frames, band items, cards, roadmap cards, the stage figure and buttons keep borders, dots are border-drawn, focus is an outline', async ({ page }, info) => {
	test.skip(info.project.name !== 'forced-colors', 'forced-colors project only');
	await page.goto('/');
	const m = await page.evaluate(() => {
		const border = (sel: string) => { const s = getComputedStyle(document.querySelector(sel)!); return ['Top', 'Right', 'Bottom', 'Left'].some((d) => parseFloat((s as unknown as Record<string, string>)[`border${d}Width`]) > 0 && (s as unknown as Record<string, string>)[`border${d}Style`] !== 'none'); };
		const dot = (sel: string) => parseFloat(getComputedStyle(document.querySelector(sel)!).borderTopWidth);
		return {
			band: border('.band > li'), card: border('.features > li'), road: border('.road-card'), term: border('figure.term'), frame: border('.frame'), primary: border('.btn-primary'), secondary: border('.btn-secondary'), band2: border('.prerelease-band'),
			pillDot: dot('.pill-status .dot-amber'), headerDot: dot('.prerelease .dot-amber'),
		};
	});
	expect(m).toMatchObject({ band: true, card: true, road: true, term: true, frame: true, primary: true, secondary: true, band2: true });
	expect(m.pillDot).toBeGreaterThan(0);
	expect(m.headerDot).toBeGreaterThan(0);
	await page.locator('.btn-primary').first().focus();
	const f = await page.locator('.btn-primary').first().evaluate((el) => { const s = getComputedStyle(el); return { style: s.outlineStyle, width: parseFloat(s.outlineWidth), shadow: s.boxShadow }; });
	expect(f.style).not.toBe('none');
	expect(f.width).toBeGreaterThanOrEqual(2);
	expect(f.shadow, 'the focus ring is an outline, never a box-shadow').toBe('none');
	// Forced colours must not be overridden: the link colour is a system colour, not the author's --muted (#A6B0BC).
	// Chromium keeps the author value in the computed -webkit-text-fill-color while it paints the forced colour (checked by
	// screenshot), so that property cannot be compared with `color`; contrast.test.mjs checks that no stylesheet sets it.
	const nav = await page.locator('.nav-wide a').first().evaluate((el) => getComputedStyle(el).color);
	expect(nav).not.toBe('rgb(166, 176, 188)');
	expect(await page.locator('.nav-wide a[aria-current="page"]').count()).toBe(0);
});
