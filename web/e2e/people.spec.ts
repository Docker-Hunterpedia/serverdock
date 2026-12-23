import { request, type Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, letTheAccountAge, nextCode, signIn, tabToElement, target, test } from './fixtures';
import { PASSWORD, totp, type Admin, type TestServer } from './server';

// Plan 0039, E: Settings > People, the join page and what a member sees.
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main input:not([type=radio]):not([type=checkbox]):visible, main .actions a:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const h1 = (page: Page, name: string) => page.getByRole('heading', { level: 1, name, exact: true });
const alert = (page: Page) => page.locator('main .alerts [role="alert"]');
const BAD_LINK = 'This invitation link is wrong, was already used or has expired. Ask an administrator for a new one.';
const LONG = 'a-very-long-user-name-that-has-to-wrap-somewhere@example-company.test';

async function asAdmin(page: Page, server: TestServer, admin: Admin, path = '/settings/people') {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}${path}`);
}

/** Invites `username` (the page must be signed in as the administrator) and returns the link's token. */
async function invite(page: Page, server: TestServer, username: string) {
	const made = await callAction<{ link: string }>(page, server, 'members.invite', { username });
	return made.link.split('#')[1];
}

/** Joins through the API and returns the new member's cookies. */
async function join(server: TestServer, token: string) {
	const ctx = await request.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true, extraHTTPHeaders: { Origin: server.baseURL } });
	const begin = await ctx.post('/api/v1/join/begin', { data: { token } });
	expect(begin.status()).toBe(200);
	const { enrollment_id, secret } = await begin.json();
	const done = await ctx.post('/api/v1/join/complete', { data: { token, enrollment_id, password: PASSWORD, code: totp(secret) } });
	expect(done.status()).toBe(200);
	const state = await ctx.storageState();
	await ctx.dispose();
	return state;
}

const row = (page: Page, name: string) => page.locator('main [data-row]:visible').filter({ hasText: name }).first();

test('Invite: the link is shown once, copied, and gone when the dialog closes; an open invitation can be cancelled', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await expect(h1(page, 'People')).toBeVisible();
	await expect(row(page, 'admin')).toContainText('admin (you)');
	await expect(page.getByRole('button', { name: 'Remove… admin' })).toHaveCount(0);
	const opener = page.getByRole('button', { name: 'Invite someone…' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Invite someone' });
	await expect(dialog).toContainText('A deploy runs new code with the app');
	await dialog.getByRole('button', { name: 'Create link…' }).click();
	await expect(dialog.getByLabel('Username')).toBeFocused();
	await expect(dialog).toContainText('Use 1 to 64 letters');
	await dialog.getByLabel('Username').fill('admin');
	await dialog.getByRole('button', { name: 'Create link…' }).click();
	await expect(dialog.getByRole('alert')).not.toHaveText('');
	await dialog.getByLabel('Username').fill(LONG.slice(0, 64));
	await sound(page, 'the invite dialog');
	await dialog.getByRole('button', { name: 'Create link…' }).click();
	const made = page.getByRole('dialog', { name: `Invitation for ${LONG.slice(0, 64)}` });
	await expect(made.getByRole('heading', { name: 'Copy the link now' })).toBeFocused();
	const link = (await made.locator('#invite-link').textContent())!;
	expect(link).toMatch(/^https:\/\/[^/]+\/join#.{20,}$/);
	await made.getByRole('button', { name: 'Copy link' }).click();
	await expect(made.getByRole('status')).toHaveText(/copied|Could not copy/);
	await sound(page, 'the invitation link');
	await made.getByRole('button', { name: 'I have copied it' }).click();
	await expect(opener).toBeFocused();
	const token = link.split('#')[1];
	expect(await page.content()).not.toContain(token);
	await expect(page.getByRole('region', { name: 'Open invitations' })).toContainText(LONG.slice(0, 64));
	await sound(page, 'the people page with a long invitation');
	await page.getByRole('button', { name: `Cancel the invitation of ${LONG.slice(0, 64)}` }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Cancel invitation' }).click();
	await expect(status(page)).toContainText('was cancelled');
	await expect(status(page)).toBeInViewport();
	await expect(page.getByRole('region', { name: 'Open invitations' })).toContainText('Nobody is waiting to join.');
});

test('Role change, sign out and removal by the typed name, with a fresh code when the window ended', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await join(server, await invite(page, server, 'bob'));
	await letTheAccountAge();
	await page.reload();
	await expect(row(page, 'bob')).toContainText('Member');

	expireStepUp(server);
	await page.getByRole('button', { name: 'Make administrator… bob' }).click();
	const confirm = page.getByRole('dialog', { name: 'Make bob an administrator?' });
	await expect(confirm).toContainText('a build that is running will not deploy');
	await sound(page, 'the role dialog');
	await confirm.getByRole('button', { name: 'Make administrator' }).click();
	const code = page.getByRole('dialog').filter({ has: page.locator('input') });
	await code.locator('input').first().fill(nextCode(admin));
	await code.getByRole('button', { name: 'Make administrator' }).click();
	await expect(status(page)).toContainText('bob is now an administrator');
	await expect(row(page, 'bob')).toContainText('Administrator');

	await page.getByRole('button', { name: 'Make member… bob' }).click();
	const down = page.getByRole('dialog', { name: 'Make bob a member?' });
	await expect(down).toContainText('Invitations they made are deleted.');
	await down.getByRole('button', { name: 'Make member' }).click();
	await expect(status(page)).toContainText('bob is now a member');

	await page.getByRole('button', { name: 'Sign out… bob' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Sign out everywhere' }).click();
	await expect(status(page)).toContainText('bob is signed out everywhere.');

	const opener = page.getByRole('button', { name: 'Remove… bob' });
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Remove bob?' });
	await expect(dialog.getByRole('button', { name: 'Cancel' })).toBeFocused();
	await expect(dialog).toContainText('Change the ones that matter.');
	await dialog.getByRole('textbox').fill('Bob');
	await dialog.getByRole('textbox').press('Enter');
	await expect(dialog).toContainText('Type bob exactly as shown');
	await sound(page, 'the removal dialog');
	await page.keyboard.press('Escape');
	await expect(status(page)).toContainText('Nobody was removed.');
	await opener.click();
	await dialog.getByRole('textbox').fill('bob');
	const sent = page.waitForRequest((r) => r.url().endsWith('/actions/members.remove'));
	await dialog.getByRole('button', { name: 'Remove person' }).click();
	expect((await sent).headers()['sd-confirm']).toBe('bob');
	await expect(status(page)).toContainText('bob was removed.');
	await expect(page.getByRole('region', { name: 'People', exact: true })).not.toContainText('bob');
	expect(server.query('SELECT 1 FROM users WHERE username = ? AND removed_at IS NULL', 'bob')).toEqual([]);
});

test('Join by keyboard: the token leaves the address at once, and the member lands on the Overview', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	const token = await invite(page, server, 'carol');
	await page.context().clearCookies();
	await page.goto(`${server.baseURL}/join#${token}`);
	await expect(h1(page, 'Choose your password')).toBeVisible();
	await expect(page).toHaveURL(`${server.baseURL}/join`);
	expect(await page.evaluate(() => `${location.href} ${document.title} ${JSON.stringify(history.state)}`)).not.toContain(token);
	await expect(page.getByLabel('Username')).toHaveValue('carol');
	await sound(page, 'the join password step');

	const password = page.getByLabel('Password', { exact: true });
	await tabToElement(page, password, 'the password');
	await page.keyboard.type('short');
	await page.keyboard.press('Enter');
	await expect(alert(page)).toContainText('Fix the highlighted field.');
	await password.fill('');
	await tabToElement(page, password, 'the password');
	await page.keyboard.type(PASSWORD);
	await page.keyboard.press('Enter');
	await expect(h1(page, 'Add your authenticator app')).toBeFocused();
	await sound(page, 'the join authenticator step');
	const secret = (await page.locator('.codeblock code').textContent())!.replace(/\s/g, '');
	const code = page.getByLabel('Code from your authenticator');
	await tabToElement(page, code, 'the code');
	await page.keyboard.type('000000');
	await page.keyboard.press('Enter');
	await expect(alert(page)).toContainText('That code is wrong.');
	await code.fill(totp(secret));
	await code.press('Enter');
	await expect(h1(page, 'Save your recovery codes')).toBeFocused();
	await sound(page, 'the join recovery codes');
	const saved = page.getByRole('checkbox');
	await tabToElement(page, saved, 'the saved box');
	await page.keyboard.press('Space');
	const go = page.getByRole('button', { name: /Continue|Finish|Go to/ }).last();
	await tabToElement(page, go, 'the last button');
	await page.keyboard.press('Enter');
	await expect(h1(page, 'Overview')).toBeVisible();
	expect(server.query<{ scope: string }>('SELECT scope FROM users WHERE username = ?', 'carol')[0].scope).toBe('write');
});

