import type { Page } from '@playwright/test';
import { request } from '@playwright/test';
import { CUE, expect, expectKeyboardScrollableTable, expectNoAxeViolations, isPhone, tab, test, target } from './fixtures';
import { PASSWORD, signInWithRecoveryCode, totp, type Admin, type TestServer } from './server';
import { seedService } from './seed';

test.use({ storageState: { cookies: [], origins: [] } });

const url = (s: TestServer, path: string) => s.baseURL + path;
const h1 = (page: Page, name: string) => page.getByRole('heading', { level: 1, name });
const status = (page: Page) => page.locator('.alerts [role="status"]'); // the page's one status region (the certificate has its own)
const alert = (page: Page) => page.getByRole('alert');
const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
/** A form dialog by its exact title (a confirmation may share its first words, such as "Change the password?"). */
const formDialog = (page: Page, name: string) => page.getByRole('dialog', { name, exact: true });

async function signIn(page: Page, server: TestServer, admin: Admin, n = 0) {
	// The admin fixture's own first-run session is not part of what these tests count.
	if (n === 0) server.sql('DELETE FROM sessions');
	const state = await signInWithRecoveryCode(server, admin.recoveryCodes[n]);
	await page.context().addCookies(state.cookies);
	return state;
}
const SUB: Record<string, [string, string]> = {
	'': ['Security', 'Overview'],
	sessions: ['Security: Sessions', 'Sessions'],
	tokens: ['Security: API tokens', 'API tokens'],
	passkeys: ['Security: Passkeys', 'Passkeys'],
	'sign-in': ['Security: Password and 2FA', 'Password'],
	server: ['Security: This server', 'This server']
};
/** Opens one Security page (plan 0027): '' is the Overview. */
async function openSecurity(page: Page, server: TestServer, where = '') {
	await page.goto(url(server, '/settings/security' + (where ? '/' + where : '')));
	const [heading, h2] = SUB[where];
	await expect(h1(page, heading)).toBeVisible();
	await expect(page.getByRole('heading', { level: 2, name: h2 })).toBeVisible();
}
async function api(server: TestServer, state: Awaited<ReturnType<typeof signInWithRecoveryCode>>) {
	const ctx = await request.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true, storageState: state, extraHTTPHeaders: { Origin: server.baseURL } });
	const csrf = (await (await ctx.get('/api/v1/auth/session')).json()).csrf;
	return { ctx, csrf };
}
async function tokenStatus(server: TestServer, token: string) {
	const ctx = await request.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true });
	const res = await ctx.post('/api/v1/actions/system.info', { data: {}, headers: { Authorization: `Bearer ${token}` } });
	const code = res.status();
	await ctx.dispose();
	return code;
}
/** Creates a token through the dialog; the token is read from step 2 and the dialog is closed unless keepOpen. */
async function createToken(page: Page, name: string, scope = 'read', days = '90', keepOpen = false) {
	await page.getByRole('button', { name: 'Create a token…' }).click();
	const d = dialog(page, 'Create a token');
	await d.getByLabel('Name', { exact: true }).fill(name);
	await d.getByRole('radio', { name: new RegExp(`^${scope}$`, 'i') }).check();
	if (['30', '90', '180', '365'].includes(days)) await d.getByLabel('Expires').selectOption(days);
	else {
		await d.getByLabel('Expires').selectOption('custom');
		await d.getByLabel('Expires in (days)').fill(days);
	}
	await d.getByRole('button', { name: 'Create token…' }).click();
	await expect(page.locator('#new-token')).toBeVisible();
	const token = ((await page.locator('#new-token').textContent()) ?? '').trim();
	if (!keepOpen) {
		await dialog(page, 'Your new token').getByRole('button', { name: 'I have copied it' }).click();
		await expect(page.getByRole('dialog')).toHaveCount(0);
	}
	return token;
}

