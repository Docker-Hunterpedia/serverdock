// The browser check of the built demo, in Chromium, with its real headers: every page of e2e/routes.json opens with the
// bar, without a policy violation, a page error or a missing sample; the only requests are GETs for the demo's files;
// a word typed into every enabled field goes nowhere; and one deploy plays to its end.
//
//   node demo/smoke.mjs [dir]        PW_CHANNEL=chrome uses the installed Chrome
import { chromium } from '@playwright/test';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { createServer } from 'node:http';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { serve } from './serve.mjs';

const dir = resolve(process.argv[2] ?? fileURLToPath(new URL('../demo-dist', import.meta.url)));
const routes = Object.values(JSON.parse(readFileSync(new URL('../e2e/routes.json', import.meta.url), 'utf8'))).map((r) => r.at);
const WORD = 'zqxtypedword';
const faults = [];
// Which address each tab is on, for the words of a fault.
const at = new Map();
const fault = (page, what) => faults.push(`${at.get(page) ?? 'start'}: ${what}`);
// A field whose label sounds like a secret and is not one.
const NOT_SECRET = { 'Passkey name': 'the name of a passkey', 'Pattern (empty: every key)': 'a search for keys of a database' };
let filled = 0;

const server = await serve(dir);
const base = `http://127.0.0.1:${server.address().port}`;
const browser = await chromium.launch({ channel: process.env.PW_CHANNEL || undefined });
const context = await browser.newContext({ viewport: { width: 1280, height: 800 } });
context.setDefaultTimeout(10_000);

context.on('request', (r) => {
	const page = r.serviceWorker() ? undefined : r.frame().page();
	const url = new URL(r.url());
	const all = `${r.url()} ${JSON.stringify(r.headers())} ${r.postData() ?? ''}`;
	if (all.includes(WORD)) fault(page, `the typed word left the page: ${url.pathname}`);
	if (url.protocol === 'data:' || url.protocol === 'blob:') return;
	const file = join(dir, url.pathname);
	const isFile = existsSync(file) && statSync(file).isFile();
	if (r.method() !== 'GET' || url.origin !== base || url.search || (!isFile && !r.isNavigationRequest())) fault(page, `a request that is not for a file of the demo: ${r.method()} ${r.url()}`);
});
context.on('weberror', (e) => fault(e.page(), `page error: ${e.error().message}`));
context.on('console', (m) => {
	if (m.type() === 'error') fault(m.page(), `console: ${m.text()}`);
});
await context.addInitScript(() => {
	document.addEventListener('securitypolicyviolation', (e) => console.error(`policy violation: ${e.violatedDirective} ${e.blockedURI}`));
});

async function open(page, path) {
	at.set(page, path);
	await page.goto(base + path);
	await page.locator('h1').first().waitFor({ state: 'attached' });
	await page.waitForTimeout(250); // the page's reads are answered from memory
}

async function check(page) {
	if (!(await page.locator('#sd-demo-bar').isVisible())) fault(page, 'the demo bar is not visible');
	const seen = await page.evaluate(() => ({
		missing: globalThis.__sdDemo?.missing,
		stored: `${location.href} ${document.cookie} ${JSON.stringify(localStorage)} ${JSON.stringify(sessionStorage)}`,
		secrets: document.querySelectorAll('input[type=password]:enabled, input[type=file]:enabled, input[autocomplete=one-time-code]:enabled, textarea:not([readonly]):enabled').length,
		named: [...document.querySelectorAll('input:enabled:is(:not([type]), [type=text], [type=search]), textarea:enabled:not([readonly])')]
			.map((el) => (el.labels?.[0]?.textContent ?? el.getAttribute('aria-label') ?? '').trim())
			.filter((label) => /password|token|secret|\bkey\b|passphrase|\bcode\b/i.test(label))
	}));
	if (!seen.missing) fault(page, 'the demo layer did not run');
	else if (seen.missing.length) fault(page, `no sample for ${seen.missing.join(', ')}`);
	if (seen.stored.includes(WORD)) fault(page, 'the typed word is in the address or in storage');
	if (seen.secrets) fault(page, `${seen.secrets} fields for secrets are enabled`);
	for (const label of seen.named) if (!Object.hasOwn(NOT_SECRET, label)) fault(page, `an enabled field for a secret? "${label}"`);
}

async function type(page) {
	const fields = page.locator('input:enabled:visible:not([readonly]):is(:not([type]), [type=text], [type=search], [type=email], [type=url], [type=tel]), textarea:enabled:visible:not([readonly])');
	for (const field of await fields.all()) {
		await field.fill(WORD, { timeout: 500 }).then(
			() => filled++,
			() => {}
		);
	}
	// Enter sends a form, if the field is in one.
	const last = fields.last();
	if (await last.count()) await last.press('Enter', { timeout: 500 }).catch(() => {});
	await page.waitForTimeout(100);
	const links = await page.locator('a[href]').evaluateAll((all) => all.map((a) => a.href));
	if (links.some((href) => new URL(href).origin !== base && href.includes(WORD))) fault(page, 'a link to another site carries the typed word');
}

