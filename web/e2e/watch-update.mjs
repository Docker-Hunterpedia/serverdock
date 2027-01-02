// Watches one real update of an installed ServerDock in a browser, without ever reloading, and writes down
// what a person sees. Not part of the Playwright run. Steps (Linux, Docker, from the repository root):
//
//   go run ./internal/e2e/mkrelease --spa --only 0.1.0,0.2.0,0.2.4 --out /tmp/sd-set
//   CGO_ENABLED=0 go test -c -o /tmp/sd-set/e2e.test ./internal/e2e
//   start a systemd container with /tmp/sd-set at /rel and an empty folder at /logs (as the install
//   end-to-end job does; it needs Docker inside), then in it, as a sudo user:
//     SERVERDOCK_E2E_SYSTEMD=1 SERVERDOCK_E2E_HOLD=0.2.0 SERVERDOCK_E2E_RELEASE_DIR=/rel \
//     SERVERDOCK_E2E_LOGS=/logs /rel/e2e.test -test.run '^TestWatchedUpdate$' -test.v
//   on the host, when /logs/login.json is there:
//     node web/e2e/watch-update.mjs https://<the container's address> <logs folder> <screenshot folder>
//
// 0.2.0 is an update that works; 0.2.4 never passes its health check and is rolled back.
import { chromium } from '@playwright/test';
import { createHmac } from 'node:crypto';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { get } from 'node:https';

const [base, logs, shots] = process.argv.slice(2);
if (!shots) throw new Error('usage: node watch-update.mjs https://ADDRESS LOGS SHOTS');
const { user, password, secret, from, to } = JSON.parse(readFileSync(`${logs}/login.json`, 'utf8'));
mkdirSync(shots, { recursive: true });

function totp(at) {
	const abc = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
	const bits = [...secret.replace(/=+$/, '')].map((c) => abc.indexOf(c).toString(2).padStart(5, '0')).join('');
	const key = Buffer.from(bits.match(/.{8}/g).map((b) => parseInt(b, 2)));
	const counter = Buffer.alloc(8);
	counter.writeBigUInt64BE(BigInt(Math.floor(at / 30_000)));
	const h = createHmac('sha1', key).update(counter).digest();
	return ((h.readUInt32BE(h[19] & 15) & 0x7fffffff) % 1_000_000).toString().padStart(6, '0');
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const start = Date.now();
const lines = [];
const note = (s) => {
	lines.push(`+${((Date.now() - start) / 1000).toFixed(1)}s ${s}`);
	console.log(lines.at(-1));
};

const browser = await chromium.launch(process.env.E2E_CHROMIUM ? { executablePath: process.env.E2E_CHROMIUM } : {});
const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 1280, height: 800 } });
const page = await context.newPage();
await page.goto(`${base}/`);
// A code is used once: the install's own sign-in took those of now and of the next step.
await sleep(60_000 - (Date.now() % 30_000));
await page.evaluate(
	async ({ user, password, code }) => {
		const post = async (path, body) => {
			const r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
			if (!r.ok) throw new Error(`${path}: ${r.status}`);
		};
		await post('/api/v1/auth/login', { username: user, password });
		await post('/api/v1/auth/2fa', { code });
	},
	{ user, password, code: totp(Date.now()) }
);
await page.goto(`${base}/settings/updates`);
await page.getByTestId('current').getByText(from).waitFor();

// Two tabs opened before the update, never touched until it is over. A headless browser calls every tab visible, so
// these keep polling: a tab that is really hidden reads when it is shown again, which this does not watch.
const tabs = { settings: await context.newPage(), home: await context.newPage() };
await tabs.settings.goto(`${base}/settings/updates`);
await tabs.settings.getByTestId('current').getByText(from).waitFor();
await tabs.home.goto(`${base}/`);
await tabs.home.waitForLoadState('networkidle');

await page.bringToFront();
const loads = { n: 0 };
page.on('load', () => loads.n++);
await page.evaluate(() => (window.__sameDocument = true));
let shot = 0;
const snap = async (p, name) => p.screenshot({ path: `${shots}/${String(++shot).padStart(2, '0')}-${name}.png` });
await snap(page, 'before-settings-updates');