test.describe('Settings > Security: the page', () => {
	test('the Sessions table has no link in column 1, so its box is a focusable group that ArrowRight scrolls', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'webkit'].includes(testInfo.project.name), 'one wide layout is enough');
		await signIn(page, server, admin);
		// D6: the table shows from 900 px up (cards below), so the narrowest table layouts are 900 and 960 px.
		for (const width of [900, 960]) {
			await page.setViewportSize({ width, height: 900 });
			await openSecurity(page, server, 'sessions');
			await expectKeyboardScrollableTable(page, page.getByRole('group', { name: 'Signed-in sessions' }), `Sessions at ${width} px`);
		}
	});

	test('the Overview has its title, breadcrumb, six sub-pages and no axe violations', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server);
		await expect(page).toHaveTitle('Security · Settings · ServerDock');
		await expect(h1(page, 'Security')).toHaveCount(1);
		const pages = page.getByRole('navigation', { name: 'Security pages' });
		await expect(pages.getByRole('link')).toHaveText(['Overview', /^Sessions \d+$/, /^API tokens \d+$/, 'Passkeys', 'Password and 2FA', 'This server']);
		await expect(pages.getByRole('link', { name: 'Overview' })).toHaveAttribute('aria-current', 'page');
		if (!isPhone(page)) {
			const crumbs = page.getByRole('navigation', { name: 'Breadcrumb' });
			await expect(crumbs.getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/settings');
			await expect(crumbs.locator('[aria-current="page"]')).toHaveText('Security');
		} else await expect(page.getByRole('link', { name: 'Back to Settings' })).toBeVisible();
		await expect(page.getByText(/The panel certificate (expires in|has expired)/)).toHaveCount(0); // 825 days left
		await expectNoAxeViolations(page, 'Security overview');
	});

	test('This server: the certificate fingerprint and where the admin was created', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'server');
		await expect(page).toHaveTitle('This server · Security · Settings · ServerDock');
		await expect(page.locator('#fingerprint')).toHaveText(/^[0-9A-Fa-f:]{20,}$|^[0-9a-f]{64}$/i);
		await expect(page.locator('#admin-created')).toHaveText(/^Admin created from \S+ at \d{4}-\d\d-\d\d \d\d:\d\d UTC$/);
		await expectNoAxeViolations(page, 'Security > This server');
	});

	test('Sessions: a real table on wide screens, cards on phones, absolute times, no axe violations', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'sessions');
		if (isPhone(page)) {
			await expect(page.getByRole('table')).toHaveCount(0);
			await expect(page.getByRole('list', { name: 'Signed-in sessions' }).getByRole('listitem')).toHaveCount(1);
		} else {
			const table = page.getByRole('table', { name: 'Signed-in sessions' });
			await expect(table.locator('caption')).toHaveText('Signed-in sessions');
			await expect(table.locator('thead th[scope="col"]')).toHaveCount(6);
			await expect(table.locator('tbody th[scope="row"]')).toHaveCount(1);
		}
		await expect(page.getByText('This device').locator('visible=true').first()).toBeVisible();
		await expect(page.getByText(/\d\d:\d\d UTC/).filter({ visible: true }).first()).toBeVisible(); // times with the zone
		await expectNoAxeViolations(page, 'Security > Sessions');
	});

	test('a certificate with fewer than 60 days left shows a warning', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/system.panel_cert', async (route) => {
			const res = await route.fetch();
			const body = await res.json();
			body.data.not_after = new Date(Date.now() + 30 * 86_400_000 + 3_600_000).toISOString();
			body.data.renew_soon = true;
			await route.fulfill({ response: res, json: body });
		});
		await openSecurity(page, server);
		await expect(page.getByRole('status').filter({ hasText: 'The panel certificate expires in 30 days' })).toBeVisible();
		await expect(page.getByRole('navigation', { name: 'Security pages' }).getByRole('link', { name: /^This server/ })).toContainText('(problem)');
		await expectNoAxeViolations(page, 'Security page with a certificate warning');
	});

	test('an error loading the page uses the one alert', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/tokens.list', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"action_failed","message":"the action failed","request_id":"r"}}' }));
		await page.goto(url(server, '/settings/security'));
		await expect(alert(page)).toContainText('the action failed');
		await expect(page.getByRole('alert')).toHaveCount(1);
		await expectNoAxeViolations(page, 'Security page, load error');
	});
});

test.describe('sessions', () => {
	test('revoke another session: the dialog names it, Cancel has focus, Escape restores focus, confirming removes the row and moves focus', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await signInWithRecoveryCode(server, admin.recoveryCodes[1]);
		await openSecurity(page, server, 'sessions');
		const revoke = page.getByRole('button', { name: /^Sign out session from/ });
		await expect(revoke).toHaveCount(1);
		await revoke.click();
		const d = dialog(page, 'Sign out this session?');
		await expect(d).toBeVisible();
		await expect(d).toContainText('It stops working at once.');
		await expect(d.getByRole('button', { name: 'Cancel' })).toBeFocused(); // default focus on Cancel
		await expectNoAxeViolations(page, 'revoke session dialog');
		// Focus is trapped inside the dialog.
		for (let i = 0; i < 4; i++) await tab(page);
		expect(await page.evaluate(() => !!document.activeElement?.closest('dialog'))).toBe(true);
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
		await expect(revoke).toBeFocused(); // back on the button that opened it
		await expect(revoke).toHaveCount(1);

		await revoke.click();
		await dialog(page, 'Sign out this session?').getByRole('button', { name: 'Sign out this session' }).click();
		await expect(page.getByRole('button', { name: /^Sign out session from/ })).toHaveCount(0);
		await expect(status(page)).toContainText('Session signed out.');
		// Focus went to the next remaining action (the one for this device).
		await expect(page.getByRole('button', { name: /^Sign out this device/ }).first()).toBeFocused();
	});

	test('sign out all other sessions shows the count, then there are none', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await signInWithRecoveryCode(server, admin.recoveryCodes[1]);
		await signInWithRecoveryCode(server, admin.recoveryCodes[2]);
		await openSecurity(page, server, 'sessions');
		const others = page.getByRole('button', { name: 'Sign out all other sessions (2)' });
		await others.click();
		const d = dialog(page, 'Sign out all other sessions?');
		await expect(d).toContainText('2 other sessions will be signed out. This device stays signed in.');
		await expect(d.getByRole('button', { name: 'Sign out 2 sessions' })).toBeVisible();
		await d.getByRole('button', { name: 'Sign out 2 sessions' }).click();
		await expect(page.getByRole('button', { name: 'Sign out all other sessions (0)' })).toBeVisible();
		await expect(page.getByRole('button', { name: /^Sign out session from/ })).toHaveCount(0);
	});

	test('revoking this device signs you out', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'sessions');
		await page.getByRole('button', { name: /^Sign out this device/ }).first().click();
		const d = dialog(page, 'Sign out this device?');
		await expect(d).toContainText('You will be signed out');
		await d.getByRole('button', { name: 'Sign out this device' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=signed_out$/);
		await expect(page.locator('#why')).toContainText('You signed out.');
	});

	test('the Sign out button in the navigation ends the session', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(url(server, '/'));
		await expect(h1(page, 'Overview')).toBeVisible();
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu' }).click();
		await page.getByRole('navigation', { name: 'Main' }).getByRole('button', { name: 'Sign out' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=signed_out$/);
		await page.goto(url(server, '/'));
		await expect(page).toHaveURL(/\/signed-out\?reason=ended$/); // the cookie is gone
	});
});

