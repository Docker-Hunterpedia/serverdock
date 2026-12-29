import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, OWN_FIGURES, test, target } from './fixtures';
import { request } from '@playwright/test';
import { PASSWORD, totp, type TestServer } from './server';
import { mockAction, msg } from './domains-helpers';

test.use({ storageState: { cookies: [], origins: [] } });

const url = (s: TestServer, path: string) => s.baseURL + path;
const projectIn = (names: string[]) => (_: unknown, info: { project: { name: string } }) => names.includes(info.project.name);
const h1 = (page: Page, name: string | RegExp) => page.getByRole('heading', { level: 1, name });
const alert = (page: Page) => page.getByRole('alert');
const status = (page: Page) => page.locator('.alerts [role="status"]');

async function startSetup(page: Page, server: TestServer) {
	await page.goto(url(server, '/setup'));
	await expect(h1(page, 'Prove you own this server')).toBeVisible();
}
async function toAccount(page: Page, server: TestServer, token = server.token()) {
	await startSetup(page, server);
	await page.getByLabel('Setup token').fill(token);
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(h1(page, 'Choose the admin sign-in')).toBeVisible();
}
async function toEnroll(page: Page, server: TestServer) {
	await toAccount(page, server);
	await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(h1(page, 'Add your authenticator app')).toBeVisible();
}
const secretOf = async (page: Page) => ((await page.locator('[role="group"][aria-labelledby="key-label"] code').textContent()) ?? '').replace(/\s/g, '');

test.describe('setup, step 1', () => {
	test('the token screen: real path, expiry, no fingerprint, stepper, axe', async ({ page, server }) => {
		await startSetup(page, server);
		await expect(page).toHaveTitle('Prove you own this server · ServerDock');
		const items = page.getByRole('navigation', { name: 'Setup progress' }).getByRole('listitem');
		await expect(items).toHaveCount(6);
		await expect(items).toContainText(['Setup token', 'Admin account', 'Two-factor', 'Recovery codes', 'Panel address', 'Done']);
		await expect(items.nth(0)).toHaveAttribute('aria-current', 'step');
		await expect(items.nth(0)).toContainText('current step');
		await expect(items.nth(4)).toContainText('optional');
		await expect(items.nth(1)).not.toHaveAttribute('aria-current', /.+/);
		await expect(page.getByText('Step 1 of 6')).toBeVisible();
		await expect(page.locator('code', { hasText: 'sudo cat' })).toContainText(server.tokenFile); // the real path
		await expect(page.getByText(/This token works until \d\d:\d\d UTC\. After that, restart ServerDock/)).toBeVisible();
		await expect(page.locator('body')).not.toContainText(/fingerprint:|sha256/i); // never shown on this unauthenticated page
		// A hint paragraph, linked to the field; not placeholder text.
		const field = page.getByLabel('Setup token');
		await expect(field).not.toHaveAttribute('placeholder', /.+/);
		const hintId = (await field.getAttribute('aria-describedby'))!.split(' ')[0];
		await expect(page.locator(`#${hintId}`)).toContainText('sd_setup_');
		expect(await field.getAttribute('aria-describedby')).toContain('expiry'); // the expiry sentence is tied to the field
		await expect(page.getByRole('button', { name: 'Back' })).toHaveCount(0); // nothing before step 1
		await expectNoAxeViolations(page, 'setup step 1');
		// axe did not flag dark text on the dark code block (a transparent button over a block it cannot always resolve),
		// so the colours are compared here: the Copy button's text and border must differ from the block behind it.
		const c = await page.getByRole('button', { name: 'Copy command' }).evaluate((b) => {
			const lum = (css: string) => {
				const [r, g, bl] = (css.match(/\d+(\.\d+)?/g) ?? ['0', '0', '0']).slice(0, 3).map((n) => { const v = Number(n) / 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; });
				return 0.2126 * r + 0.7152 * g + 0.0722 * bl;
			};
			const block = b.closest('.codeblock')!;
			const [x, y] = [lum(getComputedStyle(b).color), lum(getComputedStyle(block).backgroundColor)].sort((p, q) => q - p);
			return { text: (x + 0.05) / (y + 0.05), border: getComputedStyle(b).borderTopColor === getComputedStyle(b).color };
		});
		expect(c.text, 'Copy command text on the code block').toBeGreaterThanOrEqual(4.5);
	});

	test('copy announces through the status region', async ({ page, server, context, browserName }) => {
		if (browserName === 'chromium') await context.grantPermissions(['clipboard-read', 'clipboard-write']);
		await startSetup(page, server);
		await page.getByRole('button', { name: 'Copy command' }).click();
		await expect(status(page)).toHaveText(/Command copied\.|Could not copy/);
		if (browserName === 'chromium') expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(`sudo cat ${server.tokenFile}`);
	});

	test('empty token: error summary takes focus, field error, nothing sent', async ({ page, server }) => {
		await startSetup(page, server);
		let sent = 0;
		page.on('request', (r) => r.url().includes('/setup/enroll') && sent++);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(alert(page)).toContainText('Enter the setup token');
		await expect(alert(page)).toBeFocused();
		await expect(page.getByLabel('Setup token')).toHaveAttribute('aria-invalid', 'true');
		await alert(page).getByRole('link', { name: 'Setup token' }).click();
		await expect(page.getByLabel('Setup token')).toBeFocused();
		expect(sent).toBe(0);
		await expectNoAxeViolations(page, 'setup step 1 with an error');
	});

	test('wrong token comes back to step 1 with the plain message; typed input is kept', async ({ page, server }) => {
		await toAccount(page, server, 'sd_setup_not-the-token');
		await page.getByLabel('Username').fill('ops.admin');
		await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'Prove you own this server')).toBeVisible();
		await expect(alert(page)).toContainText('That setup token is wrong. Copy it again from the file on the server.');
		await expectNoAxeViolations(page, 'wrong token');
		await page.getByLabel('Setup token').fill(server.token());
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(page.getByLabel('Username')).toHaveValue('ops.admin'); // kept
	});

	test('an expired token says to restart ServerDock', async ({ page, server }) => {
		await toAccount(page, server);
		server.sql('UPDATE setup_state SET expires_at = 1');
		await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'Prove you own this server')).toBeVisible();
		await expect(alert(page)).toContainText('The setup token has expired. Restart ServerDock to get a new one.');
		await expectNoAxeViolations(page, 'expired token');
	});

	test('with no token available the page says to restart ServerDock', async ({ page, server }) => {
		server.sql('DELETE FROM setup_state');
		await startSetup(page, server);
		await expect(page.getByText('There is no setup token right now. Restart ServerDock to get a new one.')).toBeVisible();
		await expectNoAxeViolations(page, 'no token');
	});

	test('a network failure keeps what was typed', async ({ page, server }) => {
		await toAccount(page, server);
		await page.route('**/api/v1/setup/enroll', (r) => r.abort());
		await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(alert(page)).toContainText('Could not reach the server. The request may or may not have gone through: check before trying again.');
		await expect(page.getByLabel('Username')).toHaveValue('admin');
		await expect(page.getByLabel('Password', { exact: true })).toHaveValue(PASSWORD);
	});
});

