// Renders the M3b, M4a and M7a mockups (docs/design/m3b-*.html, m4a-*.html, m7a-*.html) to docs/design/renders/.
//
//   node docs/design/tools/render-mockups.mjs [name ...]
//
// With no names it renders every m3b-*, m4a-* and m7a-*.html. For each file: widths 1440, 768 and 375 in the dark theme (the app
// default), and one light render at 1440. Full page, deviceScaleFactor 2. Output:
//   docs/design/renders/<m3b|m4a|m7a>-<screen>-<width>[-light].png
// Playwright must already be installed (require('playwright') must resolve); this script installs nothing.
import { createRequire } from 'node:module';
import { readdirSync, mkdirSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { fileURLToPath, pathToFileURL } from 'node:url';
import path from 'node:path';

const require = createRequire(import.meta.url);
const { chromium } = require('playwright');

const here = path.dirname(fileURLToPath(import.meta.url));
const designDir = path.resolve(here, '..');
const outDir = path.join(designDir, 'renders');
mkdirSync(outDir, { recursive: true });

const wanted = process.argv.slice(2);
const files = readdirSync(designDir)
	.filter((f) => /^m(3b|4a|7a)-.*\.html$/.test(f))
	.filter((f) => wanted.length === 0 || wanted.some((w) => f.startsWith(w)));

const jobs = [
	{ width: 1440, theme: 'dark', suffix: '1440' },
	{ width: 768, theme: 'dark', suffix: '768' },
	{ width: 375, theme: 'dark', suffix: '375' },
	{ width: 1440, theme: 'light', suffix: '1440-light' }
];

// Full-page PNGs at 2x are large. When ImageMagick is installed, reduce each to a 64-colour palette (the mockups are
// flat UI colours): about a quarter of the size, text still crisp. Without it the PNGs are kept as captured.
function shrink(file) {
	try {
		execFileSync('convert', [file, '-colors', '64', '-dither', 'None', `PNG8:${file}`]);
	} catch {
		/* no ImageMagick: keep the original */
	}
}

const browser = await chromium.launch();
try {
	for (const f of files) {
		const screen = f.replace(/\.html$/, '');
		for (const j of jobs) {
			const ctx = await browser.newContext({
				viewport: { width: j.width, height: 900 },
				deviceScaleFactor: 2,
				colorScheme: j.theme,
				reducedMotion: 'reduce'
			});
			const page = await ctx.newPage();
			const external = [];
			page.on('request', (r) => {
				if (!r.url().startsWith('file:') && !r.url().startsWith('data:')) external.push(r.url());
			});
			await page.goto(`${pathToFileURL(path.join(designDir, f)).href}?theme=${j.theme}`);
			// A page that scrolls sideways at this width is a layout bug: say so.
			const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
			const out = path.join(outDir, `${screen}-${j.suffix}.png`);
			await page.screenshot({ path: out, fullPage: true });
			shrink(out);
			console.log(`${path.relative(process.cwd(), out)}${over > 0 ? `  OVERFLOW ${over}px` : ''}${external.length ? `  EXTERNAL REQUESTS ${external.join(',')}` : ''}`);
			await ctx.close();
		}
	}
} finally {
	await browser.close();
}
