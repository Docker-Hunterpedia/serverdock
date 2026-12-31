// Takes the screenshots of the guides from a running dashboard demo and writes docs/guides/images/.
//
//   node scripts/guide-screens.mjs [base URL] [name ...]        (default http://localhost:5190, all pictures)
//
// Point it at a demo with example data only: every pixel of these pictures is published. It overwrites
// the files it takes and removes nothing.
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from '@playwright/test';
import { stripWebpMetadata } from './webp.mjs';

const args = process.argv.slice(2);
const BASE = (args.find((a) => a.startsWith('http')) ?? 'http://localhost:5190').replace(/\/$/, '');
const only = args.filter((a) => !a.startsWith('http'));
const OUT = fileURLToPath(new URL('../../docs/guides/images/', import.meta.url));
const MAX_WIDTH = 1600;
const MAX_BYTES = 100 * 1024;

// A card is the nearest box with a border around its heading.
const panel = (...names) => (p) => names.map((name) => p.getByRole('heading', { name, exact: true }).locator('xpath=ancestor-or-self::*[@data-card][1]'));
const markCards = () => {
	for (const h of document.querySelectorAll('h2, h3')) {
		let e = h.parentElement;
		while (e && !(parseFloat(getComputedStyle(e).borderLeftWidth) > 0 && parseFloat(getComputedStyle(e).borderBottomWidth) > 0)) e = e.parentElement;
		e?.setAttribute('data-card', '');
	}
};
const dialog = (p) => [p.locator('dialog[open]')];
const main = (p) => [p.locator('main')];
// The pages before the sign-in: their one card.
const authCard = (p) => [p.locator('main h1').locator('xpath=ancestor::main[1]')];
const press = (name, role = 'button') => (p) => p.getByRole(role, { name }).first().click();

/** name (the file), path, what to click first, and what to crop to. A list of targets is cropped as one box. */
/** "Load a dump" up to the checked file; the upload itself is answered here, the demo has no route for it. */
const loadChecked = async (p) => {
	await p.route('**/api/v1/loads/*', (r) => r.fulfill({ status: 200, json: {} }));
	await press('Load a dump')(p);
	await p.getByLabel('Dump file').setInputFiles({ name: 'shop.pgc', mimeType: 'application/octet-stream', buffer: Buffer.alloc(12_000_000, 'PGDMP') });
	await p.getByRole('button', { name: 'Upload and check' }).click();
	await p.getByRole('heading', { name: 'The file was checked' }).waitFor();
};

// An update on offer: the demo itself has none, so that no other picture shows the button.
const offerUpdate = (then) => async (p) => {
	await p.route('**/api/v1/actions/system.maintenance', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { backup: { passphrase_set: true, daily_on: true, local_only: false, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false }, update: { current: '0.2.0', latest: '0.3.0', newer: true, check_on: true, stale_file: false, releases_url: 'https://github.com/Docker-Hunterpedia/serverdock/releases', self_update: true, checked_at: new Date().toISOString(), news: ['Run server tasks with buttons, without SSH.', 'Check the whole server and fix what is wrong.'] }, attention: [] } }) }));
	await p.reload();
	await p.getByRole('button', { name: 'Update to 0.3.0' }).waitFor();
	await then?.(p);
};

// A push missed while ServerDock was down: the demo itself has none.
const missedPush = async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.push_check = { checked_at: '2026-12-30T10:02:00Z', host: 'git.example.com', branch: 'main', commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0', running: 'f0e1d2c3b4a5968778695a4b3c2d1e0f12345678' };
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByTestId('newer-commit').waitFor();
};

// A limit below what the app used: the demo's own apps have none, so that no other picture shows the warning.
const memoryWarning = async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const out = await res.json();
		Object.assign(out.data, { memory_mb: 256, recent_memory_mb: 412, warnings: [{ code: 'memory_below_use', message: 'The limit is 256 MB, and this app used up to 412 MB on 28 December. With this limit it may be stopped for using too much memory.' }] });
		await r.fulfill({ response: res, json: out });
	});
	await p.reload();
	await p.getByText('With this limit it may be stopped').waitFor();
};

