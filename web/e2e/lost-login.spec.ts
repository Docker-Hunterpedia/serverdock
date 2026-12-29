import { createHash, randomBytes } from 'node:crypto';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, target, test } from './fixtures';
import { totp, type TestServer } from './server';

// Plan 0055, A14: "I have a reset code" and the /reset page.
test.use({ storageState: { cookies: [], origins: [] } });

const h1 = (page: Page, name: string) => page.getByRole('heading', { level: 1, name, exact: true });
const alert = (page: Page) => page.locator('main .alerts [role="alert"]');
const NEW_PASSWORD = 'a brand new passphrase for reset';

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main input:not([type=checkbox]):visible, main a.standalone:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

/** Leaves the request `serverdock admin reset-login` leaves beside a running server; the server applies it when the code is used. */
function askForReset(server: TestServer, username: string) {
	const code = 'sdreset_' + randomBytes(32).toString('base64url');
	const dir = join(server.dataDir, 'run', 'login-reset');
	mkdirSync(dir, { recursive: true, mode: 0o700 });
	const request = { username, code_hash: createHash('sha256').update(code).digest('hex'), requested_at: Date.now() * 1e6 };
	writeFileSync(join(dir, randomBytes(16).toString('hex')), JSON.stringify(request), { mode: 0o600 });
	return code;
}

test.afterEach(async ({ server }, info) => {
	if (info.status !== info.expectedStatus) await info.attach('server.log', { body: server.log(), contentType: 'text/plain' });
});

test('A reset code gives a new password and authenticator', async ({ page, server, admin }) => {
	const code = askForReset(server, admin.username);
	await page.goto(`${server.baseURL}/login`);
	await page.getByText("Can't sign in?").click();
	await sound(page, 'the sign-in help');
	await page.getByRole('link', { name: 'I have a reset code' }).click();
	await expect(h1(page, 'Set up a new login')).toBeVisible();
	await expect(page.getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/lost-login\/$/);
	await sound(page, 'the reset code step');

	const field = page.getByLabel('Reset code');
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(alert(page)).toContainText('Paste the reset code.');
	await field.fill('sdreset_wrong');
	await field.press('Enter');
	await expect(alert(page)).toContainText('This reset code is wrong, was already used or has expired.');
	await field.fill(code);
	await field.press('Enter');

	await expect(h1(page, 'Choose a new password')).toBeFocused();
	await expect(page).toHaveURL(`${server.baseURL}/reset`);
	await expect(page.getByLabel('Username')).toHaveValue(admin.username);
	// Carried out: the old login is gone although the new one is not saved yet.
	expect(server.query<{ n: number }>('SELECT count(*) AS n FROM sessions')[0].n).toBe(0);
	await sound(page, 'the reset password step');
	await page.getByLabel('Password', { exact: true }).fill(NEW_PASSWORD);
	await page.getByRole('button', { name: 'Continue' }).click();

	await expect(h1(page, 'Add your authenticator app')).toBeFocused();
	await expect(page.getByText('Your app may still show the old ServerDock entry.')).toBeVisible();
	await sound(page, 'the reset authenticator step');
	const secret = (await page.locator('.codeblock code').textContent())!.replace(/\s/g, '');
	await page.getByLabel('Code from your authenticator').fill(totp(secret));
	await page.getByRole('button', { name: 'Save new login' }).click();

	await expect(h1(page, 'Save your recovery codes')).toBeFocused();
	await sound(page, 'the reset recovery codes');
	await page.getByRole('checkbox').check();
	await page.getByRole('button', { name: /Continue|Finish|Go to/ }).last().click();
	await expect(h1(page, 'Your projects')).toBeVisible();
	expect(server.query<{ n: number }>("SELECT count(*) AS n FROM audit_log WHERE action = 'auth.login_reset_complete'")[0].n).toBeGreaterThan(0);

	// The code works once.
	await page.context().clearCookies();
	await page.goto(`${server.baseURL}/reset`);
	await page.getByLabel('Reset code').fill(code);
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(alert(page)).toContainText('This reset code is wrong, was already used or has expired.');
});

test('A reset that is not carried out yet says so and keeps the typed code', async ({ page, server, allow5xx }) => {
	allow5xx(); // the answer under test is a 503
	await page.route('**/api/v1/reset/begin', (route) =>
		route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'reset_not_applied', message: 'not carried out yet', request_id: 'x' } }) })
	);
	await page.goto(`${server.baseURL}/reset`);
	await page.getByLabel('Reset code').fill('sdreset_typed');
	await page.getByRole('button', { name: 'Continue' }).click();
	await expect(alert(page)).toContainText('your old login still works');
	await expect(page.getByLabel('Reset code')).toHaveValue('sdreset_typed');
	await expect(h1(page, 'Set up a new login')).toBeVisible();
});

test('The sign-in help and the code step fit 320 px in the dark', async ({ page, server, admin }) => {
	void admin;
	await page.setViewportSize({ width: 320, height: 640 });
	await page.emulateMedia({ colorScheme: 'dark' });
	await page.goto(`${server.baseURL}/login`);
	await page.getByText("Can't sign in?").click();
	await sound(page, 'the sign-in help at 320 px');
	await page.getByRole('link', { name: 'I have a reset code' }).click();
	await expect(h1(page, 'Set up a new login')).toBeVisible();
	await sound(page, 'the reset code step at 320 px');
});
