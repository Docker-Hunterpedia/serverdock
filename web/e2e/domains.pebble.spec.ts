import { readFileSync } from 'node:fs';
import { networkInterfaces } from 'node:os';
import { chromium, expect, test, type Page } from '@playwright/test';
import { DOCKER_SOCKET, freePort, startServer, totp, PASSWORD, type TestServer, type Admin } from './server';
import { pebbleAvailable, startConnectProxy, startPebble, type Pebble } from './pebble';
import { seedService } from './seed';
import { expectNoAxeViolations, expireStepUp } from './fixtures';
import { connect } from 'node:tls';

// Plan 0006 steps 12 and 13 against a real ACME CA: add a domain and see it become Secure; set the panel
// domain with step-up and land on it; the IP redirects once the domain is trusted and not for loopback; the
// checklist clears after re-enrolling on the domain. Pebble's root is trusted by the server under test
// (SSL_CERT_FILE) and, in the browser, by ignoring certificate errors; names resolve to the test server
// through a small CONNECT proxy the browser is started with (port 443 goes to the test server). Needs PEBBLE_BIN, CHALLTESTSRV_BIN and PEBBLE_CERTS (the `pebble`
// CI job sets them) and Docker; skipped otherwise, and in WebKit (the proxy flags are Chromium's).
// With SD_PEBBLE_REQUIRED=1 (the pebble CI job) a missing Pebble is a failure, as in the Go suites: the job must not pass with nothing run.
if (process.env.SD_PEBBLE_REQUIRED === '1' && !pebbleAvailable()) throw new Error('SD_PEBBLE_REQUIRED=1 but PEBBLE_BIN, CHALLTESTSRV_BIN and PEBBLE_CERTS are not all set');
test.skip(!pebbleAvailable(), 'Pebble is not available: set PEBBLE_BIN, CHALLTESTSRV_BIN and PEBBLE_CERTS');
test.setTimeout(300_000);
test.use({ storageState: { cookies: [], origins: [] } });

type Rig = { pebble: Pebble; server: TestServer; admin: Admin; page: Page; sp: number; stop: () => Promise<void> };

async function rig(browserName: string, projectUse: { viewport?: { width: number; height: number } | null; colorScheme?: 'dark' | 'light' | null }): Promise<Rig> {
	test.skip(browserName !== 'chromium', 'the proxy flags are Chromium flags');
	const hp = await freePort();
	const sp = await freePort();
	const pebble = await startPebble(hp, sp);
	const server = await startServer({
		https: sp,
		http: hp,
		dockerSocket: DOCKER_SOCKET,
		extraArgs: ['--acme-directory', pebble.dirURL, '--acme-ca-root', pebble.minica],
		env: { SSL_CERT_FILE: pebble.issuanceRoot }
	});
	const admin = await server.firstRun();
	lastWindow = Math.floor(Date.now() / 30_000); // the setup's code used the current window
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	const proxy = await startConnectProxy(sp);
	const browser = await chromium.launch({ executablePath: process.env.E2E_CHROMIUM || undefined, args: [`--proxy-server=http://127.0.0.1:${proxy.port}`, '--proxy-bypass-list=<-loopback>'] });
	const context = await browser.newContext({ ignoreHTTPSErrors: true, viewport: projectUse.viewport ?? { width: 1280, height: 800 }, colorScheme: projectUse.colorScheme ?? 'light' });
	const page = await context.newPage();
	page.on('pageerror', (e) => {
		throw e;
	});
	return {
		pebble,
		server,
		admin,
		page,
		sp,
		stop: async () => {
			await browser.close();
			proxy.stop();
			await server.stop();
			pebble.stop();
		}
	};
}

/** Signs in at an address through the page, with a recovery code (they never collide with the TOTP codes the test uses). */
/**
 * The server accepts a code only when its window is GREATER than the last accepted one
 * (internal/auth/store.go, totp_last_counter), so the windows used here must rise. It
 * returns the smallest window in [cur-1, cur+1] above the last used one, and waits (one
 * second at a time) until one exists.
 */
