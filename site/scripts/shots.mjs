// The design-review shots (plan 0014 R4-12). Local use only: not part of `npm test` or CI.
//
//   npm run build:test && node scripts/serve.mjs dist-test 4322 &
//   npm run shots -- http://127.0.0.1:4322 /tmp/shots
//
// Writes full-page PNGs of Home, Features, Benchmarks, Roadmap and /docs/architecture/ at 1440 x 900, 820 x 1180 and
// 390 x 844, plus the accessibility shots of Home: 320 px, 200% zoom (640 x 400 at scale 2), forced colours, and
// keyboard focus on the GitHub button, a primary CTA, a card's Evidence link and the band's source link.
// Push the folder to a throwaway branch design-shots/pr-<N>; never commit it to main.
import { mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { chromium } from '@playwright/test';

const [base, out] = process.argv.slice(2);
if (!base || !out || !/^https?:\/\/(127\.0\.0\.1|localhost)(:\d+)?$/.test(base)) {
	console.error('usage: shots.mjs http://127.0.0.1:<port> <out-dir>   (a local server only)');
	process.exit(2);
}
mkdirSync(out, { recursive: true });
const PAGES = ['/', '/features/', '/benchmarks/', '/roadmap/', '/docs/architecture/'];
const WIDTHS = [['1440', 1440, 900], ['820', 820, 1180], ['390', 390, 844]];
const slug = (p) => (p === '/' ? 'home' : p.replace(/^\/|\/$/g, '').replace(/\//g, '-'));

async function open(ctx, path) {
	const page = await ctx.newPage();
	await page.goto(base + path);
	await page.evaluate(() => document.querySelectorAll('img').forEach((i) => { i.loading = 'eager'; })); // full-page shots show every image
	await page.waitForLoadState('load');
	// Scroll to the bottom and back so every image is requested, then decode them all before the shot.
	await page.evaluate(async () => {
		const step = Math.max(200, window.innerHeight / 2);
		for (let y = 0; y < document.documentElement.scrollHeight; y += step) {
			window.scrollTo(0, y);
			await new Promise((r) => setTimeout(r, 60));
		}
		window.scrollTo(0, document.documentElement.scrollHeight);
		await new Promise((r) => setTimeout(r, 200));
		window.scrollTo(0, 0);
	});
	await page.waitForFunction(() => [...document.images].every((i) => i.complete && i.naturalWidth > 0), null, { timeout: 15000 });
	await page.evaluate(() => Promise.all([...document.images].map((i) => i.decode().catch(() => {}))));
	await page.waitForTimeout(300);
	return page;
}

const browser = await chromium.launch();
try {
	for (const [name, width, height] of WIDTHS) {
		const ctx = await browser.newContext({ viewport: { width, height } });
		for (const path of PAGES) {
			const page = await open(ctx, path);
			await page.screenshot({ path: join(out, `${slug(path)}-${name}.png`), fullPage: true });
			await page.close();
		}
		await ctx.close();
	}
	const a11y = [
		['home-320', { viewport: { width: 320, height: 568 } }],
		['home-zoom200', { viewport: { width: 640, height: 400 }, deviceScaleFactor: 2 }],
		['home-forced-colors', { viewport: { width: 1280, height: 800 }, forcedColors: 'active' }],
	];
	for (const [name, opts] of a11y) {
		const ctx = await browser.newContext(opts);
		const page = await open(ctx, '/');
		await page.screenshot({ path: join(out, `${name}.png`), fullPage: true });
		await ctx.close();
	}
	const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 } });
	const page = await open(ctx, '/');
	for (const [name, sel] of [['focus-github', '.nav-wide .btn-github'], ['focus-cta', '.btn-primary'], ['focus-evidence', '.features a.evidence'], ['focus-band-source', '.band-source a']]) {
		const el = page.locator(sel).first();
		await el.scrollIntoViewIfNeeded();
		await el.focus();
		await page.screenshot({ path: join(out, `home-${name}.png`) });
	}
	await ctx.close();
} finally {
	await browser.close();
}
console.log(`shots written to ${out}`);
