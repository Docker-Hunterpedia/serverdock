import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { IDLE_CPU, IDLE_RAM_MB } from '../src/config';
import { leadingInteger, rowA } from '../src/lib/benchmarks';
import { expect, test } from './fixtures';

// Extra per-page specs run on desktop and phone only (plan 0014, footprint rule 3); axe and structure.spec.ts
// already run Home and Features in every project.
const EXTRA = ['desktop', 'phone', 'phone-320'];
const status = JSON.parse(readFileSync(resolve(process.cwd(), 'src/data/status.json'), 'utf8')) as { early_usable: string; release: null | { version: string; date: string }; milestones: { id: string; title: string; state: string }[] };
const stages = JSON.parse(readFileSync(resolve(process.cwd(), 'src/data/stages.json'), 'utf8')) as { label: string }[];
const early = status.milestones.find((m) => m.id === status.early_usable)!;
// Done, Built (not closed) and Next, by state; a column with no milestone is left out (src/lib/status.ts).
const COLUMNS = [['done', 'Done'], ['built', 'Built, not closed'], ['next', 'Next']] as const;
const columns = COLUMNS.map(([state, title]) => [title, status.milestones.filter((m) => m.state === state)] as const).filter(([, items]) => items.length > 0);
const H2 = ['From a push to a live app, on one small server.', 'Everything a small team needs. Nothing it has to babysit.', 'See it before you install it', 'Open source. Yours to run.'];
const nbsp = ' ';
const FEATURES = ['Small footprint', 'Automatic HTTPS', 'One-click rollback', 'Databases and backups', 'Git push to deploy', 'Opt-in auto-updates', 'ShieldDock', 'Logs and usage', 'The Docker page', 'Passkeys and 2FA', "Alerts that don't nag", 'Every action audited'];