let lastWindow = -Infinity;
async function freshCode(secret: string): Promise<string> {
	for (;;) {
		const cur = Math.floor(Date.now() / 30_000);
		for (let w = cur - 1; w <= cur + 1; w++) {
			if (w > lastWindow) {
				lastWindow = w;
				return totp(secret, w * 30_000 + 1000);
			}
		}
		await new Promise((r) => setTimeout(r, 1000));
	}
}

async function signInUI(page: Page, origin: string, admin: Admin, n: number) {
	await page.goto(`${origin}/login`);
	await page.getByLabel('Username').fill('admin');
	await page.getByLabel('Password').fill(PASSWORD);
	await page.getByRole('button', { name: 'Sign in', exact: true }).click();
	await page.getByRole('button', { name: /recovery code/i }).click();
	await page.locator('#recovery').fill(admin.recoveryCodes[n]);
	await page.getByRole('button', { name: /verify|sign in|confirm/i }).first().click();
	await expect(page.getByRole('heading', { name: 'Your projects', level: 1 })).toBeVisible();
}

test('add a domain and see it become Secure; no requests once it is', async ({ browserName }, info) => {
	const r = await rig(browserName, info.project.use);
	try {
		const { page, server, admin } = r;
		const origin = server.baseURL;
		await page.context().addCookies((await (await import('./server')).signInWithRecoveryCode(server, admin.recoveryCodes[0])).cookies);
		await page.goto(`${origin}/services/shop/api/domains/new`);
		await page.getByLabel('Domain name').fill('shop.example.com');
		await page.getByRole('button', { name: 'Check DNS' }).click();
		await expect(page.getByTestId('dns-result')).toBeVisible({ timeout: 30_000 });
		await page.getByRole('button', { name: 'Add domain' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Add shop.example.com' }).click();
		await expect(page).toHaveURL(/\/services\/shop\/api\/domains$/, { timeout: 120_000 });
		const row = page.locator('[data-row="shop.example.com"]:visible');
		await expect(row).toContainText('Setting up HTTPS');
		await expect(row).toContainText('Secure', { timeout: 150_000 });
		await expect(page.getByRole('status').filter({ hasText: "shop.example.com: Secure. Let's Encrypt issued the certificate." })).toBeVisible();
		await expectNoAxeViolations(page, 'Domains, Secure after Pebble');
		// Served on its name, with a certificate Pebble issued.
		// The proxy serves the name with the certificate Pebble issued: a TLS handshake for it succeeds against Pebble's root.
		await new Promise<void>((res, rej) => {
			const sock = connect({ host: '127.0.0.1', port: r.sp, servername: 'shop.example.com', ca: readFileSync(r.pebble.issuanceRoot) }, () => {
				sock.end();
				res();
			});
			sock.on('error', rej);
		});
		const seen: string[] = [];
		page.on('request', (q) => q.url().includes('/api/') && seen.push(q.url()));
		await page.goto(`${origin}/services/shop/api/domains`);
		await expect(row).toContainText('Secure');
		seen.length = 0;
		await page.waitForTimeout(12_000);
		expect(seen.filter((u) => !u.endsWith('/actions/system.info'))).toEqual([]);
	} finally {
		await r.stop();
	}
});

test('set the panel domain with step-up and land on it; the IP redirects, loopback does not; the checklist clears after re-enrolling', async ({ browserName }, info) => {
	const r = await rig(browserName, info.project.use);
	try {
		const { page, server, admin, sp } = r;
		const origin = server.baseURL;
		await page.context().addCookies((await (await import('./server')).signInWithRecoveryCode(server, admin.recoveryCodes[0])).cookies);
		await page.goto(`${origin}/settings/panel`);
		await page.locator('#f-panel').fill('panel.example.com');
		expireStepUp(server);
		await page.getByRole('button', { name: 'Save panel domain' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Use panel.example.com' }).click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(step).toBeVisible(); // the panel address needs a fresh code, every time
		await expect(step.getByLabel('Code from your authenticator')).toBeFocused();
		await step.getByLabel('Code from your authenticator').fill(await freshCode(admin.secret));
		await step.getByRole('button', { name: 'Use panel.example.com' }).click();
		await expect(step).toBeHidden();
		await expect(page.getByRole('status').filter({ hasText: 'ServerDock is getting a certificate for panel.example.com' })).toBeVisible({ timeout: 60_000 });
		await expect(page.getByRole('status').filter({ hasText: 'now has a trusted certificate' })).toBeVisible({ timeout: 150_000 });
		const open = page.getByRole('link', { name: 'Open the panel at https://panel.example.com' });
		await expect(open).toBeVisible();
		await open.click();
		await expect(page).toHaveURL(/^https:\/\/panel\.example\.com\/(login|signed-out)/); // a new address needs a new sign-in
		// The IP address (a non-loopback literal) redirects to the domain; localhost does not.
		// The panel answers on this server's own addresses: use one that is not loopback (every CI host has one).
		const ownIP = Object.values(networkInterfaces()).flat().find((a) => a && a.family === 'IPv4' && !a.internal)?.address;
		test.skip(!ownIP, 'this host has no non-loopback IPv4 address');
		const redirected = await page.request.get(`https://127.0.0.1:${sp}/`, { headers: { Host: ownIP! }, maxRedirects: 0 });
		expect([301, 302, 303, 307, 308], `the IP address (${ownIP}) redirects`).toContain(redirected.status());
		expect(redirected.headers()['location']).toMatch(/^https:\/\/panel\.example\.com(:\d+)?\//);
		// ... but a request for localhost (a loopback Host from a loopback peer) is never redirected.
		const local = await page.request.get(`https://127.0.0.1:${sp}/`, { headers: { Host: 'localhost' }, maxRedirects: 0 });
		expect(local.status()).toBe(200);
		await page.goto(`https://localhost:${sp}/`);
		await expect(page).toHaveURL(new RegExp(`^https://localhost:${sp}/`));
		await page.goto('https://localhost/');
		await expect(page).toHaveURL(/^https:\/\/localhost\//);
		// A sign-in aimed at the IP address is refused with the link (the page shows it from this answer).
		const refused = await page.request.post(`https://127.0.0.1:${sp}/api/v1/auth/login`, { headers: { Host: ownIP!, Origin: `https://${ownIP}` }, data: { username: 'admin', password: PASSWORD } });
		expect(refused.status()).toBe(403);
		expect((await refused.json()).sign_in_url).toBe('https://panel.example.com');
		// Sign in on the domain: the checklist is there, and clears after the authenticator is set up again there.
		await signInUI(page, 'https://panel.example.com', admin, 1);
		await page.goto('https://panel.example.com/settings/security');
		await expect(page.getByTestId('checklist')).toBeVisible();
		await expectNoAxeViolations(page, 'Security checklist on the domain');
		// The credential forms moved to Security > Password and 2FA (plan 0027); the checklist's own link goes there too.
		await page.getByTestId('checklist').getByRole('link', { name: /authenticator/i }).click();
		await expect(page).toHaveURL(/\/settings\/security\/sign-in/);
		expireStepUp(server);
		await page.getByRole('button', { name: 'Replace authenticator…' }).click();
		const code = async () => {
			const d = page.getByRole('dialog', { name: 'Confirm it is you' });
			await expect(d).toBeVisible();
			await d.getByLabel('Code from your authenticator').fill(await freshCode(admin.secret));
			await d.getByRole('button', { name: 'Confirm' }).click();
			await expect(d).toBeHidden();
		};
		await code();
		const key = (await page.locator('#re-key').innerText()).replace(/\s/g, '');
		const form = page.getByRole('dialog', { name: 'Replace the authenticator' });
		await form.getByLabel('Code from the new authenticator').fill(totp(key));
		await form.getByRole('button', { name: 'Replace authenticator…' }).click();
		expireStepUp(server);
		await page.getByRole('dialog', { name: 'Replace the authenticator?' }).getByRole('button', { name: 'Replace authenticator and sign out' }).click();
		await code();
		await expect(page).toHaveURL(/signed-out|login/, { timeout: 30_000 });
		expect(server.query("SELECT value FROM meta WHERE key = 'totp_reenrol'")[0]).toMatchObject({ value: 'done' });
	} finally {
		await r.stop();
	}
});