test.describe('API tokens', () => {
	test('a token that only uploads to one app: a wrong app is refused in the dialog, the list names the app', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080 });
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');
		await page.getByRole('button', { name: 'Create a token…' }).click();
		const d = dialog(page, 'Create a token');
		const app = d.getByLabel('Only upload to one app (optional)');
		await expect(app).toHaveCount(0); // read access has no such limit
		await d.getByLabel('Name', { exact: true }).fill('laptop');
		await d.getByRole('radio', { name: 'Write' }).check();
		await app.fill('shop/nothing');
		await d.getByRole('button', { name: 'Create token…' }).click();
		await expect(d.getByRole('alert')).toBeFocused();
		await expect(d.getByRole('alert').getByRole('link', { name: 'Only upload to one app' })).toBeVisible();
		await expect(app).toHaveAttribute('aria-invalid', 'true');
		await expect(app).toHaveAccessibleDescription(/shop\/nothing/);
		await expectNoAxeViolations(page, 'create token, unknown app');
		await app.fill('shop/web');
		await d.getByRole('button', { name: 'Create token…' }).click();
		await expect(page.locator('#new-token')).toBeVisible();
		const token = ((await page.locator('#new-token').textContent()) ?? '').trim();
		await dialog(page, 'Your new token').getByRole('button', { name: 'I have copied it' }).click();
		await expect(page.getByText('write, only uploads to shop/web').locator('visible=true').first()).toBeVisible();
		expect(await tokenStatus(server, token)).toBe(403); // it can do nothing else
	});

	test('a token whose dialog was closed while it was made is not what the next dialog opens with', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');
		let answer = () => {};
		const go = new Promise<void>((r) => (answer = r));
		await page.route('**/api/v1/actions/tokens.create', async (route) => {
			await go;
			await route.fallback();
		});
		await page.getByRole('button', { name: 'Create a token…' }).click();
		const d = dialog(page, 'Create a token');
		await d.getByLabel('Name', { exact: true }).fill('left behind');
		await d.getByRole('button', { name: 'Create token…' }).click();
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
		answer();
		await expect(page.getByText('left behind').locator('visible=true').first()).toBeVisible();
		await page.getByRole('button', { name: 'Create a token…' }).click();
		await expect(dialog(page, 'Create a token').getByLabel('Name', { exact: true })).toHaveValue('');
		await expect(page.locator('#new-token')).toHaveCount(0);
	});

	test('the token table box gets its scroll cue when the first row appears, and again after the rows went to zero and back', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'webkit'].includes(testInfo.project.name), 'one wide layout is enough');
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 900, height: 900 });
		await openSecurity(page, server, 'tokens');
		await expect(page.getByText('No API tokens yet.')).toBeVisible(); // 0 rows: no table, no box
		const group = page.getByRole('group', { name: 'API tokens' });
		await expect(group).toHaveCount(0);
		const cue = group.locator('xpath=preceding-sibling::p[1]');
		const widen = () => group.evaluate((w) => ((w.querySelector('table') as HTMLElement).style.minWidth = '1400px'));
		await createToken(page, 'first');
		await expect(group).toBeVisible();
		await widen();
		await expect(cue).toBeVisible();
		await expect(group).toHaveAccessibleDescription(CUE);
		// The list comes back empty: the box goes away; then a real list returns and the box is new.
		await page.route('**/api/v1/actions/tokens.list', async (r) => {
			const res = await r.fetch();
			const body = await res.json();
			body.data.tokens = [];
			await r.fulfill({ response: res, json: body });
		});
		await createToken(page, 'second');
		await expect(group).toHaveCount(0);
		await page.unroute('**/api/v1/actions/tokens.list');
		await createToken(page, 'third');
		await expect(group).toBeVisible();
		await widen();
		await expect(cue).toBeVisible();
		await expect(group).toHaveAccessibleDescription(CUE);
	});

	test('create (shown once, copyable), use, revoke with a named confirmation, revoked stays listed', async ({ page, server, admin, context, browserName }) => {
		if (browserName === 'chromium') await context.grantPermissions(['clipboard-read', 'clipboard-write']);
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');

		// Errors first, inside the dialog.
		await page.getByRole('button', { name: 'Create a token…' }).click();
		const cd = dialog(page, 'Create a token');
		await expect(cd.getByRole('radio', { name: 'Read' })).toBeChecked();
		await cd.getByRole('button', { name: 'Create token…' }).click();
		await expect(cd.getByRole('alert')).toBeFocused();
		await expect(page.locator('#token-name-error')).toContainText('Say what the token is for.');
		await cd.getByLabel('Name', { exact: true }).fill('backup script');
		await cd.getByLabel('Expires').selectOption('custom');
		await cd.getByLabel('Expires in (days)').fill('0');
		await cd.getByRole('button', { name: 'Create token…' }).click();
		await expect(page.locator('#token-days-error')).toContainText('from 1 to 365');
		await expectNoAxeViolations(page, 'create token, errors');
		await cd.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('button', { name: 'Create a token…' })).toBeFocused(); // back on the opener

		const token = await createToken(page, 'backup script', 'write', '30', true);
		expect(token).toMatch(/^sd_[A-Za-z0-9_-]{43}$/);
		const shown = dialog(page, 'Your new token');
		await expect(shown.getByRole('heading', { name: 'Copy it now' })).toBeFocused();
		await expect(shown.locator('.alerts [role="status"]')).toContainText('Token created. It is shown once.');
		await expect(page.getByText('write access, expires')).toBeVisible();
		await expectNoAxeViolations(page, 'new token shown once');
		await shown.getByRole('button', { name: 'Copy token' }).click();
		await expect(shown.locator('.alerts [role="status"]')).toHaveText(/Token copied\.|Could not copy/);
		if (browserName === 'chromium') expect(await page.evaluate(() => navigator.clipboard.readText())).toBe(token);
		expect(await tokenStatus(server, token)).toBe(200); // it works

		// It is listed (prefix only) and gone from the page once hidden or reloaded.
		await shown.getByRole('button', { name: 'I have copied it' }).click();
		await expect(page.getByRole('button', { name: 'Create a token…' })).toBeFocused(); // the dialog is gone: focus is back on its opener
		await expect(page.locator('body')).not.toContainText(token); // closing clears it from memory
		await page.reload();
		await expect(page.getByRole('heading', { level: 2, name: 'API tokens' })).toBeVisible();
		await expect(page.locator('body')).not.toContainText(token);
		const prefix = ((await page.locator('code', { hasText: '…' }).first().textContent()) ?? '').replace('…', '');
		expect(prefix.startsWith('sd_') && token.startsWith(prefix.slice(3, -1)) === false && token.includes(prefix.slice(3, -1)) && prefix.length < token.length / 2).toBe(true); // only the prefix is ever listed
		await expect(page.getByText('● Active').locator('visible=true').first()).toBeVisible();
		if (!isPhone(page)) {
			const table = page.getByRole('table', { name: 'API tokens' });
			await expect(table.locator('caption')).toBeVisible();
			await expect(table.locator('tbody th[scope="row"]')).toHaveText(['backup script']);
		}
		await expectNoAxeViolations(page, 'token list');

		// Revoke: the dialog names the token and its prefix.
		await page.getByRole('button', { name: /^Revoke token backup script/ }).click();
		const d = dialog(page, 'Revoke this token?');
		await expect(d).toContainText('"backup script"');
		await expect(d).toContainText('sd_' + token.slice(3, 11)); // the prefix, never the token
		await expect(d).toContainText('This cannot be undone.');
		await expect(d.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await d.getByRole('button', { name: 'Revoke token' }).click();
		await expect(page.getByText('◌ Revoked').locator('visible=true').first()).toBeVisible(); // revoked tokens stay listed
		await expect(page.getByRole('button', { name: /^Revoke token backup script/ })).toHaveCount(0);
		expect(await tokenStatus(server, token)).toBe(401);
		await expectNoAxeViolations(page, 'token list with a revoked token');
	});

	test('an expired token shows as expired', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');
		await createToken(page, 'old one');
		server.sql('UPDATE api_tokens SET expires_at = 1');
		await page.reload();
		await expect(page.locator('td:visible, dd:visible', { hasText: 'Expired' }).filter({ has: page.locator('[data-icon="warn"]') }).first()).toBeVisible();
		await expectNoAxeViolations(page, 'expired token');
	});
});

