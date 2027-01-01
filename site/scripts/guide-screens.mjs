// Takes the screenshots of the guides from a running dashboard demo and writes docs/guides/images/.
//
//   node scripts/guide-screens.mjs [base URL] [name ...]        (default http://localhost:5190, all pictures)
//
// The pictures are listed in guide-shots/, one file for each guide. A name also takes every picture that starts with it.
//
// Point it at a demo with example data only: every pixel of these pictures is published. It overwrites
// the files it takes and removes nothing. PW_CHANNEL=chrome uses the Chrome of this computer.
import { mkdirSync, readdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { main, markCards, win } from './guide-shots/_helpers.mjs';
import { stripWebpMetadata } from './webp.mjs';

const args = process.argv.slice(2);
const BASE = (args.find((a) => a.startsWith('http')) ?? 'http://localhost:5190').replace(/\/$/, '');
const only = args.filter((a) => !a.startsWith('http'));
const OUT = fileURLToPath(new URL('../../docs/guides/images/', import.meta.url));
const MAX_WIDTH = 1600;
const MAX_BYTES = 100 * 1024;

/**
 * name (the file), path, what to do first, what to crop to (a list of targets is cropped as one box), the
 * greatest height, and what to highlight: a ring for each, numbered in order when there are several. The
 * text of the guide says what each number is, so a picture is never the only place a step is explained.
 */
const SHOTS = [];
for (const f of readdirSync(new URL('./guide-shots/', import.meta.url)).sort()) {
	if (f.endsWith('.mjs') && !f.startsWith('_')) SHOTS.push(...(await import(`./guide-shots/${f}`)).default);
}
const wanted = SHOTS.filter(([name]) => only.length === 0 || only.some((o) => name === o || name.startsWith(`${o}-`)));

/** PNG -> WebP, at most MAX_WIDTH wide, without metadata, at a quality that keeps it under MAX_BYTES. */
async function encode(page, png) {
	for (const quality of [0.86, 0.78, 0.7, 0.6]) {
		const out = await page.evaluate(
			async ({ src, max, q }) => {
				const bmp = await createImageBitmap(new Blob([Uint8Array.from(atob(src), (c) => c.charCodeAt(0))], { type: 'image/png' }));
				const c = document.createElement('canvas');
				c.width = Math.min(bmp.width, max);
				c.height = Math.round((bmp.height * c.width) / bmp.width);
				const ctx = c.getContext('2d');
				ctx.imageSmoothingQuality = 'high';
				ctx.drawImage(bmp, 0, 0, c.width, c.height);
				return { b64: c.toDataURL('image/webp', q).split(',')[1], width: c.width, height: c.height };
			},
			{ src: png.toString('base64'), max: MAX_WIDTH, q: quality }
		);
		const data = stripWebpMetadata(Buffer.from(out.b64, 'base64'));
		if (data.length <= MAX_BYTES || quality === 0.6) return { ...out, data };
	}
}

/** Draws the highlights over the page, also over an open window, and returns their boxes. */
function ring(boxes) {
	const layer = document.createElement('div');
	layer.popover = 'manual';
	layer.style.cssText = 'position:fixed;inset:0;width:100vw;height:100vh;margin:0;padding:0;border:0;background:none;overflow:visible;pointer-events:none';
	document.body.append(layer);
	layer.showPopover();
	return boxes.map((b, i) => {
		const x = Math.max(b.x - 5, 3);
		const e = document.createElement('div');
		e.style.cssText = `position:absolute;box-sizing:border-box;left:${x}px;top:${b.y - 5}px;width:${b.x + b.width + 5 - x}px;height:${b.height + 10}px;border:2.5px solid #c8f36a;border-radius:10px;box-shadow:0 0 0 2px #09090b`;
		if (boxes.length > 1) {
			const n = document.createElement('b');
			n.textContent = i + 1;
			// Beside a tick box, which it would hide; else on the top edge.
			n.style.cssText = (b.width < 40 ? 'position:absolute;right:100%;margin-right:4px;top:2px;' : 'position:absolute;right:5px;top:-15px;') + 'width:24px;height:24px;border-radius:50%;background:#c8f36a;color:#09090b;font:700 14px/24px Inter,system-ui,sans-serif;text-align:center;box-shadow:0 0 0 2px #09090b';
			e.append(n);
		}
		layer.append(e);
		return { x: x - (b.width < 40 ? 34 : 8), y: b.y - 20, width: b.width + (b.width < 40 ? 56 : 30), height: b.height + 36 };
	});
}

async function take(context, encoder, [name, path, act, targets, maxHeight, marks = []]) {
	const page = await context.newPage();
	try {
		// The sign-in page is only shown to somebody who is signed out.
		if (path === '/login') await page.route('**/api/v1/auth/session', (r) => r.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"unauthorized","message":"Sign in first."}}' }));
		const res = await page.goto(BASE + path, { waitUntil: 'networkidle' });
		if (!res?.ok()) throw new Error(`${BASE + path} answered ${res?.status()}`);
		await page.locator('h1').first().waitFor();
		// A development server's error overlay is not part of the panel.
		await page.addStyleTag({ content: 'vite-error-overlay { display: none !important; }' });
		if (act) await act(page);
		await page.waitForTimeout(900);
		await page.evaluate(() => document.activeElement?.blur?.());
		await page.evaluate(markCards);
		const boxes = [];
		for (const t of targets(page)) {
			await t.waitFor({ timeout: 8000 });
			boxes.push(await t.boundingBox());
		}
		const marked = [];
		for (const m of marks) {
			await m(page).waitFor({ timeout: 8000 });
			marked.push(await m(page).boundingBox());
		}
		if (marked.length > 0) {
			// A ring at the edge is not cut off.
			const rings = await page.evaluate(ring, marked);
			if (targets !== win && targets !== main) boxes.push(...rings);
		}
		const x = Math.max(0, Math.min(...boxes.map((b) => b.x)));
		const y = Math.min(...boxes.map((b) => b.y));
		let height = Math.max(...boxes.map((b) => b.y + b.height)) - y;
		if (targets === main) {
			// main fills the window: end the picture under its last thing instead.
			height = (await page.evaluate(() => Math.max(...[...document.querySelectorAll('main .panel, main table, main li, main p, main button')].map((e) => e.getBoundingClientRect().bottom)))) + 24 - y;
		}
		const png = await page.screenshot({ clip: { x, y, width: Math.max(...boxes.map((b) => b.x + b.width)) - x, height: Math.min(height, maxHeight ?? height) } });
		const out = await encode(encoder, png);
		writeFileSync(join(OUT, `${name}.webp`), out.data);
		console.log(`${name}: ${out.width}x${out.height} ${(out.data.length / 1024).toFixed(0)} KB`);
	} finally {
		await page.close();
	}
}

mkdirSync(OUT, { recursive: true });
const browser = await chromium.launch({ channel: process.env.PW_CHANNEL || undefined });
const failed = [];
try {
	const encoder = await browser.newPage();
	// Tall, so that a card is never taken while it is scrolled under the panel's fixed bars.
	const context = await browser.newContext({ viewport: { width: 1100, height: 2600 }, deviceScaleFactor: 2, colorScheme: 'dark', reducedMotion: 'reduce', permissions: ['notifications', 'clipboard-read', 'clipboard-write'], bypassCSP: true });
	// The clock belongs to the context: set once, as pages that set it at the same time disturb each other.
	await context.clock.setFixedTime(new Date('2026-12-26T11:00:00Z'));
	const queue = [...wanted];
	await Promise.all(
		[0, 1, 2, 3].map(async () => {
			for (let s; (s = queue.shift()); ) await take(context, encoder, s).catch(() => take(context, encoder, s)).catch((e) => failed.push(`${s[0]}: ${e.message.split('\n')[0]}`));
		})
	);
} finally {
	await browser.close();
}
if (failed.length > 0) {
	console.error(failed.join('\n'));
	process.exit(1);
}