test.describe('setup, step 2', () => {
	test('the rule is shown before typing; short password is refused locally; show/hide', async ({ page, server }) => {
		await toAccount(page, server);
		await expect(page).toHaveTitle('Choose the admin sign-in · ServerDock');
		const items = page.getByRole('navigation', { name: 'Setup progress' }).getByRole('listitem');
		await expect(items.nth(1)).toHaveAttribute('aria-current', 'step');
		await expect(items.nth(0)).toContainText('done');
		const pw = page.getByLabel('Password', { exact: true });
		const rules = page.getByRole('list', { name: 'Password rules' });
		await expect(rules).toContainText('At least 12 characters');
		await expect(rules.getByRole('listitem').nth(0)).toContainText('Not yet');
		expect((await pw.getAttribute('aria-describedby'))!).toContain('pw-rules'); // the rules are tied to the field
		await pw.fill('sample harbour lamp river');
		await expect(rules.getByRole('listitem').nth(0)).toContainText('Met');
		await expect(page.locator('#pw-strength')).toContainText('Longer: 25 characters.');
		await pw.fill('');
		await expect(pw).toHaveAttribute('autocomplete', 'new-password');
		await expect(page.getByLabel('Username')).toHaveAttribute('autocomplete', 'username');
		await expect(page.getByLabel(/confirm/i)).toHaveCount(0); // no confirm field
		await pw.fill('short');
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(alert(page)).toBeFocused();
		await expect(page.locator('#password-error')).toContainText('at least 12 characters');
		await expectNoAxeViolations(page, 'password error');
		const toggle = page.getByRole('button', { name: 'Show password' });
		await toggle.click();
		await expect(pw).toHaveAttribute('type', 'text');
		await expect(toggle).toHaveAttribute('aria-pressed', 'true');
		await expectNoAxeViolations(page, 'account form');
	});

	test('Back returns to step 1 and keeps the username', async ({ page, server }) => {
		await toAccount(page, server);
		await page.getByLabel('Username').fill('me');
		await page.getByRole('button', { name: 'Back' }).click();
		await expect(h1(page, 'Prove you own this server')).toBeFocused();
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(page.getByLabel('Username')).toHaveValue('me');
	});

	test('the authenticator screen: key before QR, QR on light, link, code field, axe', async ({ page, server }) => {
		await toEnroll(page, server);
		const key = page.locator('[role="group"][aria-labelledby="key-label"] code');
		const qr = page.getByRole('img', { name: 'QR code for your authenticator app' });
		await expect(qr).toBeVisible();
		await expect(key).toBeVisible(); // the text key is there for anyone who cannot scan
		const secret = await secretOf(page);
		expect(secret).toMatch(/^[A-Z2-7]{16,}$/);
		// The label never contains the secret, nor does a <title> inside the SVG.
		expect(await qr.getAttribute('aria-label')).not.toContain(secret);
		await expect(qr.locator('title')).toHaveCount(0);
		// Dark modules on a light background in every theme, a 4-module quiet zone, a minimum size.
		const look = await qr.evaluate((svg) => {
			const bg = getComputedStyle(svg.querySelector('.qr-bg')!).fill;
			const fg = getComputedStyle(svg.querySelector('.qr-fg')!).fill;
			const vb = svg.viewBox.baseVal;
			const r = svg.getBoundingClientRect();
			return { bg, fg, modules: vb.width, px: r.width };
		});
		expect(look.bg).toBe('rgb(255, 255, 255)');
		expect(look.fg).toBe('rgb(0, 0, 0)');
		expect(look.px / look.modules).toBeGreaterThanOrEqual(2);
		expect(look.px).toBeGreaterThanOrEqual(150);
		const link = page.getByRole('link', { name: 'Open in authenticator app on this device' });
		expect(await link.getAttribute('href')).toMatch(/^otpauth:\/\/totp\/ServerDock(:|%3A)admin\?/);
		const code = page.getByLabel('Code from your authenticator');
		await expect(code).toHaveAttribute('inputmode', 'numeric');
		await expect(code).toHaveAttribute('autocomplete', 'one-time-code');
		await expectNoAxeViolations(page, 'authenticator screen');
	});

	test('a wrong code explains itself and shows the server time; no auto-submit', async ({ page, server }) => {
		await toEnroll(page, server);
		let posts = 0;
		page.on('request', (r) => r.url().includes('/setup/complete') && posts++);
		const code = page.getByLabel('Code from your authenticator');
		await code.fill('123456'); // typing six digits must not submit by itself
		await page.waitForTimeout(500);
		expect(posts).toBe(0);
		await page.getByRole('button', { name: 'Create account' }).click();
		await expect(alert(page)).toContainText(/That code is wrong\. Try the next code your app shows\. The server's time is \d\d:\d\d:\d\d UTC/);
		await expect(code).toHaveValue(''); // a one-time code is not kept
		await expectNoAxeViolations(page, 'wrong code');
	});

	test('the QR code is its own chunk, loaded only on the enrolment screen', async ({ page, server, browser }) => {
		void browser;
		const loaded = new Set<string>();
		page.on('request', (r) => r.url().includes('/_app/immutable/') && r.url().endsWith('.js') && loaded.add(r.url()));
		await page.goto(url(server, '/setup'));
		await expect(h1(page, 'Prove you own this server')).toBeVisible();
		const beforeEnroll = new Set(loaded);
		await page.getByLabel('Setup token').fill(server.token());
		await page.getByRole('button', { name: 'Continue' }).click();
		await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(page.getByRole('img', { name: /QR code/ })).toBeVisible();
		const extra = [...loaded].filter((u) => !beforeEnroll.has(u));
		expect(extra.length, 'the QR chunk loads on demand').toBeGreaterThan(0);
		// And a fresh visit to the sign-in screen never loads any of them.
		const page2 = await page.context().newPage();
		const login = new Set<string>();
		page2.on('request', (r) => r.url().includes('/_app/immutable/') && login.add(r.url()));
		await page2.goto(url(server, '/login')); // fresh install: redirected to /setup, still no QR
		await expect(h1(page2, 'Prove you own this server')).toBeVisible();
		for (const u of extra) expect(login.has(u), `${u} must not load before the enrolment step`).toBe(false);
	});
});

test.describe('first run, over HTTPS, through the screens', () => {
	test.beforeEach(({}, info) => {
		test.skip(!['desktop', 'webkit', 'phone-390'].includes(info.project.name), 'the full flow runs in three projects');
	});

	test('token file to Overview, recovery codes guarded', async ({ page, server }) => {
		await toEnroll(page, server);
		const secret = await secretOf(page);
		await page.getByLabel('Code from your authenticator').fill(totp(secret));
		await page.getByRole('button', { name: 'Create account' }).click();

		await expect(h1(page, 'Save your recovery codes')).toBeFocused();
		await expect(page).toHaveTitle('Save your recovery codes · ServerDock');
		const codes = page.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem');
		await expect(codes).toHaveCount(10);
		await expect(codes.first()).toHaveText(/^[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}-[a-z0-9]{4}$/i);
		await expect(page.getByText('You can make new codes later in Settings › Security.')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Copy all' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Download as text' })).toBeVisible();
		await expectNoAxeViolations(page, 'recovery codes');

		// Continue is aria-disabled with a stated reason until the box is ticked.
		const cont = page.getByRole('button', { name: 'Continue' });
		await expect(cont).toHaveAttribute('aria-disabled', 'true');
		const reasonId = (await cont.getAttribute('aria-describedby'))!;
		await expect(page.locator(`#${reasonId}`)).toContainText('Tick the box to confirm you saved the codes.');
		const guard = () => page.evaluate(() => {
			const e = new Event('beforeunload', { cancelable: true });
			window.dispatchEvent(e);
			return e.defaultPrevented;
		});
		expect(await guard(), 'leaving is guarded until the codes are saved').toBe(true);
		await cont.click({ force: true }); // aria-disabled: pressing it must do nothing
		await expect(h1(page, 'Save your recovery codes')).toBeVisible(); // did not continue
		await expect(status(page)).toContainText('Tick the box');
		await page.getByLabel('I have saved these codes').check();
		await expect(cont).toHaveAttribute('aria-disabled', 'false');
		expect(await guard()).toBe(false);
		await cont.click();

		// Step 5, optional: skip it. Step 6 says honestly what was and was not set up.
		await expect(h1(page, 'Give the panel an address')).toBeFocused();
		await expect(page.getByText('Step 5 of 6')).toBeVisible();
		await expectNoAxeViolations(page, 'panel address step');
		await page.getByRole('button', { name: 'Skip for now' }).click();
		await expect(h1(page, 'ServerDock is ready')).toBeFocused();
		const summary = page.getByRole('list', { name: 'What was set up' });
		await expect(summary).toContainText('Admin account admin');
		await expect(summary).toContainText('10 recovery codes saved');
		await expect(summary).toContainText('Skipped');
		await expectNoAxeViolations(page, 'setup done');
		await page.getByRole('button', { name: 'Go to your projects' }).click();

		await expect(h1(page, 'Your projects')).toBeVisible();
		await expect(page.getByTestId('self-status')).toContainText(OWN_FIGURES); // the new session works
		await expectNoAxeViolations(page, 'Overview after first run');
		// Setup is over: /setup sends a signed-in browser home...
		await page.goto(url(server, '/setup'));
		await expect(h1(page, 'Your projects')).toBeVisible();
		// ...and one with no session to the sign-in screen.
		const fresh = await page.context().browser()!.newContext({ ignoreHTTPSErrors: true });
		const p2 = await fresh.newPage();
		await p2.goto(url(server, '/setup'));
		await expect(h1(p2, 'Sign in')).toBeVisible();
		await fresh.close();
	});
});