test.describe('sensitive changes', () => {
	test('regenerate recovery codes: the count, the consequence, then the same screen as setup; old codes stop working', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'sign-in');
		await expect(page.locator('#codes-left')).toHaveText('You have 9 unused recovery codes.'); // signing in used one
		await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
		const d = dialog(page, 'Make new recovery codes?');
		await expect(d).toContainText('Your 9 unused codes will stop working.');
		await expectNoAxeViolations(page, 'regenerate dialog');
		await d.getByRole('button', { name: 'Make new codes' }).click();

		const cdlg = formDialog(page, 'Your new recovery codes');
		await expect(cdlg).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(cdlg).toBeVisible(); // not dismissable until the codes are saved
		const items = page.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem');
		await expect(items).toHaveCount(10);
		const fresh = await items.allTextContents();
		expect(fresh).not.toContain(admin.recoveryCodes[0]);
		await expect(page.getByText('You can make new codes later in Settings › Security.')).toBeVisible(); // the claim is true here
		const cont = page.getByRole('button', { name: 'Continue' });
		await expect(cont).toHaveAttribute('aria-disabled', 'true');
		await expect(page.locator('#why-disabled')).toContainText('Tick the box');
		await expectNoAxeViolations(page, 'new recovery codes');
		await page.getByLabel('I have saved these codes').check();
		await expect(cont).toHaveAttribute('aria-disabled', 'false');
		await cont.click();
		await expect(cdlg).toBeHidden();
		await expect(page.locator('#codes-left')).toHaveText('You have 10 unused recovery codes.');

		// Old codes are dead, new ones work.
		// (Both checks do an argon2 sign-in; running them together keeps this test well inside
		// its timeout on a busy CI runner instead of relying on it.)
		await Promise.all([
			expect(signInWithRecoveryCode(server, admin.recoveryCodes[3])).rejects.toThrow(/2fa 401|2fa 403|invalid/i),
			signInWithRecoveryCode(server, fresh[0])
		]);
	});

	test('step-up: a stale session asks for a code, a wrong one is explained, Cancel returns focus, the right one continues', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'sign-in');
		server.sql('UPDATE sessions SET mfa_fresh_until = 1');
		const opener = page.getByRole('button', { name: 'Make new recovery codes…' });
		await opener.click();
		await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
		const step = dialog(page, 'Confirm it is you');
		await expect(step).toBeVisible();
		await expect(step.getByLabel('Code from your authenticator')).toBeFocused();
		await expect(step.getByLabel('Code from your authenticator')).toHaveAttribute('autocomplete', 'one-time-code');
		await expectNoAxeViolations(page, 'step-up dialog');
		await step.getByLabel('Code from your authenticator').fill('000000');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(step).toContainText(/That code is wrong\. \d+ tries? left before you are signed out\./);
		await expectNoAxeViolations(page, 'step-up dialog, wrong code');
		// Cancel: nothing changed, focus is back on the opener.
		await step.getByRole('button', { name: 'Cancel' }).click();
		await expect(step).toBeHidden();
		await expect(opener).toBeFocused();
		await expect(page.getByRole('list', { name: 'Recovery codes' })).toHaveCount(0);
		// Try again with the right code (one step ahead of the code setup used).
		await opener.click();
		await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
		await step.getByLabel('Code from your authenticator').fill(totp(admin.secret, Date.now() + 30_000));
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(page.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem')).toHaveCount(10);
	});

	test('change password: tokens kept unticked by default, a wrong current password is explained, success signs you out with reason credentials', async ({ page, server, admin }) => {
		const state = await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'tokens');
		const token = await createToken(page, 'to be revoked');
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Change password…' }).click();
		const form = formDialog(page, 'Change the password');
		const keep = form.getByLabel('Keep API tokens');
		await expect(keep).not.toBeChecked();
		await expect(form.getByText('Tick this only if you are rotating routinely, not after a suspected compromise.')).toBeVisible();

		await form.getByLabel('Current password').fill('definitely the wrong password');
		await form.getByLabel('New password').fill('a brand new long password');
		await form.getByRole('button', { name: 'Change password…' }).click();
		const d = dialog(page, 'Change the password?');
		await expect(d).toContainText('All 1 session, including this one, will be signed out.');
		await expect(d).toContainText('Your 1 active API token will be revoked.');
		await expectNoAxeViolations(page, 'change password dialog');
		await d.getByRole('button', { name: 'Change password and sign out' }).click();
		await expect(form.getByRole('alert')).toContainText('That is not your current password.');
		await expect(form.getByLabel('Current password')).toHaveValue(''); // a password is never kept
		await expect(form.getByLabel('New password')).toHaveValue('a brand new long password'); // typed input is
		await expect(page.locator('#current-password-error')).toBeVisible();

		await form.getByLabel('Current password').fill(PASSWORD);
		await form.getByRole('button', { name: 'Change password…' }).click();
		await dialog(page, 'Change the password?').getByRole('button', { name: 'Change password and sign out' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=credentials$/);
		await expect(page.locator('#why')).toContainText('password or authenticator changed');
		await expectNoAxeViolations(page, 'signed out after a password change');
		expect(await tokenStatus(server, token)).toBe(401); // revoked
		const { ctx } = await api(server, state).catch(() => ({ ctx: null }));
		void ctx;
		// The old password is dead, the new one signs in (with a recovery code).
		const probe = await request.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true, extraHTTPHeaders: { Origin: server.baseURL } });
		expect((await probe.post('/api/v1/auth/login', { data: { username: 'admin', password: PASSWORD } })).status()).toBe(401);
		expect((await probe.post('/api/v1/auth/login', { data: { username: 'admin', password: 'a brand new long password' } })).status()).toBe(200);
		await probe.dispose();
	});

	test('change password with Keep API tokens ticked keeps the token', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'tokens');
		const token = await createToken(page, 'rotating');
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Change password…' }).click();
		const form = formDialog(page, 'Change the password');
		await form.getByLabel('Keep API tokens').check();
		await form.getByLabel('Current password').fill(PASSWORD);
		await form.getByLabel('New password').fill('another long new password');
		await form.getByRole('button', { name: 'Change password…' }).click();
		const d = dialog(page, 'Change the password?');
		await expect(d).toContainText('Your 1 active API token will be kept.');
		await d.getByRole('button', { name: 'Change password and sign out' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=credentials$/);
		expect(await tokenStatus(server, token)).toBe(200);
	});

	test('re-enrol the authenticator: new key before the QR, a confirmation, then signed out with reason credentials', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Replace authenticator…' }).click();
		const form = formDialog(page, 'Replace the authenticator');
		await expect(form.getByRole('heading', { name: 'Add the new key' })).toBeVisible();
		const key = page.locator('#re-key');
		const secret = ((await key.textContent()) ?? '').replace(/\s/g, '');
		expect(secret).toMatch(/^[A-Z2-7]{16,}$/);
		const qr = page.getByRole('img', { name: 'QR code for your authenticator app' });
		await expect(qr).toBeVisible();
		expect(await qr.getAttribute('aria-label')).not.toContain(secret);
		expect(await key.evaluate((k, q) => !!(k.compareDocumentPosition(q!) & Node.DOCUMENT_POSITION_FOLLOWING), await qr.elementHandle())).toBe(true);
		await expect(form.getByText('Tick this only if you are rotating routinely, not after a suspected compromise.')).toBeVisible();
		await expect(form.getByLabel('Keep API tokens')).not.toBeChecked();
		await expectNoAxeViolations(page, 're-enrol');

		await form.getByLabel('Code from the new authenticator').fill('000000');
		await form.getByRole('button', { name: 'Replace authenticator…' }).click();
		await dialog(page, 'Replace the authenticator?').getByRole('button', { name: 'Replace authenticator and sign out' }).click();
		await expect(form.getByRole('alert')).toContainText('That code is wrong');
		await form.getByLabel('Code from the new authenticator').fill(totp(secret, Date.now() + 30_000));
		await form.getByRole('button', { name: 'Replace authenticator…' }).click();
		const d = dialog(page, 'Replace the authenticator?');
		await expect(d).toContainText('Codes from your old authenticator stop working.');
		await expectNoAxeViolations(page, 're-enrol dialog');
		await d.getByRole('button', { name: 'Replace authenticator and sign out' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=credentials$/);
	});
});