/** The policy by itself: the browser's own ways out, kept before the demo replaces them, each tried to a listening address. */
async function sendOnPurpose() {
	const hits = [];
	const listener = createServer((req, res) => (hits.push(req.url), res.end()));
	listener.on('upgrade', (req, socket) => (hits.push(req.url), socket.destroy()));
	await new Promise((done) => listener.listen(0, '127.0.0.1', done));
	const there = `127.0.0.1:${listener.address().port}`;
	const own = await browser.newContext();
	await own.addInitScript(() => {
		globalThis.own = { fetch: window.fetch.bind(window), XMLHttpRequest, WebSocket, EventSource, beacon: navigator.sendBeacon.bind(navigator), blocked: [] };
		document.addEventListener('securitypolicyviolation', (e) => globalThis.own.blocked.push(e.effectiveDirective));
	});
	const page = await own.newPage();
	await page.goto(base + '/');
	const blocked = await page.evaluate(async (there) => {
		const { fetch, XMLHttpRequest, WebSocket, EventSource, beacon, blocked } = globalThis.own;
		const tries = [
			() => fetch(`http://${there}/fetch`),
			() => {
				const x = new XMLHttpRequest();
				x.open('GET', `http://${there}/xhr`);
				x.send();
			},
			() => new WebSocket(`ws://${there}/socket`),
			() => new EventSource(`http://${there}/events`),
			() => beacon(`http://${there}/beacon`, 'x'),
			() => (new Image().src = `http://${there}/picture`),
			() => {
				const form = Object.assign(document.createElement('form'), { method: 'post', action: `http://${there}/form` });
				document.body.append(form);
				form.submit();
			}
		];
		for (const t of tries) {
			try {
				await t();
			} catch {
				/* blocked */
			}
		}
		await new Promise((done) => setTimeout(done, 1000));
		return blocked;
	}, there);
	await own.close();
	listener.close();
	const out = hits.map((url) => `${url} reached a listening address`);
	const count = (d) => blocked.filter((b) => b === d).length;
	// The https upgrade of the policy can turn an address before it is refused; each try must still be refused by name.
	if (count('connect-src') < 5 || count('img-src') < 1 || count('form-action') < 1) out.push(`the policy did not refuse every try: ${blocked.join(' ')}`);
	return out;
}

try {
	const left = [...routes];
	await Promise.all(
		Array.from({ length: 4 }, async () => {
			const page = await context.newPage();
			for (let path = left.shift(); path; path = left.shift()) {
				try {
					await open(page, path);
					await check(page);
					await type(page);
					await check(page);
				} catch (e) {
					fault(page, e.message.split('\n')[0]);
				}
			}
			await page.close();
		})
	);

	const page = await context.newPage();
	try {
		// A change of page inside the app, and the app's own error page, under connect-src 'none'.
		await open(page, '/');
		await page.evaluate(() => (globalThis.sameDocument = true));
		at.set(page, 'a change of page');
		await page.locator('a[href="/services"]').first().click();
		await page.getByRole('heading', { level: 1, name: 'Services' }).waitFor();
		if (!(await page.evaluate(() => globalThis.sameDocument))) fault(page, 'the page was loaded anew');
		await open(page, '/no-such-page');
		await check(page);

		// One deploy, from the button to its end.
		await open(page, '/services/shop/web');
		at.set(page, 'deploy');
		const button = page.getByRole('button', { name: /^(Redeploy|Deploy)/ }).first();
		await button.click();
		const dialog = page.locator('dialog[open]');
		if (await dialog.count()) await dialog.getByRole('button', { name: /^(Redeploy|Deploy)/ }).last().click();
		await page.getByText(/Deploy #19 is live/).first().waitFor({ timeout: 20_000 });
		await check(page);

		// A dialog starts below the bar.
		at.set(page, 'dialog');
		await page.keyboard.press('Control+k');
		await page.locator('dialog[open]').waitFor();
		const top = await page.locator('dialog[open]').evaluate((d) => d.getBoundingClientRect().top - document.getElementById('sd-demo-bar').getBoundingClientRect().bottom);
		if (top < -1) fault(page, 'a dialog covers the demo bar');
		await page.keyboard.press('Escape');

		// No bar, no success.
		at.set(page, 'without the bar');
		const status = await page.evaluate(async () => {
			document.getElementById('sd-demo-bar').remove();
			return (await fetch('/api/v1/actions/services.restart', { method: 'POST', body: '{"service":"shop/web"}' })).status;
		});
		if (status !== 503) fault(page, `a request was answered with ${status} without the bar`);
	} catch (e) {
		fault(page, e.message.split('\n')[0]);
	}
	if (!filled) faults.push('no field was typed into');
	for (const what of await sendOnPurpose()) faults.push(`on purpose: ${what}`);
} finally {
	await browser.close();
	server.close();
}

if (faults.length) {
	for (const f of [...new Set(faults)]) console.error(`smoke: ${f}`);
	process.exit(1);
}
console.log(`demo smoke passed: ${routes.length} pages, ${filled} fields typed into, one deploy`);