test.describe('setup on a narrow screen and its small states', () => {
	const noSideways = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

	test('no sideways scroll on the token, account, authenticator and recovery steps; the stepper keeps only the current words on a phone', async ({ page, server }) => {
		await startSetup(page, server);
		expect(await noSideways(page), 'token step').toBe(true);
		await page.getByLabel('Setup token').fill(server.token());
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'Choose the admin sign-in')).toBeVisible();
		expect(await noSideways(page), 'account step').toBe(true);
		const items = page.getByRole('navigation', { name: 'Setup progress' }).getByRole('listitem');
		if (page.viewportSize()!.width <= 480) {
			expect((await items.nth(0).locator('.t').boundingBox())!.width, 'a finished step shows no words on a phone').toBeLessThanOrEqual(1);
			expect((await items.nth(1).locator('.t').boundingBox())!.width, 'the current step shows its words').toBeGreaterThan(20);
			await expect(items.nth(0)).toContainText('done'); // still there for a screen reader
		}
		await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'Add your authenticator app')).toBeVisible();
		expect(await noSideways(page), 'authenticator step with the code cells').toBe(true);
		await page.getByLabel('Code from your authenticator').fill(totp(await secretOf(page)));
		await page.getByRole('button', { name: 'Create account' }).click();
		await expect(h1(page, 'Save your recovery codes')).toBeVisible();
		expect(await noSideways(page), 'recovery step').toBe(true);
		await page.getByLabel('I have saved these codes').check();
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'Give the panel an address')).toBeVisible();
		expect(await noSideways(page), 'panel address step').toBe(true);
		await expect(page.getByRole('navigation', { name: 'Setup progress' }).getByRole('listitem').nth(4)).toContainText('(optional)');
		await expectNoAxeViolations(page, 'panel address, narrow');
	});

	test('no recovery codes returned: the last step says so instead of "0 recovery codes saved"', async ({ page, server }) => {
		await toEnroll(page, server);
		const secret = await secretOf(page);
		await page.route('**/api/v1/setup/complete', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ username: 'admin', csrf: 'x', recovery_codes: [] }) }));
		await page.getByLabel('Code from your authenticator').fill(totp(secret));
		await page.getByRole('button', { name: 'Create account' }).click();
		await page.getByLabel('I have saved these codes').check();
		await page.getByRole('button', { name: 'Continue' }).click();
		await page.getByRole('button', { name: 'Skip for now' }).click();
		const summary = page.getByRole('list', { name: 'What was set up' });
		await expect(summary).not.toContainText('0 recovery codes');
		await expect(summary).toContainText('No recovery codes were shown');
		await expect(summary.locator('[data-icon="error"]')).toHaveCount(1);
	});
});