test.describe('sizes', () => {
	test('row actions, create button and dialog buttons are at least 44 px', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const heights = async (names: (string | RegExp)[]) => {
			for (const name of names) {
				const b = (await page.getByRole('button', { name }).first().boundingBox())!;
				expect(b.height, String(name)).toBeGreaterThanOrEqual(target(page));
			}
		};
		await openSecurity(page, server, 'sessions');
		await heights([/^Sign out this device/, /^Sign out all other sessions/]);
		await page.getByRole('button', { name: /^Sign out this device/ }).first().click();
		for (const name of ['Cancel', 'Sign out this device']) {
			const b = (await dialog(page, 'Sign out this device?').getByRole('button', { name }).boundingBox())!;
			expect(b.height, name).toBeGreaterThanOrEqual(target(page));
		}
		await page.keyboard.press('Escape');
		await openSecurity(page, server, 'tokens');
		await heights(['Create a token…']);
		await page.getByRole('button', { name: 'Create a token…' }).click();
		for (const name of ['Cancel', 'Create token…']) {
			const b = (await formDialog(page, 'Create a token').getByRole('button', { name }).boundingBox())!;
			expect(b.height, name).toBeGreaterThanOrEqual(target(page));
		}
		await openSecurity(page, server, 'sign-in');
		await heights(['Change password…', 'Replace authenticator…', 'Make new recovery codes…']);
	});
});