test.describe('Home', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('the h1 is the approved headline and stays large', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('h1')).toHaveText('Your own PaaS, on the server you already pay for.');
		const size = await page.locator('h1').evaluate((el) => parseFloat(getComputedStyle(el).fontSize));
		expect(size, 'the h1 stays larger than body text').toBeGreaterThanOrEqual(28);
	});

	test('order: pill, h1, lead, CTAs, install command, the Overview screenshot; then the four section headings and the footer from top to bottom', async ({ page }) => {
		await page.goto('/');
		const dom = await page.evaluate(() => {
			const els = ['.pill-status', 'h1', '.lead', '.cta', '.hm-install', '.hm-shot img'].map((s) => document.querySelector(s)!);
			return els.slice(1).map((e, i) => !!(els[i].compareDocumentPosition(e) & Node.DOCUMENT_POSITION_FOLLOWING));
		});
		expect(dom).toEqual([true, true, true, true, true]);
		const tops = await page.evaluate((H) => {
			const y = (s: string) => document.querySelector(s)!.getBoundingClientRect().top;
			const h2 = (t: string) => [...document.querySelectorAll('h2')].find((h) => h.textContent === t)!.getBoundingClientRect().top;
			return [y('.hm-shot img'), ...H.map(h2), y('footer')];
		}, H2);
		for (let i = 1; i < tops.length; i++) expect(tops[i], `block ${i} comes after block ${i - 1}`).toBeGreaterThan(tops[i - 1]);
	});

	test('the hero says the release state, names the idle RAM from the data, and links the install page and the docs', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.lead')).toContainText(`idles at about ${IDLE_RAM_MB}${nbsp}MB in our CI benchmark`);
		await expect(page.locator('.pill-status')).toHaveText(`${status.release ? `v${status.release.version}` : 'Pre-release'} · open source · AGPL-3.0`);
		await expect(page.locator('.hm-hero .cta a')).toHaveText(['Install on your server', 'Read the docs']);
		await expect(page.locator('.hm-hero .cta a').first()).toHaveAttribute('href', '/install/');
		if (status.release) await expect(page.locator('.hm-note')).toContainText(`It installs v${status.release.version}, the latest signed release.`);
		else {
			await expect(page.locator('.hm-note')).toContainText(`No release is published yet`);
			await expect(page.locator('.hm-note')).toContainText(`milestone ${early.id}: ${early.title}`);
		}
	});

	test('the install command is the one in docs/install.md, as selectable text, and the site has no script', async ({ page }) => {
		await page.goto('/');
		const doc = readFileSync(resolve(process.cwd(), '../docs/install.md'), 'utf8');
		const cmd = (await page.locator('.hm-cmd code').textContent())!;
		expect(doc, 'the command is the documented one').toContain(cmd);
		expect(cmd).toMatch(/^curl -fsSL --proto '=https' https:\/\/github\.com\/[^/]+\/[^/]+\/releases\/latest\/download\/install\.sh \| sudo sh$/);
		await expect(page.locator('.hm-cmd')).toHaveAttribute('tabindex', '0');
		expect(await page.locator('.hm-cmd code').evaluate((el) => getComputedStyle(el).userSelect)).toBe('all');
		expect(await page.locator('script').count()).toBe(0);
		expect(await page.locator('main button').count(), 'a Copy button needs script, which the CSP forbids').toBe(0);
	});

	test('How it works is one labelled flow of one server (boxes, not a picture), stacked on narrow screens, and Features has twelve cards', async ({ page, viewport }) => {
		await page.goto('/');
		await expect(page.locator('h2#how')).toHaveText('From a push to a live app, on one small server.');
		const flow = page.locator('.flow');
		await expect(flow).toHaveAttribute('role', 'group');
		expect(await flow.getAttribute('aria-label')).toContain('A git push or a Docker image goes to ServerDock');
		await expect(flow.locator('.fl-src li')).toHaveText(['git push', 'Docker image']);
		await expect(flow.locator('.fl-server')).toHaveCount(1);
		await expect(flow.locator('.fl-server li b')).toHaveText(['web', 'api', 'db']);
		await expect(flow.locator('.fl-server p')).toHaveText('your-server · 1 GB VPS');
		const wide = (viewport?.width ?? 1280) >= 704;
		const m = await flow.evaluate((el) => ({ cols: new Set([...el.children].filter((c) => c.getBoundingClientRect().width > 0).map((c) => Math.round(c.getBoundingClientRect().left))).size, conn: getComputedStyle(el.querySelector('.fl-conn')!).display }));
		expect(m.cols).toBe(wide ? 5 : 1);
		expect(m.conn).toBe(wide ? 'block' : 'none');
		const list = page.locator('ul.hm-grid[role=list]');
		await expect(list.locator('> li')).toHaveCount(12);
		await expect(list.locator('h3')).toHaveText(FEATURES);
	});

	test('the hero shows the Overview with a demo caption, and the strip has five lazy screenshots', async ({ page }) => {
		await page.goto('/');
		await expect(page.locator('.hm-shot figure.screen')).toHaveCount(1);
		await expect(page.locator('.hm-shot figcaption')).toContainText('Demo data: the states are staged with seeded rows and mocked API responses.');
		await expect(page.locator('.hm-strip figure.screen')).toHaveCount(5);
		await expect(page.locator('.hm-shot .frame--window')).toHaveCount(1);
		await expect(page.locator('.hm-strip figcaption').filter({ hasText: 'Light theme.' })).toHaveCount(1);
		const imgs = await page.$$eval('main img', (is) => is.map((i) => ({ eager: i.getAttribute('loading') !== 'lazy', hero: !!i.closest('.hm-shot'), alt: i.getAttribute('alt') ?? '' })));
		expect(imgs.filter((i) => i.eager)).toEqual([expect.objectContaining({ eager: true, hero: true })]);
		for (const i of imgs) expect(i.alt.length, 'every screenshot has alt text').toBeGreaterThan(20);
	});

	test('the closing band: Install and Star on GitHub', async ({ page }) => {
		await page.goto('/');
		const band = page.locator('.hm-open');
		await expect(band.locator('h2')).toHaveText('Open source. Yours to run.');
		await expect(band.locator('.cta a')).toHaveText(['Install ServerDock', 'Star on GitHub']);
		expect(await band.locator('.cta a').nth(1).getAttribute('href')).toMatch(/^https:\/\/github\.com\/[^/]+\/[^/]+$/);
	});

	test('the header: Features, Docs, Security, Roadmap, Changelog and Contact, then a Star on GitHub button with a decorative star and no count', async ({ page }) => {
		await page.goto('/');
		const nav = page.locator('.nav-wide');
		if (await nav.isVisible()) {
			await expect(nav.locator('li:not(:has(.btn-github)) a')).toHaveText(['Install', 'Features', 'Docs', 'Security', 'Philosophy', 'Compare', 'Roadmap', 'Changelog (on GitHub)', 'Contact (on GitHub)']);
			const contact = nav.getByRole('link', { name: 'Contact (on GitHub)' });
			expect(await contact.getAttribute('href')).toMatch(/^https:\/\/github\.com\/[^/]+\/[^/]+\/discussions$/);
			const star = nav.locator('a.btn-github');
			await expect(star).toHaveText('Star on GitHub');
			await expect(star.locator('svg.star')).toHaveAttribute('aria-hidden', 'true');
			expect((await star.boundingBox())!.height).toBeGreaterThanOrEqual(43.5);
		}
		expect(await page.locator('main').innerText()).not.toMatch(/@[a-z0-9-]+\.[a-z]/i);
	});

	test('layout: no sideways overflow, CTAs are 48 px tall, and the grid has one column on a phone and several on a desktop', async ({ page, viewport }) => {
		await page.goto('/');
		const w = viewport?.width ?? 1280;
		const m = await page.evaluate(() => {
			const lefts = (sel: string) => new Set([...document.querySelectorAll(sel)].map((e) => Math.round(e.getBoundingClientRect().left))).size;
			const over = [...document.querySelectorAll('main *')].filter((e) => e.getBoundingClientRect().right > document.documentElement.clientWidth + 1 && !e.closest('.hm-cmd')).length;
			return { gridCols: lefts('.hm-grid > li'), ctaH: Math.min(...[...document.querySelectorAll('.cta a')].map((a) => a.getBoundingClientRect().height)), over };
		});
		if (w >= 1024) expect(m.gridCols).toBeGreaterThanOrEqual(3);
		if (w < 480) expect(m.gridCols).toBe(1);
		expect(m.ctaH).toBeGreaterThanOrEqual(48);
		expect(m.over).toBe(0);
	});

	test('exactly one eager image on Home (the Overview), no style attributes, and no light capture except the labelled one', async ({ page }) => {
		const seen: string[] = [];
		page.on('request', (r) => { if (/\/(screens|wireframes)\//.test(r.url())) seen.push(new URL(r.url()).pathname); });
		await page.goto('/');
		await page.waitForLoadState('load');
		expect(await page.locator('[style]').count()).toBe(0);
		expect(seen.filter((u) => /-light-/.test(u)).every((u) => u.startsWith('/screens/overview-light-')), 'only the Overview figure that says "Light theme." shows a light capture').toBe(true);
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

test('forced colours on Home: frames, the feature grid, the install box, bands and buttons keep borders, dots are border-drawn, focus is an outline', async ({ page }, info) => {
	test.skip(info.project.name !== 'forced-colors', 'forced-colors project only');
	await page.goto('/');
	const m = await page.evaluate(() => {
		const border = (sel: string) => { const s = getComputedStyle(document.querySelector(sel)!); return ['Top', 'Right', 'Bottom', 'Left'].some((d) => parseFloat((s as unknown as Record<string, string>)[`border${d}Width`]) > 0 && (s as unknown as Record<string, string>)[`border${d}Style`] !== 'none'); };
		const dot = (sel: string) => parseFloat(getComputedStyle(document.querySelector(sel)!).borderTopWidth);
		return {
			grid: border('.hm-grid'), install: border('.hm-install'), band: border('.hm-band'), frame: border('.frame'), primary: border('.btn-primary'), secondary: border('.btn-secondary'),
			pillDot: dot('.pill-status .dot-lime'), headerDot: dot('.prerelease :is(.dot-amber, .dot-lime)'),
		};
	});
	expect(m).toMatchObject({ grid: true, install: true, band: true, frame: true, primary: true, secondary: true });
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