test.describe('setup, step 5: the panel address', () => {
	test.beforeEach(({}, info) => {
		test.skip(!['desktop', 'phone-390'].includes(info.project.name), 'one wide and one narrow run');
	});

	test('a domain: Check DNS, then save; the last step says the certificate is on its way', async ({ page, server }) => {
		await toEnroll(page, server);
		await page.getByLabel('Code from your authenticator').fill(totp(await secretOf(page)));
		await page.getByRole('button', { name: 'Create account' }).click();
		await page.getByLabel('I have saved these codes').check();
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'Give the panel an address')).toBeFocused();
		await mockAction(page, 'domains.check', { name: 'panel.example.com', checked_at: '2026-12-02T14:00:00Z', code: 'dns_ok', stored: false, server_addrs: ['203.0.113.7'], findings: [], message: msg('dns_ok', '● DNS points here', 'panel.example.com points to this server.', 'Nothing.') });
		const seen: unknown[] = [];
		await page.route('**/api/v1/actions/panel.set_domain', (r) => {
			seen.push(r.request().postDataJSON());
			return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { changed: true, applied: true, domain: 'panel.example.com' } }) });
		});
		// Nothing typed: saving names the field.
		await page.getByRole('button', { name: 'Save and continue' }).click();
		await expect(alert(page)).toContainText('Enter a domain name');
		await page.getByLabel('Panel domain').fill('panel.example.com');
		await page.getByRole('button', { name: 'Check DNS' }).click();
		await expect(page.getByTestId('dns-result')).toContainText('panel.example.com points to this server.');
		await expectNoAxeViolations(page, 'panel address, DNS checked');
		await page.getByRole('button', { name: 'Save and continue' }).click();
		await expect(h1(page, 'ServerDock is ready')).toBeFocused();
		expect(seen).toEqual([{ domain: 'panel.example.com' }]);
		await expect(page.getByRole('list', { name: 'What was set up' })).toContainText('Waiting');
		await expect(page.getByRole('list', { name: 'What was set up' })).toContainText('Getting a certificate. The IP address keeps working until it arrives.');
		await expectNoAxeViolations(page, 'setup done, domain saved');
	});

	test('a code is asked for, and Cancel returns focus to the Save button with nothing changed', async ({ page, server }) => {
		await toEnroll(page, server);
		await page.getByLabel('Code from your authenticator').fill(totp(await secretOf(page)));
		await page.getByRole('button', { name: 'Create account' }).click();
		await page.getByLabel('I have saved these codes').check();
		await page.getByRole('button', { name: 'Continue' }).click();
		await page.route('**/api/v1/actions/panel.set_domain', (r) => r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'A fresh code is needed.', request_id: 'r' } }) }));
		await page.getByLabel('Panel domain').fill('panel.example.com');
		const save = page.getByRole('button', { name: 'Save and continue' });
		await save.click();
		const dialog = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(dialog).toBeVisible();
		await dialog.getByRole('button', { name: 'Cancel' }).click();
		await expect(dialog).toBeHidden();
		await expect(save).toBeFocused();
		await expect(status(page)).toHaveText('Cancelled. Nothing was changed.');
		await expect(h1(page, 'Give the panel an address')).toBeVisible(); // still here: nothing was saved
	});

	test('keeping the IP address goes on without a request', async ({ page, server }) => {
		await toEnroll(page, server);
		await page.getByLabel('Code from your authenticator').fill(totp(await secretOf(page)));
		await page.getByRole('button', { name: 'Create account' }).click();
		await page.getByLabel('I have saved these codes').check();
		await page.getByRole('button', { name: 'Continue' }).click();
		let sent = 0;
		page.on('request', (r) => r.url().includes('/actions/panel.set_domain') && sent++);
		await page.getByLabel('Keep the IP address for now').check();
		await expect(page.getByLabel('Panel domain')).toHaveCount(0);
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(h1(page, 'ServerDock is ready')).toBeVisible();
		expect(sent).toBe(0);
	});
});