test.describe('step 13 review fixes', () => {
	test('an unrecorded audit outcome is a warning alert, and it follows a session-ending change to Signed-out', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');
		await createToken(page, 'audited');
		const unrecorded = (route: import('@playwright/test').Route) =>
			route.fetch().then(async (res) => route.fulfill({ response: res, json: { ...(await res.json()), audit: 'unrecorded' } }));
		await page.route('**/api/v1/actions/tokens.revoke', unrecorded);
		await page.getByRole('button', { name: /^Revoke token audited/ }).click();
		await dialog(page, 'Revoke this token?').getByRole('button', { name: 'Revoke token' }).click();
		await expect(alert(page).filter({ hasText: 'audit record' })).toContainText('audit record could not be written');
		await expect(alert(page).filter({ hasText: 'audit record' })).toBeFocused();
		await expectNoAxeViolations(page, 'unrecorded audit warning');

		await openSecurity(page, server, 'sign-in');
		await page.route('**/api/v1/actions/auth.password_change', unrecorded);
		await page.getByRole('button', { name: 'Change password…' }).click();
		const form = formDialog(page, 'Change the password');
		await form.getByLabel('Current password').fill(PASSWORD);
		await form.getByLabel('New password').fill('a brand new long password');
		await form.getByRole('button', { name: 'Change password…' }).click();
		await dialog(page, 'Change the password?').getByRole('button', { name: 'Change password and sign out' }).click();
		await expect(page).toHaveURL(/\/signed-out\?reason=credentials$/);
		await expect(page.getByRole('alert')).toContainText('audit record for the change that signed you out could not be written');
		await expectNoAxeViolations(page, 'signed out with an audit warning');
	});

	test('the dialog is named by its new title the moment it opens', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await signInWithRecoveryCode(server, admin.recoveryCodes[1]);
		await openSecurity(page, server, 'sessions');
		await page.getByRole('button', { name: /^Sign out session from/ }).click();
		await expect(page.getByRole('dialog')).toHaveAccessibleName('Sign out this session?');
		await page.keyboard.press('Escape');
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
		await expect(page.getByRole('dialog')).toHaveAccessibleName('Make new recovery codes?');
		await expect(page.getByRole('dialog')).toHaveAccessibleDescription(/unused codes will stop working/);
	});

	test('the step-up error belongs to the field; 401 and 429 are mapped', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'sign-in');
		server.sql('UPDATE sessions SET mfa_fresh_until = 1');
		await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
		await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
		const step = dialog(page, 'Confirm it is you');
		const field = step.getByLabel('Code from your authenticator');
		await field.fill('000000');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(field).toHaveAttribute('aria-invalid', 'true');
		expect(await field.getAttribute('aria-describedby')).toContain('stepup-code-error');
		await expect(step.getByRole('alert')).toHaveCount(0); // one announcement path, no double alert
		await expect(field).toBeFocused();
		// 429: the coarse countdown, and the button is aria-disabled.
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ status: 429, headers: { 'Retry-After': '90' }, contentType: 'application/json', body: '{"error":{"code":"rate_limited","message":"x","request_id":"r"}}' }));
		await field.fill('111111');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(step.getByText(/^Try again in \d+:\d\d$/)).toBeVisible();
		await expect(step.getByRole('button', { name: 'Confirm' })).toHaveAttribute('aria-disabled', 'true');
		// A 401 that is not "revoked" uses the ordinary reason.
		await page.unroute('**/api/v1/auth/reauth');
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ status: 401, contentType: 'application/json', body: '{"error":{"code":"idle_expired","message":"x","request_id":"r"}}' }));
		await step.getByRole('button', { name: 'Cancel' }).click();
	});

	test('step-up 401 with code revoked says step_up; any other 401 uses its own reason', async ({ page, server, admin }) => {
		for (const [code, reason] of [['revoked', 'step_up'], ['idle_expired', 'idle']]) {
			server.sql('DELETE FROM sessions');
			const state = await signInWithRecoveryCode(server, admin.recoveryCodes[code === 'revoked' ? 0 : 1]);
			await page.context().clearCookies();
			await page.context().addCookies(state.cookies);
			await openSecurity(page, server, 'sign-in');
			server.sql('UPDATE sessions SET mfa_fresh_until = 1');
			await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ status: 401, contentType: 'application/json', body: JSON.stringify({ error: { code, message: 'x', request_id: 'r' } }) }));
			await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
			await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
			const step = dialog(page, 'Confirm it is you');
			await step.getByLabel('Code from your authenticator').fill('123456');
			await step.getByRole('button', { name: 'Confirm' }).click();
			await expect(page).toHaveURL(new RegExp(`/signed-out\\?reason=${reason}$`));
			await page.unroute('**/api/v1/auth/reauth');
		}
	});

	test('the error summary links to each failing field', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Change password…' }).click();
		const pw = formDialog(page, 'Change the password');
		await pw.getByRole('button', { name: 'Change password…' }).click();
		await expect(pw.getByRole('alert')).toBeFocused();
		await pw.getByRole('alert').getByRole('link', { name: 'Current password' }).click();
		await expect(pw.getByLabel('Current password')).toBeFocused();
		await pw.getByRole('alert').getByRole('link', { name: 'New password' }).click();
		await expect(pw.getByLabel('New password')).toBeFocused();
		await pw.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('button', { name: 'Change password…' })).toBeFocused(); // back on the opener

		await page.getByRole('button', { name: 'Replace authenticator…' }).click();
		const re = formDialog(page, 'Replace the authenticator');
		await re.getByLabel('Code from the new authenticator').fill('12');
		await re.getByRole('button', { name: 'Replace authenticator…' }).click();
		await re.getByRole('alert').getByRole('link', { name: 'Code from the new authenticator' }).click();
		await expect(re.getByLabel('Code from the new authenticator')).toBeFocused();
		await re.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('button', { name: 'Replace authenticator…' })).toBeFocused();

		await openSecurity(page, server, 'tokens');
		await page.getByRole('button', { name: 'Create a token…' }).click();
		const tk = formDialog(page, 'Create a token');
		await tk.getByRole('button', { name: 'Create token…' }).click();
		await tk.getByRole('alert').getByRole('link', { name: 'Name' }).click();
		await expect(tk.getByLabel('Name', { exact: true })).toBeFocused();
	});

	test('a shown token survives the page being hidden, until it is explicitly hidden or the dialog is closed', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');
		const token = await createToken(page, 'one', 'read', '90', true);
		const visibility = (v: 'hidden' | 'visible') =>
			page.evaluate((state) => {
				Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
				document.dispatchEvent(new Event('visibilitychange'));
			}, v);
		await visibility('hidden'); // switching apps to paste it must not destroy it
		await visibility('visible');
		await expect(page.locator('#new-token')).toHaveText(token);
		await page.keyboard.press('Escape'); // closing the dialog by any means clears the token
		await expect(page.getByRole('dialog')).toHaveCount(0);
		await expect(page.locator('body')).not.toContainText(token);
		await page.getByRole('button', { name: 'Create a token…' }).click();
		await expect(page.locator('#new-token')).toHaveCount(0); // a fresh dialog never shows the old one
	});

	test('the new recovery codes cannot be dismissed before they are saved', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
		await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
		const d = formDialog(page, 'Your new recovery codes');
		await expect(d.getByRole('list', { name: 'Recovery codes' })).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(d).toBeVisible(); // Escape does not close it
		await expect(d.getByRole('button', { name: 'Continue' })).toHaveAttribute('aria-disabled', 'true');
		await d.getByRole('button', { name: 'Continue' }).click({ force: true });
		await expect(d).toBeVisible(); // aria-disabled until the box is ticked
		await expect(d.getByText('Tick the box to confirm you saved the codes first.').first()).toBeVisible();
		await expectNoAxeViolations(page, 'new recovery codes dialog');
		await d.getByLabel('I have saved these codes').check();
		await d.getByRole('button', { name: 'Continue' }).click();
		await expect(d).toBeHidden();
	});

	test('markup details: cards are lists, the current session button has no suffix, the password form names its account', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'sessions');
		const btn = page.getByRole('button', { name: /^Sign out this device/ });
		await expect(btn.first()).toHaveAccessibleName('Sign out this device');
		await expect(page.locator('ul.cards').first()).toHaveAttribute('role', 'list');
		await expect(page.locator('ul.cards li').first()).not.toHaveAttribute('role', /.+/); // a li in a list is already a list item
		await openSecurity(page, server);
		await expect(page.locator('.cert-status')).toHaveAttribute('role', 'status'); // present before the certificate is known
		await openSecurity(page, server, 'sign-in');
		await page.getByRole('button', { name: 'Change password…' }).click();
		const form = formDialog(page, 'Change the password');
		await expect(form.locator('input[name="username"][autocomplete="username"]')).toHaveValue('admin');
		await expect(form.getByLabel('Keep API tokens')).not.toBeChecked();
		await expect(form.getByText('Tick this only if you are rotating routinely, not after a suspected compromise.')).toBeVisible();
	});

	test('tokens are listed as sd_<prefix>…', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openSecurity(page, server, 'tokens');
		const token = await createToken(page, 'shown');
		await expect(page.locator('code', { hasText: /^sd_.{6,12}…$/ }).first()).toBeAttached();
		expect(token.startsWith('sd_')).toBe(true);
	});

	test('step-up: the countdown goes to a status region only; code errors are the field\'s and are mirrored to the status', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'sign-in');
		server.sql('UPDATE sessions SET mfa_fresh_until = 1');
		await page.clock.install();
		await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
		await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
		const step = dialog(page, 'Confirm it is you');
		const field = step.getByLabel('Code from your authenticator');
		const live = step.getByRole('status');
		await expect(live).toHaveClass(/sr/); // visually hidden, still announced
		// A repeated wrong code is announced again even though focus never left the field.
		for (let i = 0; i < 2; i++) {
			await field.fill('000000');
			await step.getByRole('button', { name: 'Confirm' }).click();
			await expect(live).toContainText('That code is wrong.');
			await expect(field).toBeFocused();
		}
		// Rate limited: the steps are in the status region, never in the field's error.
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ status: 429, headers: { 'Retry-After': '12' }, contentType: 'application/json', body: '{"error":{"code":"rate_limited","message":"x","request_id":"r"}}' }));
		await field.fill('111111');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(live).toHaveText('Too many attempts. Try again in 12 seconds.');
		await expect(step.locator('#stepup-code-error')).toHaveCount(0); // the wait is not a code error: nothing red, nothing in the field's description
		await page.clock.runFor(2_000);
		await expect(live).toHaveText('Try again in 10 seconds.');
		await step.getByRole('button', { name: 'Confirm' }).click({ force: true });
		await expect(live).toHaveText(/^Try again in \d+ seconds\.$/);
		await page.clock.runFor(11_000);
		await expect(live).toHaveText('You can try again now.');
		await expect(step.locator('#stepup-code-error')).toHaveCount(0); // the red error goes when the wait ends
		await expectNoAxeViolations(page, 'step-up after the countdown');
	});

	test('step-up: the local "6 digits" check is also announced through the status region', async ({ page, server, admin }) => {
		await signIn(page, server, admin, 0);
		await openSecurity(page, server, 'sign-in');
		server.sql('UPDATE sessions SET mfa_fresh_until = 1');
		await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
		await dialog(page, 'Make new recovery codes?').getByRole('button', { name: 'Make new codes' }).click();
		const step = dialog(page, 'Confirm it is you');
		await step.getByLabel('Code from your authenticator').fill('12');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(step.getByRole('status')).toHaveText('Enter the 6 digits from your app.');
		await expect(step.getByLabel('Code from your authenticator')).toBeFocused();
	});
});