const SHOTS = [
	['missed-pushes-line', '/services/shop/web/builds', missedPush, (p) => [p.getByTestId('newer-commit')]],
	['update-serverdock-page', '/settings/updates', offerUpdate(), panel('ServerDock updates')],
	['update-serverdock-dialog', '/settings/updates', offerUpdate(async (p) => (await press('Update to 0.3.0')(p), await p.getByRole('dialog').getByRole('button', { name: 'Update now' }).waitFor())), dialog],
	['first-deploy-panel-address', '/settings/panel', null, panel('Panel domain')],
	['first-deploy-new-service', '/services/new', null, panel('Image and name')],
	['first-deploy-add-domain', '/services/shop/web/domains/new', null, panel('Add domain to web')],
	['adopting-choose', '/adopt', null, panel('What runs here')],
	['app-logs-by-time', '/services/shop/web/logs?since=2026-12-26T09:57:00Z&until=2026-12-26T10:02:10Z#search', (p) => p.getByText('Read 6 lines').waitFor(), panel('Read or search output')],
	['app-protection-apps', '/shield/apps', null, panel('Your apps')],
	['app-protection-service', '/services/shop/web/protection', null, panel('Protection', 'Under attack')],
	['app-protection-bans', '/shield/bans', null, panel('Active bans')],
	['why-a-deploy-failed-card', '/services/monitoring/grafana/deploys/3', press('Ask your AI'), panel('Why it failed')],
	['why-a-deploy-failed-memory', '/services/shop/web/settings?part=resources', memoryWarning, panel('Resources')],
	['builds-elsewhere-builders', '/settings/builds', null, panel('Builder servers')],
	['cli-create-token', '/settings/security/tokens', press(/Create a token/), dialog],
	['cloudflare-tunnel-card', '/servers/web1', null, panel('Cloudflare tunnel')],
	['config-file-switch', '/services/shop/web/settings?part=source', null, panel('Config file (serverdock.toml)')],
	['databases-new', '/databases/new', null, panel('Details')],
	['databases-pooler', '/databases/shop/db', null, panel('Connection pooler')],
	['dns-cloudflare-add-zone', '/settings/dns', press('Add zone'), dialog],
	['dns-cloudflare-zones', '/settings/dns', null, panel('Zones', "This server's address")],
	['environments-list', '/services/environments?project=shop', null, main, 1048],
	['git-providers-source', '/services/shop/web/builds', null, panel('Source')],
	['git-providers-webhook', '/services/shop/web/builds', null, panel('Webhook')],
	['internal-ca-card', '/settings/certificates', null, panel('Internal CA')],
	['ipv6-for-apps-server', '/servers/web1', null, panel('Status')],
	['mcp-create-token', '/settings/security/tokens', press(/Create a token/), dialog],
	['mcp-change-request', '/changes', null, panel('Request 1: Deploy shop/web')],
	['migrations-commands', '/services/shop/web/jobs', null, panel('Before and after a deploy')],
	['moving-apps-form', '/services/shop/web/move', null, panel('Where to')],
	['moving-apps-moves', '/moves', null, panel('Newest first')],
	['lost-login-signin', '/login', (p) => p.getByText('Can\'t sign in?').click(), authCard],
	['lost-login-code', '/reset', null, authCard],
	['networks-project', '/projects/shop/networks', null, main, 1048],
	['networks-matrix', '/projects/shop/networks', null, panel('Who can reach whom')],
	['people-list', '/settings/people', null, panel('People', 'Open invitations')],
	['people-invite', '/settings/people', press(/Invite someone/), dialog],
	['phone-app-devices', '/settings/devices', null, panel('Your devices')],
	// The canvas fills the window, so the window is made as high as the picture and the cards are fitted to it.
	['project-page-canvas', '/projects/shop', async (p) => (await p.setViewportSize({ width: 1100, height: 900 }), await p.waitForTimeout(400), await p.getByRole('button', { name: 'Fit to screen' }).click()), main, 900],
	['project-page-grid', '/projects/shop/grid', null, main, 1048],
	['project-settings', '/projects/shop/settings', null, main, 1048],
	['previews-list', '/services/previews?project=shop', null, panel('Previews')],
	['previews-settings', '/services/previews?project=shop', null, panel('Preview settings'), 848],
	['public-ports-open', '/services/shop/web/settings?part=network', null, panel('TCP and UDP ports')],
	['public-ports-database', '/databases/shop/db', null, panel('Access from outside')],
	['request-logs-search', '/services/shop/web/requests', press('Search requests'), panel('Requests')],
	['request-logs-settings', '/services/shop/web/requests', null, panel('Request log and ID settings')],
	['request-logs-cloudflare', '/shield/cloudflare', null, panel('Zones', 'Look up')],
	['restore-from-s3-page', '/settings/backups/restore', null, main],
	['safe-server-updates-card', '/servers/local/updates', null, main],
	['server-shell-card', '/servers/local/terminal', null, panel('Terminal on the server')],
	['shared-variables', '/projects/shop/variables', null, main, 1048],
	['firewall-overview', '/servers/local/firewall', null, main],
	['firewall-rules', '/servers/local/firewall', press(/Keep open port 6379/), dialog],
	['your-server-overview', '/servers/local', null, main, 760],
	['your-server-services', '/servers/local/services', null, main],
	['your-server-disk', '/servers/local/disk', null, main],
	['your-server-settings', '/servers/local/settings', null, main],
	['your-server-check', '/servers/local/check', null, main],
	['notifications-list', '/settings/notifications', null, panel('Channels')],
	['notifications-form', '/settings/notifications', press(/Add channel/), dialog],
	['static-sites-new', '/services/new', (p) => p.getByText('Static site', { exact: true }).click(), panel('Repository and name')],
	['templates-catalog', '/templates', null, main, 682],
	['templates-install', '/templates/ghost', null, main],
	['terminal-open', '/services/shop/web/terminal', null, panel('Terminal')],
	['volume-backups-card', '/services/shop/web/settings?part=storage', null, panel('Volume backups')],
	['volume-backups-targets', '/settings/backups/storage', null, panel('Backup targets')],
	['stop-and-start-dialog', '/services/shop/web', press(/^Stop$/), dialog],
	['workers-and-copies-card', '/services/shop/web/settings?part=resources', null, panel('Copies and workers')],
	['add-a-server-dialog', '/servers', press(/Add server/), dialog],
	['add-a-server-list', '/servers', null, main],
	['loading-data-dialog', '/databases/shop/db', press('Load a dump'), dialog],
	['loading-data-ready', '/databases/shop/db', loadChecked, dialog],
].filter(([name]) => only.length === 0 || only.includes(name));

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

async function take(context, encoder, [name, path, act, targets, maxHeight]) {
	const page = await context.newPage();
	try {
		await page.clock.setFixedTime(new Date('2026-12-26T11:00:00Z'));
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
		const x = Math.min(...boxes.map((b) => b.x));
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
const browser = await chromium.launch();
const failed = [];
try {
	const encoder = await browser.newPage();
	// Tall, so that a card is never taken while it is scrolled under the panel's fixed bars.
	const context = await browser.newContext({ viewport: { width: 1100, height: 2600 }, deviceScaleFactor: 2, colorScheme: 'dark', reducedMotion: 'reduce', permissions: ['notifications', 'clipboard-read', 'clipboard-write'], bypassCSP: true });
	const queue = [...SHOTS];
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
