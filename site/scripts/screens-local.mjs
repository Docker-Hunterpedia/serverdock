// Takes the website's screenshots from a running dashboard demo and writes public/screens/.
//
//   node scripts/screens-local.mjs [base URL]        (default http://localhost:5190)
//
// Point it at a demo with example data only: every pixel of these pictures is published.
import { mkdirSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { stripWebpMetadata } from './webp.mjs';

const BASE = (process.argv[2] ?? 'http://localhost:5190').replace(/\/$/, '');
const OUT = fileURLToPath(new URL('../public/screens/', import.meta.url));
const DESKTOP = { viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2 };
const WIDE = { viewport: { width: 1600, height: 1000 }, deviceScaleFactor: 2 };
const PHONE = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true };

/** `to` scrolls the element with that text to the top before the capture. */
const SHOTS = [
	{ id: 'home', path: '/', view: WIDE, widths: [900, 1600, 2304, 3200] }, // the whole width, for the home page of the website
	{ id: 'projects', path: '/projects' },
	{ id: 'canvas', path: '/projects/shop' },
	{ id: 'service', path: '/services/shop/web' },
	{ id: 'logs', path: '/services/shop/web/logs' },
	{ id: 'metrics', path: '/infrastructure' },
	{ id: 'environment', path: '/services/shop/web/environment' },
	{ id: 'deploy', path: '/services/shop/api/deploys/7' },
	{ id: 'new-service', path: '/services/new' },
	{ id: 'new-database', path: '/databases/new' },
	{ id: 'database', path: '/databases/shop/db' },
	{ id: 'templates', path: '/templates' },
	{ id: 'shield', path: '/shield' },
	{ id: 'servers', path: '/servers' },
	{ id: 'firewall', path: '/servers/local/firewall' },
	{ id: 'docker', path: '/docker/containers' },
	{ id: 'phone-projects', path: '/projects', phone: true },
	{ id: 'phone-service', path: '/services/shop/web', phone: true },
];

/** PNG -> WebP at `width` through a canvas of an empty page, without metadata. */
async function encode(page, png, width, height) {
	const b64 = await page.evaluate(
		async ({ src, w, h }) => {
			const bmp = await createImageBitmap(new Blob([Uint8Array.from(atob(src), (c) => c.charCodeAt(0))], { type: 'image/png' }));
			const c = document.createElement('canvas');
			c.width = w;
			c.height = h;
			const ctx = c.getContext('2d');
			ctx.imageSmoothingQuality = 'high';
			ctx.drawImage(bmp, 0, 0, w, h);
			return c.toDataURL('image/webp', 0.84).split(',')[1];
		},
		{ src: png.toString('base64'), w: width, h: height }
	);
	return stripWebpMetadata(Buffer.from(b64, 'base64'));
}

const browser = await chromium.launch({ channel: process.env.PW_CHANNEL });
try {
	const encoder = await browser.newPage();
	mkdirSync(OUT, { recursive: true });
	for (const n of readdirSync(OUT)) rmSync(join(OUT, n)); // our own generated files only
	const shots = [];
	for (const s of SHOTS) {
		const view = s.view ?? (s.phone ? PHONE : DESKTOP);
		const context = await browser.newContext({ ...view, colorScheme: 'dark', reducedMotion: 'reduce' });
		const page = await context.newPage();
		const res = await page.goto(BASE + s.path, { waitUntil: 'networkidle' });
		if (!res?.ok()) throw new Error(`${s.id}: ${BASE + s.path} answered ${res?.status()}`);
		await page.locator('h1').first().waitFor();
		if (s.click) {
			const button = page.getByRole('button', { name: s.click });
			if (await button.count()) await button.first().click();
		}
		await page.waitForTimeout(900);
		await page.evaluate(() => document.activeElement?.blur?.());
		const png = await page.screenshot();
		const files = [];
		for (const width of s.widths ?? (s.phone ? [390, 780] : [900, 1600])) {
			const height = Math.round((view.viewport.height * width) / view.viewport.width);
			const data = await encode(encoder, png, width, height);
			const name = `${s.id}-${width}.webp`;
			writeFileSync(join(OUT, name), data);
			files.push({ name, width, height, bytes: data.length });
		}
		shots.push({ id: s.id, path: s.path, viewport: s.phone ? 'phone' : 'desktop', files });
		console.log(`${s.id}: ${files.map((f) => `${f.width}w ${(f.bytes / 1024).toFixed(0)} KB`).join(', ')}`);
		await context.close();
	}
	writeFileSync(join(OUT, 'manifest.json'), JSON.stringify({ captured_at: new Date().toISOString(), data: 'demo', shots }, null, '\t') + '\n');
} finally {
	await browser.close();
}