test('Join: wrong, used and expired links read the same; no token asks for the link; a second opening gives a new key', async ({ page, server, admin, context }) => {
	await asAdmin(page, server, admin);
	const used = await invite(page, server, 'dave');
	await join(server, used);
	const expired = await invite(page, server, 'erin');
	server.sql("UPDATE member_invites SET expires_at = 1 WHERE username = 'erin'");
	const open = await invite(page, server, 'fay');
	await context.clearCookies();

	await page.goto(`${server.baseURL}/join`);
	await expect(h1(page, 'Open your invitation link')).toBeVisible();
	await sound(page, 'join without a link');

	for (const bad of ['nonsense-token-that-was-never-made', used, expired]) {
		await page.goto(`${server.baseURL}/login`);
		await page.goto(`${server.baseURL}/join#${bad}`);
		await expect(h1(page, 'This invitation cannot be used')).toBeVisible();
		await expect(page.locator('main')).toContainText(BAD_LINK);
		await expect(page).toHaveURL(`${server.baseURL}/join`);
	}
	await sound(page, 'a dead invitation');

	await page.goto(`${server.baseURL}/login`);
	await page.goto(`${server.baseURL}/join#${open}`);
	await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
	await page.getByRole('button', { name: 'Continue' }).click();
	const first = await page.locator('.codeblock code').textContent();
	const other = await context.newPage();
	await other.goto(`${server.baseURL}/join#${open}`);
	await expect(other.getByRole('heading', { level: 1, name: 'Choose your password' })).toBeVisible();
	await page.getByLabel('Code from your authenticator').fill('123456');
	await page.getByRole('button', { name: 'Create account' }).click();
	await expect(alert(page)).toContainText('the earlier code no longer works');
	await expect(page.locator('.codeblock code')).not.toHaveText(first!);
	await other.close();
	await page.reload();
	await expect(h1(page, 'Open your invitation link')).toBeVisible();
});