// The server as anybody sees it, asked 4 times a second: when does it not answer?
let watching = true;
let down;
const probe = (async () => {
	while (watching) {
		const ok = await new Promise((res) => {
			const r = get(`${base}/api/v1/auth/session`, { rejectUnauthorized: false, timeout: 1000 }, (x) => (x.resume(), res(x.statusCode < 500)));
			r.on('error', () => res(false));
			r.on('timeout', () => r.destroy());
		});
		if (!ok && down === undefined) {
			down = Date.now();
			note('the server does not answer');
		} else if (ok && down !== undefined) {
			note(`the server answers again after ${((Date.now() - down) / 1000).toFixed(1)}s`);
			down = undefined;
		}
		await sleep(250);
	}
})();

await page.getByRole('button', { name: `Update to ${to}` }).click();
const dialog = page.getByRole('dialog');
await dialog.getByRole('button', { name: 'Update now' }).waitFor();
await snap(page, 'dialog-offer');
await dialog.getByRole('button', { name: 'Update now' }).click();
note(`pressed Update now (${from} to ${to})`);
// A second factor may be asked for first.
const codeBox = page.getByRole('dialog').getByRole('textbox', { name: /code/i });
if (await codeBox.waitFor({ timeout: 3000 }).then(() => true, () => false)) {
	await snap(page, 'step-up');
	await codeBox.fill(totp(Date.now() + 30_000));
	await codeBox.press('Enter');
}

let last = '';
const end = /is running\.|is back\.|did not start\.|interrupted|Not updated/;
for (const limit = Date.now() + 8 * 60_000; Date.now() < limit; await sleep(150)) {
	const text = (await dialog.first().innerText()).replace(/\s+/g, ' ').trim();
	const step = await dialog.locator('[aria-current="step"]').allInnerTexts().catch(() => []);
	const state = `${text} | step: ${step.join(' ')}`;
	if (state !== last) {
		last = state;
		note(`dialog: ${state}`);
		await snap(page, 'dialog');
	}
	if (end.test(text) && !/Updating to/.test(text)) break;
}
await sleep(3000);
watching = false;
await probe;

const bar = () => page.getByRole('banner').getByRole('button', { name: /^Update/ }).count();
const read = async (p) => ({
	running: await p.getByTestId('current').innerText({ timeout: 1000 }).catch(() => '-'),
	updateTo: await p.locator('button', { hasText: /^Update to / }).allInnerTexts(),
	topBar: await p.getByRole('banner').getByRole('button', { name: /^Update/ }).count(),
	footer: await p.getByTestId('self-status').locator('.version').innerText(),
	text: (await p.locator('body').innerText()).match(/ServerDock \d+\.\d+\.\d+[^\n]*/g)
});
note(`same document: ${await page.evaluate(() => window.__sameDocument === true)}, loads since before the press: ${loads.n}`);
note(`dialog open, the page behind it: ${JSON.stringify(await read(page))}`);
await snap(page, 'end-dialog');
await dialog.getByRole('button', { name: 'Close', exact: true }).last().click();
await sleep(2000);
note(`after Close: ${JSON.stringify(await read(page))}, top bar buttons ${await bar()}`);
await snap(page, 'after-close-settings-updates');
// The footer asks every 15 s: an old tab is given one turn of it.
await sleep(17_000);
for (const [name, p] of Object.entries(tabs)) {
	note(`old tab ${name}, still in the background: ${JSON.stringify(await read(p))}`);
	await snap(p, `old-tab-${name}-untouched`);
	// The nearest a headless browser gets to a person turning to the tab: the events, made here.
	await p.bringToFront();
	await p.evaluate(() => {
		document.dispatchEvent(new Event('visibilitychange'));
		window.dispatchEvent(new Event('focus'));
	});
	await sleep(3000);
	note(`old tab ${name}, turned to: ${JSON.stringify(await read(p))}`);
	await snap(p, `old-tab-${name}-turned-to`);
}
writeFileSync(`${shots}/watched.txt`, lines.join('\n') + '\n');
await browser.close();
writeFileSync(`${logs}/stop`, '');
