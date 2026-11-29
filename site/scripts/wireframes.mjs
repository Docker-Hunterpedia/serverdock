// Encodes the three wireframe PNGs of docs/wireframes/ into public/wireframes/ (plan 0014, Revision 4, R4-10).
//
//   npm run wireframes
//
// Run by hand when a source PNG changes (gate 13 says "wireframes are stale" otherwise). It launches the Chromium
// that Playwright already installs in site/ and follows the screens encoder (web/e2e/screens.capture.ts,
// encodeAll): the page is about:blank, the PNG bytes are passed in (a file:// URL would taint the canvas and make
// toBlob fail), decoded with createImageBitmap, drawn on a canvas with high smoothing, and exported as WebP,
// starting at quality 0.8 and stepping down by 0.05 until the file fits its cap, never below 0.5 for these files (0.4 is the tooling floor). Images are never
// upscaled. Metadata chunks are removed by scripts/webp.mjs. No dependency is added.
import { mkdirSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { WIREFRAME_SOURCES, blobHash, wireframeCap } from './gates.mjs';
import { stripWebpMetadata } from './webp.mjs';

/** The widths each wireframe is shown at (R4-10): the overview full width, the other two in a two-column grid. */
export const WIDTHS = { overview: [720, 1440], 'deploy-failed': [540, 1080], servers: [540, 1080] };
export const MIN_QUALITY = 0.4; // the tooling floor (as the screens encoder)
export const FILE_MIN_QUALITY = 0.5; // the wireframes' own floor (footprint, 2026-11-29): below it the small text is not readable

/** [width, height] from a PNG's IHDR chunk. */
export function pngSize(buf) {
	if (buf.length < 24 || buf.toString('latin1', 1, 4) !== 'PNG' || buf.toString('latin1', 12, 16) !== 'IHDR') throw new Error('not a PNG file');
	return [buf.readUInt32BE(16), buf.readUInt32BE(20)];
}

/** The target widths that are at most the source width (never upscale), and each one's height. */
export function plan(id, srcW, srcH) {
	const widths = (WIDTHS[id] ?? []).filter((w) => w <= srcW);
	if (widths.length === 0) throw new Error(`${id}: no target width fits the ${srcW} px source`);
	return widths.map((w) => ({ width: w, height: Math.round((srcH * w) / srcW), cap: wireframeCap(id, w) }));
}

/** The qualities tried: 0.8, 0.75, ... down to 0.4. */
export function qualities(floor = FILE_MIN_QUALITY) {
	const out = [];
	for (let q = 0.8; q >= floor - 1e-9; q = Math.round((q - 0.05) * 100) / 100) out.push(q);
	return out;
}

async function encodeAll(page, png, targets) {
	const out = [];
	for (const t of targets) {
		let done;
		for (const q of qualities()) {
			if (done) break;
			const b64 = await page.evaluate(
				async ({ b64png, w, h, q }) => {
					const bin = Uint8Array.from(atob(b64png), (c) => c.charCodeAt(0));
					const bmp = await createImageBitmap(new Blob([bin], { type: 'image/png' }));
					const c = document.createElement('canvas');
					c.width = w;
					c.height = h;
					const ctx = c.getContext('2d');
					ctx.imageSmoothingEnabled = true;
					ctx.imageSmoothingQuality = 'high';
					ctx.drawImage(bmp, 0, 0, w, h);
					const blob = await new Promise((res, rej) => c.toBlob((x) => (x ? res(x) : rej(new Error('toBlob gave nothing'))), 'image/webp', q));
					const bytes = new Uint8Array(await blob.arrayBuffer());
					let s = '';
					for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
					return btoa(s);
				},
				{ b64png: png.toString('base64'), w: t.width, h: t.height, q }
			);
			const data = stripWebpMetadata(Buffer.from(b64, 'base64'));
			if (data.length <= t.cap) done = { ...t, bytes: data.length, quality: q, data };
		}
		if (!done) throw new Error(`no WebP quality of at least ${FILE_MIN_QUALITY} fits ${t.cap} bytes at ${t.width} px: raise the cap with a written reason instead of making the text unreadable`);
		out.push(done);
	}
	return out;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === resolve(process.argv[1])) {
	const siteDir = fileURLToPath(new URL('..', import.meta.url));
	const repoRoot = resolve(siteDir, '..');
	const outDir = join(siteDir, 'public', 'wireframes');
	const { chromium } = await import('@playwright/test');
	const browser = await chromium.launch();
	try {
		const page = await (await browser.newContext()).newPage();
		await page.goto('about:blank');
		const entries = [];
		const files = [];
		for (const [id, source] of Object.entries(WIREFRAME_SOURCES)) {
			const png = readFileSync(join(repoRoot, source));
			const [w, h] = pngSize(png);
			const encoded = await encodeAll(page, png, plan(id, w, h));
			entries.push({ id, source, source_blob: blobHash(png), files: encoded.map((e) => ({ name: `${id}-${e.width}.webp`, width: e.width, height: e.height, bytes: e.bytes })) });
			for (const e of encoded) {
				files.push([`${id}-${e.width}.webp`, e.data]);
				console.log(`${id}-${e.width}.webp  ${e.width}x${e.height}  ${e.bytes} bytes  quality ${e.quality}  (source ${w}x${h})`);
			}
		}
		mkdirSync(outDir, { recursive: true });
		for (const n of readdirSync(outDir)) rmSync(join(outDir, n)); // a flat folder of our own files only
		for (const [n, data] of files) writeFileSync(join(outDir, n), data);
		writeFileSync(join(outDir, 'manifest.json'), JSON.stringify({ entries }, null, '\t') + '\n');
		console.log(`wrote ${files.length} files and manifest.json to public/wireframes/ (${files.reduce((s, [, d]) => s + d.length, 0)} bytes)`);
	} finally {
		await browser.close();
	}
}
