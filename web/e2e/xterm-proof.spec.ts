import { mkdtempSync, readdirSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { extname, join } from 'node:path';
import { gzipSync } from 'node:zlib';
import type { Page } from '@playwright/test';
import { build } from 'vite';
import { xtermWithoutInlineStyle } from '../vite-xterm-csp.ts';
import { expect, test } from './fixtures';

// Plan 0047 A1: xterm.js 6.0.0 works under the panel's own Content-Security-Policy, taken from the test server and
// put on a proof page with its own build (e2e/xterm-proof/). Runs on desktop, Firefox and WebKit only
// (playwright.config.ts). Every test also fails on a CSP violation (fixtures.ts).

const TYPES: Record<string, string> = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css' };
const FIXTURE = new URL('./xterm-proof', import.meta.url).pathname;
const CHUNK_LIMIT = 90_000; // gzip bytes, plan 0047

let patched: string;
let unpatched: string;

async function buildProof(rewrite: boolean) {
	const outDir = mkdtempSync(join(tmpdir(), 'sd-xterm-proof-'));
	await build({
		configFile: false,
		root: FIXTURE,
		base: '/xterm-proof/',
		logLevel: 'error',
		plugins: rewrite ? [xtermWithoutInlineStyle()] : [],
		build: { outDir, emptyOutDir: true }
	});
	return outDir;
}

test.beforeAll(async () => {
	patched = await buildProof(true);
	unpatched = await buildProof(false);
});
test.afterAll(() => {
	for (const dir of [patched, unpatched]) if (dir) rmSync(dir, { recursive: true, force: true });
});

declare global {
	// eslint-disable-next-line no-var
	var openTerminal: import('./xterm-proof/main').Proof;
	var t: Awaited<ReturnType<import('./xterm-proof/main').Proof>>;
	var violations: string[];
}

/** Opens the proof page under the CSP header the server sends with `/`. */
async function proofPage(page: Page, dir: string) {
	const csp = (await page.request.get('/')).headers()['content-security-policy'];
	expect(csp).toMatch(/style-src 'self' 'sha256-[A-Za-z0-9+/=]+';/); // the status page preview's sheet
	expect(csp).not.toContain('unsafe');
	await page.addInitScript(() => {
		window.violations = [];
		addEventListener('securitypolicyviolation', (e) => window.violations.push(e.violatedDirective));
	});
	await page.route('**/xterm-proof/**', (route) => {
		const path = new URL(route.request().url()).pathname.slice('/xterm-proof/'.length) || 'index.html';
		return route.fulfill({
			body: readFileSync(join(dir, path)),
			headers: { 'content-type': TYPES[extname(path)], 'content-security-policy': csp, 'x-content-type-options': 'nosniff' }
		});
	});
	await page.goto('/xterm-proof/');
	await page.waitForFunction(() => typeof window.openTerminal === 'function');
}

const THEME = { background: '#000000', foreground: '#ffffff', red: '#ff5555', blue: '#0000aa', selectionBackground: '#3355ff' };

// One letter per kind of colour, each followed by a plain space so that it gets a span of its own.
const CELLS =
	[
		['31', 'A'], // 16 colours, foreground
		['44', 'B'], // 16 colours, background
		['38;5;208', 'C'], // 256 colours, foreground
		['48;5;100', 'D'], // 256 colours, background
		['38;2;12;200;150', 'E'], // 24 bit, foreground
		['48;2;18;52;86', 'F'], // 24 bit, background
		['38;2;40;40;40', 'G'] // dark on black: minimumContrastRatio has to lighten it
	]
		.map(([sgr, letter]) => `\x1b[${sgr}m${letter}\x1b[0m `)
		.join('') + '\r\n';

const cell = (page: Page, letter: string) =>
	page.locator('.xterm-rows span').filter({ hasText: new RegExp(`^${letter}$`) }).first();

/** Relative luminance (WCAG) of an `rgb()` string, against black. */
function contrastOnBlack(rgb: string) {
	const [r, g, b] = rgb.match(/\d+/g)!.map((v) => {
		const c = Number(v) / 255;
		return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
	});
	return (0.2126 * r + 0.7152 * g + 0.0722 * b + 0.05) / 0.05;
}

async function openWithCells(page: Page, minimumContrastRatio = 4.5) {
	await page.evaluate(
		async ([theme, ratio, text]) => {
			window.t = await window.openTerminal({ theme, minimumContrastRatio: ratio, scrollback: 500 });
			await window.t.write(text);
		},
		[THEME, minimumContrastRatio, CELLS] as const
	);
}

test.describe('xterm.js under the panel CSP', () => {
	test('the terminal is one chunk of at most 90 KB gzip', () => {
		const assets = join(patched, 'assets');
		const chunks = readdirSync(assets).filter((f) => f.endsWith('.js') && readFileSync(join(assets, f), 'utf8').includes('xterm-helper-textarea'));
		expect(chunks).toHaveLength(1);
		const size = gzipSync(readFileSync(join(assets, chunks[0])), { level: 9 }).length;
		test.info().annotations.push({ type: 'gzip', description: `terminal chunk ${size} B` });
		console.log(`terminal chunk: ${size} B gzip`);
		expect(size).toBeLessThanOrEqual(CHUNK_LIMIT);
	});

	test('16, 256 and 24-bit colours, the contrast correction and a theme change', async ({ page }) => {
		await proofPage(page, patched);
		await openWithCells(page);
		await expect(cell(page, 'A')).toHaveCSS('color', 'rgb(255, 85, 85)');
		await expect(cell(page, 'B')).toHaveCSS('background-color', 'rgb(0, 0, 170)');
		await expect(cell(page, 'C')).toHaveCSS('color', 'rgb(255, 135, 0)');
		await expect(cell(page, 'D')).toHaveCSS('background-color', 'rgb(135, 135, 0)');
		await expect(cell(page, 'E')).toHaveCSS('color', 'rgb(12, 200, 150)');
		await expect(cell(page, 'F')).toHaveCSS('background-color', 'rgb(18, 52, 86)');
		const corrected = await cell(page, 'G').evaluate((el) => getComputedStyle(el).color);
		expect(corrected).not.toBe('rgb(40, 40, 40)');
		expect(contrastOnBlack(corrected)).toBeGreaterThanOrEqual(4.5);
		// The dimensions sheet (cell sizes) applies too.
		await expect(cell(page, 'A')).toHaveCSS('display', 'inline-block');

		await page.evaluate(async (theme) => {
			window.t.term.options.theme = { ...theme, red: '#00ff00' };
		}, THEME);
		await expect(cell(page, 'A')).toHaveCSS('color', 'rgb(0, 255, 0)');
		expect(await page.evaluate(() => window.violations)).toEqual([]);
	});

	test('without a minimum ratio the dark cell keeps its colour (the correction above is real)', async ({ page }) => {
		await proofPage(page, patched);
		await openWithCells(page, 1);
		await expect(cell(page, 'G')).toHaveCSS('color', 'rgb(40, 40, 40)');
	});

	test('resize, scrolling with wheel and scroll bar, and selection', async ({ page }) => {
		await proofPage(page, patched);
		await openWithCells(page);
		const size = () => page.evaluate(() => ({ cols: window.t.term.cols, rows: window.t.term.rows }));
		const wide = await size();
		await page.evaluate(() => window.t.resize(320));
		const narrow = await size();
		expect(narrow.cols).toBeLessThan(wide.cols);
		await expect(page.locator('.xterm-rows > div')).toHaveCount(narrow.rows);
		const screen = page.locator('.xterm-screen');
		expect((await screen.boundingBox())!.width).toBeLessThanOrEqual(320);
		await page.evaluate(() => window.t.resize(640));
		expect((await size()).cols).toBe(wide.cols);

		// Selection: drag over the first row.
		const row = (await page.locator('.xterm-rows > div').first().boundingBox())!;
		await page.mouse.move(row.x + 1, row.y + row.height / 2);
		await page.mouse.down();
		await page.mouse.move(row.x + row.width / 2, row.y + row.height / 2, { steps: 5 });
		await page.mouse.up();
		expect(await page.evaluate(() => window.t.term.getSelection())).toContain('A B C D E F G');
		await expect(page.locator('.xterm-selection div').first()).not.toHaveCSS('background-color', 'rgba(0, 0, 0, 0)');

		await page.evaluate(() => window.t.write(Array.from({ length: 200 }, (_, i) => `line ${i}`).join('\r\n')));
		const top = () => page.evaluate(() => window.t.term.buffer.active.viewportY);
		const bottom = await top();
		expect(bottom).toBeGreaterThan(0);
		await screen.hover();
		await page.mouse.wheel(0, -600);
		await expect.poll(top).toBeLessThan(bottom);
		const afterWheel = await top();

		// The scroll bar: its slider is coloured by the third sheet and can be dragged to the start.
		const slider = page.locator('.xterm-scrollable-element > .scrollbar.vertical > .slider');
		await expect(slider).not.toHaveCSS('background-color', 'rgba(0, 0, 0, 0)');
		await screen.hover();
		const box = (await slider.boundingBox())!;
		await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
		await page.mouse.down();
		// Up to the window's edge and no further: Firefox does not always report a move outside the window.
		await page.mouse.move(box.x + box.width / 2, 1, { steps: 5 });
		expect(afterWheel).toBeGreaterThan(0);
		await expect.poll(top).toBe(0);
		await page.mouse.up();
		await expect(page.locator('.xterm-rows > div').first()).toContainText('A B C D E F G');
		expect(await page.evaluate(() => window.violations)).toEqual([]);
	});

	test('50 terminals opened and closed leave no style sheet behind', async ({ page }) => {
		await proofPage(page, patched);
		const counts = await page.evaluate(async () => {
			const open: number[] = [];
			for (let i = 0; i < 50; i++) {
				const t = await window.openTerminal();
				await t.write('\x1b[38;2;1;200;3mx\x1b[0m');
				await new Promise(requestAnimationFrame);
				open.push(document.adoptedStyleSheets.length);
				t.close();
			}
			return { open: [...new Set(open)], left: document.adoptedStyleSheets.length };
		});
		expect(counts).toEqual({ open: [3], left: 0 });
		await openWithCells(page);
		await expect(cell(page, 'E')).toHaveCSS('color', 'rgb(12, 200, 150)');
		expect(await page.evaluate(() => window.violations)).toEqual([]);
	});
});

// The control: the same page built without the rewrite is blocked, so the tests above can tell the two apart. It
// takes the plain page (no console or violation check): the violations are what it expects.
test('without the build step the same CSP blocks xterm.js', async ({ browser }) => {
	const context = await browser.newContext({ ignoreHTTPSErrors: true, baseURL: test.info().project.use.baseURL });
	const page = await context.newPage();
	await proofPage(page, unpatched);
	await openWithCells(page);
	await expect.poll(() => page.evaluate(() => window.violations.length)).toBeGreaterThan(0);
	await expect(cell(page, 'E')).not.toHaveCSS('color', 'rgb(12, 200, 150)');
	await context.close();
});