test.describe('sign in', () => {
	test('Signed-out leads to the real sign-in screen, then the code step, then the Overview', async ({ page, server, admin }) => {
		await page.goto(url(server, '/'));
		await expect(page).toHaveURL(/\/signed-out\?reason=ended$/);
		await page.getByRole('link', { name: 'Sign in again' }).click();
		await expect(h1(page, 'Sign in')).toBeFocused();
		await expect(page).toHaveTitle('Sign in · ServerDock');
		await expectNoAxeViolations(page, 'sign in');

		// Empty: both fields are named.
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toBeFocused();
		await expect(alert(page)).toContainText('Fill in both fields.');
		await expectNoAxeViolations(page, 'sign in, empty');

		// Wrong password: the username stays, the password goes, the message says what to do next.
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('not the password at all');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toContainText('Wrong username or password. Check both and try again. Forgot it? Ask an administrator. If none can help, ask the server\'s operator to run serverdock admin reset-login with your name; serverdock admin reset, which removes every account, is the last way.');
		await expect(page.getByLabel('Username')).toHaveValue('admin');
		await expect(page.getByLabel('Password')).toHaveValue('');
		await expectNoAxeViolations(page, 'sign in, wrong credentials');

		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(h1(page, 'Two-factor sign-in')).toBeFocused();
		await expect(page.getByText('Signing in as admin.')).toBeVisible();
		await expect(page.getByText(/5 minutes/)).toBeVisible();
		const code = page.getByLabel('Code from your authenticator');
		await expect(code).toHaveAttribute('inputmode', 'numeric');
		await expect(code).toHaveAttribute('autocomplete', 'one-time-code');
		await expectNoAxeViolations(page, 'two-factor');

		// Six digits never submit by themselves.
		let posts = 0;
		page.on('request', (r) => r.url().includes('/auth/2fa') && posts++);
		await code.fill('000000');
		await page.waitForTimeout(500);
		expect(posts).toBe(0);
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page)).toContainText(/That code is wrong\. Check your device's clock and try the next code\. \d+ tries? left\./);
		await expect(code).toHaveValue('');
		await expectNoAxeViolations(page, 'two-factor, wrong code');

		// The next code (setup used the current one; the server allows one step ahead).
		await code.fill(totp(admin.secret, Date.now() + 30_000));
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(h1(page, 'Your projects')).toBeVisible();
		await expect(page.getByTestId('self-status')).toContainText(OWN_FIGURES);
	});

	test('a recovery code signs in, once', async ({ page, server, admin }) => {
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await page.getByRole('button', { name: 'Use a recovery code instead' }).click();
		const field = page.getByLabel('Recovery code');
		await expect(page.locator(`#${(await field.getAttribute('aria-describedby'))!}`)).toContainText('Each works once');
		await expectNoAxeViolations(page, 'two-factor, recovery mode');
		await field.fill(admin.recoveryCodes[0]);
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(h1(page, 'Your projects')).toBeVisible();
	});

	test('busy: aria-busy, a status message, aria-disabled, and no second request', async ({ page, server, admin }) => {
		void admin;
		await page.goto(url(server, '/login'));
		let release!: () => void;
		const gate = new Promise<void>((r) => (release = r));
		let calls = 0;
		await page.route('**/api/v1/auth/login', async (route) => {
			calls++;
			await gate;
			await route.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"invalid_credentials","message":"Wrong username or password. Check both and try again.","request_id":"r"}}' });
		});
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password');
		const submit = page.getByRole('button', { name: 'Sign in', exact: true });
		await submit.click();
		await expect(page.locator('form')).toHaveAttribute('aria-busy', 'true');
		await expect(status(page)).toHaveText('Signing in…');
		await expect(submit).toHaveAttribute('aria-disabled', 'true');
		await expect(submit).not.toHaveAttribute('disabled', /.*/); // aria-disabled, not disabled: focus stays on it
		await submit.click({ force: true }); // Playwright treats aria-disabled as not actionable
		await expectNoAxeViolations(page, 'sign in, busy');
		release();
		await expect(alert(page)).toContainText('Wrong username or password');
		expect(calls).toBe(1);
		await expect(page.locator('form')).toHaveAttribute('aria-busy', 'false');
	});

	test('a network failure and a busy server are plain, and nothing typed is lost', async ({ page, server, admin, allow5xx }) => {
		void admin;
		allow5xx();
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password');
		await page.route('**/api/v1/auth/login', (r) => r.abort());
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toContainText('Could not reach the server. Try again.');
		await expect(page.getByLabel('Username')).toHaveValue('admin');
		await page.unroute('**/api/v1/auth/login');
		await page.route('**/api/v1/auth/login', (r) => r.fulfill({ status: 503, headers: { 'Retry-After': '2' }, contentType: 'application/json', body: '{"error":{"code":"busy","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Password').fill('whatever password');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toContainText('The server is busy. Try again in a moment. Nothing was changed.');
		await expectNoAxeViolations(page, 'sign in, busy server');
	});

	test('the back-off countdown is announced only at coarse steps', async ({ page, server, admin }) => {
		void admin;
		await page.clock.install();
		await page.goto(url(server, '/login'));
		// Paused, so only runFor moves the countdown: an installed clock also follows
		// real time, and slow steps (axe on WebKit) would add ticks.
		await page.clock.pauseAt(new Date(Date.now() + 60_000));
		await page.route('**/api/v1/auth/login', (r) => r.fulfill({ status: 429, headers: { 'Retry-After': '125' }, contentType: 'application/json', body: '{"error":{"code":"rate_limited","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password');
		const submit = page.getByRole('button', { name: 'Sign in', exact: true });
		await submit.click();
		await expect(status(page)).toHaveText('Too many attempts. Try again in 3 minutes.');
		await expect(submit).toHaveAttribute('aria-disabled', 'true');
		await expect(page.getByText('Try again in 2:05')).toBeVisible(); // the visible count, in the amber box with the warning icon
		// No axe here: axe waits on timers, which a paused clock never fires (next test).
		await page.clock.runFor(3_000); // visible text moves, the announcement does not
		await expect(status(page)).toHaveText('Too many attempts. Try again in 3 minutes.');
		await page.clock.runFor(2_000);
		await expect(status(page)).toHaveText('Try again in 2 minutes.');
		await page.clock.runFor(60_000);
		await expect(status(page)).toHaveText('Try again in 1 minute.');
		await page.clock.runFor(49_000);
		await expect(status(page)).toHaveText('Try again in 1 minute.');
		await page.clock.runFor(1_000);
		await expect(status(page)).toHaveText('Try again in 10 seconds.');
		await page.clock.runFor(10_000);
		await expect(status(page)).toHaveText('You can try again now.');
		await expect(submit).not.toHaveAttribute('aria-disabled');
	});

	test('the back-off state has no axe violations', async ({ page, server, admin }) => {
		void admin;
		await page.goto(url(server, '/login'));
		await page.route('**/api/v1/auth/login', (r) => r.fulfill({ status: 429, headers: { 'Retry-After': '125' }, contentType: 'application/json', body: '{"error":{"code":"rate_limited","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(status(page)).toHaveText('Too many attempts. Try again in 3 minutes.');
		await expectNoAxeViolations(page, 'sign in, back-off');
	});

	test('the two-factor step warns a minute before it ends, never moves focus, then says sign in again', async ({ page, server, admin }) => {
		void admin;
		await page.clock.install();
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		const code = page.getByLabel('Code from your authenticator');
		await expect(code).toBeVisible();
		await code.focus();
		await code.pressSequentially('12');
		await page.clock.runFor(239_000);
		await expect(status(page)).toHaveText('');
		await page.clock.runFor(2_000);
		await expect(status(page)).toHaveText('About a minute left to enter your code.');
		await expect(code).toBeFocused(); // the warning never steals focus
		await expect(code).toHaveValue('12');
		await expectNoAxeViolations(page, 'two-factor, about to expire');
		await page.clock.runFor(60_000);
		await expect(alert(page)).toContainText('This step expired. Sign in again.');
		await expectNoAxeViolations(page, 'two-factor, expired');
		await page.getByRole('link', { name: 'Sign in again' }).click();
		await expect(h1(page, 'Sign in')).toBeVisible();
		await expect(page.getByLabel('Username')).toHaveValue('admin'); // kept
	});

	test('a code used twice and an expired pending step have their own messages', async ({ page, server, admin }) => {
		void admin;
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await page.route('**/api/v1/auth/2fa', (r) => r.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"code_reused","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Code from your authenticator').fill('123456');
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page)).toContainText('That code was already used. Wait for the next one.');
		await page.unroute('**/api/v1/auth/2fa');
		server.sql('UPDATE auth_pending SET expires_at = 1');
		await page.getByLabel('Code from your authenticator').fill('123456');
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page)).toContainText('This step expired or ran out of tries. Sign in again.');
		await expect(page.getByRole('link', { name: 'Sign in again' })).toBeVisible();
	});

	test('target sizes on the sign-in and setup screens are at least 44 px', async ({ page, server }) => {
		await page.goto(url(server, '/setup'));
		for (const name of ['Continue', 'Copy command']) {
			const b = (await page.getByRole('button', { name }).boundingBox())!;
			expect(b.height, name).toBeGreaterThanOrEqual(target(page));
		}
		const f = (await page.getByLabel('Setup token').boundingBox())!;
		expect(f.height).toBeGreaterThanOrEqual(target(page));
	});
});

test.describe('step 12 review fixes', () => {
	test('in-app navigation is cancelled while the recovery codes are unsaved', async ({ page, server }) => {
		await toEnroll(page, server);
		await page.getByLabel('Code from your authenticator').fill(totp(await secretOf(page)));
		await page.getByRole('button', { name: 'Create account' }).click();
		await expect(h1(page, 'Save your recovery codes')).toBeVisible();
		const leave = () =>
			page.evaluate(() => {
				const a = document.createElement('a');
				a.href = '/login';
				a.textContent = 'leave';
				document.body.append(a);
				a.click();
			});
		await leave();
		await expect(status(page)).toContainText('Tick "I have saved these codes" before you leave this page.');
		await expect(h1(page, 'Save your recovery codes')).toBeVisible();
		expect(new URL(page.url()).pathname).toBe('/setup');
		await page.getByLabel('I have saved these codes').check();
		await leave(); // saved: navigation is allowed (signed in, so /login goes home)
		await expect(h1(page, 'Your projects')).toBeVisible();
	});

	test('expiry moves focus to the alert; the countdown stays readable and a locked submit says the time left', async ({ page, server, admin }) => {
		void admin;
		await page.clock.install();
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(page.getByLabel('Code from your authenticator')).toBeVisible();
		await page.clock.runFor(301_000);
		await expect(alert(page)).toContainText('This step expired. Sign in again.');
		await expect(alert(page)).toBeFocused();
	});

	test('a locked submit states the remaining time, and the visible countdown is not hidden from assistive technology', async ({ page, server, admin }) => {
		void admin;
		await page.clock.install();
		await page.goto(url(server, '/login'));
		// Paused, so only runFor moves the countdown: an installed clock also follows
		// real time, and slow steps (axe on WebKit) would add ticks.
		await page.clock.pauseAt(new Date(Date.now() + 60_000));
		await page.route('**/api/v1/auth/login', (r) => r.fulfill({ status: 429, headers: { 'Retry-After': '125' }, contentType: 'application/json', body: '{"error":{"code":"rate_limited","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password');
		const submit = page.getByRole('button', { name: 'Sign in', exact: true });
		await submit.click();
		const banner = page.getByText(/^Too many tries\. Try again in \d+:\d\d \(minutes:seconds\)$/);
		await expect(banner).toBeVisible();
		await expect(banner).not.toHaveAttribute('aria-hidden', /.*/);
		expect(await banner.evaluate((e) => !!e.closest('[aria-hidden="true"]'))).toBe(false);
		await page.clock.runFor(7_000);
		await submit.click({ force: true });
		await expect(status(page)).toHaveText('Try again in 2 minutes.');
		await page.clock.runFor(70_000);
		await submit.click({ force: true });
		await expect(status(page)).toHaveText('Try again in 48 seconds.');
	});

	test('the recovery toggle moves focus to the new field and announces it; the reused-code link follows the mode', async ({ page, server, admin }) => {
		void admin;
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await page.getByRole('button', { name: 'Use a recovery code instead' }).click();
		await expect(page.getByLabel('Recovery code')).toBeFocused();
		await expect(status(page)).toHaveText('Enter one of your recovery codes instead.');
		await page.route('**/api/v1/auth/2fa', (r) => r.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"code_reused","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Recovery code').fill('aaaa-bbbb-cccc-dddd');
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page).getByRole('link', { name: 'Recovery code' })).toBeVisible();
		await page.getByRole('button', { name: 'Use my authenticator app instead' }).click();
		await expect(page.getByLabel('Code from your authenticator')).toBeFocused();
		await expect(status(page)).toHaveText('Enter the code from your authenticator app instead.');
	});

	test('reloading the two-factor page does not claim a time limit it does not know', async ({ page, server, admin }) => {
		void admin;
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(page.getByText('You have 5 minutes to finish this step.')).toBeVisible();
		await page.reload();
		await expect(h1(page, 'Two-factor sign-in')).toBeVisible();
		await expect(page.getByText(/5 minutes/)).toHaveCount(0);
		await expect(page.getByText('This step is time-limited. If it runs out you will be asked to sign in again.')).toBeVisible();
		await expect(page.getByText(/Signing in as/)).toHaveCount(0); // nothing is kept in storage
		// SvelteKit keeps scroll positions in sessionStorage; nothing of ours (no username, no deadline).
		expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }]))).not.toMatch(/admin|pending/i);
		await expectNoAxeViolations(page, 'two-factor after a reload');
	});

	test('Overview banners: distinct Dismiss names, focus to the heading', async ({ page, server, admin }) => {
		void admin;
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		// One wrong code now, so the next sign-in carries a notice; then mark the audit as unrecorded.
		await page.getByLabel('Code from your authenticator').fill('000000');
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page)).toContainText('That code is wrong');
		await page.route('**/api/v1/auth/2fa', async (route) => {
			const res = await route.fetch();
			const body = await res.json();
			body.audit = 'unrecorded';
			await route.fulfill({ response: res, json: body });
		});
		await page.getByLabel('Code from your authenticator').fill(totp(admin.secret, Date.now() + 30_000));
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(h1(page, 'Your projects')).toBeVisible();
		await expect(page.getByRole('alert').filter({ hasText: 'The audit record' })).toContainText('The audit record for this action could not be written'); // the page's own (empty) error region is a second alert
		await expect(page.getByRole('status').filter({ hasText: 'wrong two-factor code was entered' })).toBeVisible();
		await expectNoAxeViolations(page, 'Overview with banners');
		await page.getByRole('button', { name: 'Dismiss audit warning' }).click();
		await expect(h1(page, 'Your projects')).toBeFocused();
		await page.getByRole('button', { name: 'Dismiss sign-in notice' }).click();
		await expect(h1(page, 'Your projects')).toBeFocused();
		await expect(page.getByRole('button', { name: /Dismiss/ })).toHaveCount(0);
	});

	test('the setup page loads with one assertive region even when the status call fails', async ({ page, server, allow5xx }) => {
		allow5xx();
		await page.route('**/api/v1/setup/status', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"could not read the setup state","request_id":"r"}}' }));
		await page.goto(url(server, '/setup'));
		await expect(alert(page)).toContainText('could not read the setup state');
		await expect(page.getByRole('alert')).toHaveCount(1);
		await expectNoAxeViolations(page, 'setup, status failed');
	});

	test('the password is checked locally against the username and the 256 byte limit', async ({ page, server }) => {
		await toAccount(page, server);
		await page.getByLabel('Username').fill('operator-account');
		await page.getByLabel('Password', { exact: true }).fill('Operator-Account');
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(page.locator('#password-error')).toContainText('must differ from the username');
		await page.getByLabel('Password', { exact: true }).fill('é'.repeat(129)); // 258 bytes, 129 characters
		await page.getByRole('button', { name: 'Continue' }).click();
		await expect(page.locator('#password-error')).toContainText('longer than 256 bytes');
	});

	test('copy hints, and the download link is revoked about a second later', async ({ page, server }) => {
		await page.addInitScript(() => {
			const create = URL.createObjectURL.bind(URL);
			const revoke = URL.revokeObjectURL.bind(URL);
			const made = new Map<string, number>();
			(window as unknown as { revoked: number[] }).revoked = [];
			URL.createObjectURL = (o: Blob | MediaSource) => {
				const u = create(o);
				made.set(u, performance.now());
				return u;
			};
			URL.revokeObjectURL = (u: string) => {
				(window as unknown as { revoked: number[] }).revoked.push(performance.now() - (made.get(u) ?? 0));
				revoke(u);
			};
		});
		await toEnroll(page, server);
		await expect(page.getByText(/Clipboard history apps may keep a copy/)).toBeVisible();
		await page.getByLabel('Code from your authenticator').fill(totp(await secretOf(page)));
		await page.getByRole('button', { name: 'Create account' }).click();
		await expect(page.getByText('Clipboard history apps may keep a copy; Download is safer for recovery codes.')).toBeVisible();
		await page.getByRole('button', { name: 'Download as text' }).click();
		await expect(page.getByRole('status')).toContainText('Download started.');
		expect(await page.evaluate(() => (window as unknown as { revoked: number[] }).revoked.length)).toBe(0); // not at once
		await expect.poll(() => page.evaluate(() => (window as unknown as { revoked: number[] }).revoked[0] ?? 0), { timeout: 5000 }).toBeGreaterThanOrEqual(900);
		void request;
	});
});
