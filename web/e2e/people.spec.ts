import { request, type Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, letTheAccountAge, nextCode, signIn, tabToElement, target, test, expectDialogStart, appAction, rowButton } from './fixtures';
import { deployFixture, mockAction, mockActivity, mockServiceDetail, seedService, serviceFixture } from './seed';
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

/** Invites `username`, joins them and signs the page in as that member instead. */
async function becomeMember(page: Page, server: TestServer, admin: Admin, username = 'bob') {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	const state = await join(server, await invite(page, server, username));
	// The administrator's page must not go on asking with the member's cookies.
	await page.goto('about:blank');
	await page.context().clearCookies();
	await page.context().addCookies(state.cookies);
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
	await expect(dialog.getByLabel('Username')).toHaveAttribute('aria-invalid', 'true');
	await expect(dialog).toContainText('somebody here is already called admin');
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
	// The dialog gives focus back before its close event wipes what it showed.
	await expect.poll(() => page.content()).not.toContain(token);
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
	await rowButton(page, page.getByRole('button', { name: 'Make administrator… bob' }), 'bob', 'Make administrator…').press();
	const confirm = page.getByRole('dialog', { name: 'Make bob an administrator?' });
	await expect(confirm).toContainText('a build that is running will not deploy');
	await sound(page, 'the role dialog');
	await confirm.getByRole('button', { name: 'Make administrator' }).click();
	const code = page.getByRole('dialog').filter({ has: page.locator('input') });
	await code.locator('input').first().fill(nextCode(admin));
	await code.getByRole('button', { name: 'Make administrator' }).click();
	await expect(status(page)).toContainText('bob is now an administrator');
	await expect(row(page, 'bob')).toContainText('Administrator');

	await rowButton(page, page.getByRole('button', { name: 'Make member… bob' }), 'bob', 'Make member…').press();
	const down = page.getByRole('dialog', { name: 'Make bob a member?' });
	await expect(down).toContainText('Invitations they made are deleted.');
	await down.getByRole('button', { name: 'Make member' }).click();
	await expect(status(page)).toContainText('bob is now a member');

	await rowButton(page, page.getByRole('button', { name: 'Sign out… bob' }), 'bob', 'Sign out…').press();
	await page.getByRole('dialog').getByRole('button', { name: 'Sign out everywhere' }).click();
	await expect(status(page)).toContainText('bob is signed out everywhere.');

	const openerRow = rowButton(page, page.getByRole('button', { name: 'Remove… bob' }), 'bob', 'Remove…');
	const opener = openerRow.opener;
	await openerRow.press();
	const dialog = page.getByRole('dialog', { name: 'Remove bob?' });
	await expectDialogStart(dialog);
	await expect(dialog).toContainText('change the ones that matter.');
	await dialog.getByRole('textbox').fill('Bob');
	await dialog.getByRole('textbox').press('Enter');
	await expect(dialog).toContainText('Type bob exactly as shown');
	await sound(page, 'the removal dialog');
	await page.keyboard.press('Escape');
	await expect(status(page)).toContainText('Nobody was removed.');
	await openerRow.press();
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
	await expect(h1(page, 'Home')).toBeVisible();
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

/** A member's app set: an ordinary service with a domain's worth of settings, one beside a folder of the server, a database. */
function seedApps(server: TestServer) {
	const live = [{ number: 1, wasLive: true }, { number: 2, live: true }];
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, deploys: live });
	const files = seedService(server, { project: 'shop', name: 'files', image: 'nginx:1.27', containerPort: 8080, deploys: live });
	server.sql("INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES (?, 'bind', '/srv/data', '/data', 'x')", files);
	const db = seedService(server, { project: 'shop', name: 'db', image: 'postgres:17', deploys: live });
	server.sql("INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')", db);
}

// What a member must never be offered.
const ADMIN_BUTTONS = /^(New service|New database|Add domain|Add job|Edit source|Add file|Add login|Add redirect|Save variables|Import|Delete|Remove|Invite|Back up now|Restore|Adopt|Clone|Add environment)/;

// Every page a member reaches, each audited: in parts, so that a slow machine finishes each in its time.
const MEMBER_PAGES: Record<string, string[]> = {
	'the lists and databases': ['/', '/services', '/services/environments?project=shop', '/databases', '/databases/shop/db'],
	'their own settings': ['/settings', '/settings/security', '/settings/security/tokens', '/settings/security/sessions', '/settings/security/passkeys', '/settings/devices'],
	'a service': ['', '/deploys', '/deploys/2', '/logs', '/environment', '/builds', '/jobs', '/domains'].map((p) => `/services/shop/web${p}`),
	// Projects may be called new or clone (the server allows it): their pages are not the pages of those names.
	'a service beside a folder of the server, and odd project names': ['/services/shop/files', '/services/shop/files/deploys', '/services/shop/files/deploys/1', '/services/shop/files/builds', '/services/new/web', '/services/clone/web']
};
async function aMember(page: Page, server: TestServer, admin: Admin) {
	seedApps(server);
	seedService(server, { project: 'new', name: 'web', deploys: [{ number: 1, live: true }] });
	seedService(server, { project: 'clone', name: 'web' });
	await becomeMember(page, server, admin);
	const refused: string[] = [];
	page.on('response', (r) => {
		if (r.status() === 403 && r.url().includes('/api/')) refused.push(`${new URL(r.url()).pathname} from ${new URL(page.url()).pathname}`);
	});
	return refused;
}
for (const [what, paths] of Object.entries(MEMBER_PAGES)) {
	test(`A member: ${what}: each page asks only what they may, and offers nothing an administrator has to do`, async ({ page, server, admin }) => {
		test.slow();
		const refused = await aMember(page, server, admin);
		for (const path of paths) {
			await page.goto(`${server.baseURL}${path}`);
			await expect(page.locator('main h1').first(), path).toBeVisible();
			await expect(h1(page, 'This page needs an administrator'), path).toHaveCount(0);
			await page.waitForLoadState('networkidle');
			expect(new URL(page.url()).pathname + new URL(page.url()).search).toBe(path);
			await expect(page.locator('main').getByRole('button', { name: ADMIN_BUTTONS }), path).toHaveCount(0);
			await expect(page.locator('main').getByRole('link', { name: ADMIN_BUTTONS }), path).toHaveCount(0);
			await sound(page, `member ${path}`);
		}
		expect(refused).toEqual([]);
	});
}
test('A member: the pages of an administrator say so, and ask nothing they may not', async ({ page, server, admin }) => {
	const refused = await aMember(page, server, admin);
	for (const path of ['/settings/people', '/settings/panel', '/services/new', '/changes', '/docker', '/services/shop/web/settings', '/databases/new']) {
		await page.goto(`${server.baseURL}${path}`);
		await expect(h1(page, 'This page needs an administrator'), path).toBeVisible();
	}
	await sound(page, 'a page that needs an administrator');
	expect(refused).toEqual([]);
});

test('A member: beside a folder of the server only Redeploy and Restart, with the reason; tokens at most write; who did it by name', async ({ page, server, admin }) => {
	seedApps(server);
	await becomeMember(page, server, admin);
	const reason = 'This app uses a folder of the server: a new image needs an administrator. You can redeploy the version that is running.';

	await page.goto(`${server.baseURL}/services/shop/files`);
	await expect(page.getByTestId('folder-reason')).toHaveText(reason);
	await expect(page.getByRole('button', { name: 'Redeploy' })).toBeVisible();
	await expect(await appAction(page, 'Restart')).toBeVisible();
	await expect(page.getByRole('button', { name: 'Deploy', exact: true })).toHaveCount(0);
	await expect(page.locator('main').getByRole('link', { name: 'Settings', exact: true })).toHaveCount(0);
	await sound(page, 'a member on an app with a folder of the server');
	await page.goto(`${server.baseURL}/services/shop/files/deploys`);
	await expect(page.getByRole('button', { name: /Roll back/ })).toHaveCount(0);
	await expect(page.locator('main')).toContainText('Needs an administrator');
	await page.goto(`${server.baseURL}/services/shop/web/deploys`);
	await expect(page.getByRole('button', { name: /Roll back/ }).first()).toBeVisible();
	// The seeded deploys are the administrator's: the member reads that name, not "you".
	await expect(page.locator('main [data-row="2"]:visible')).toContainText('by admin');

	await page.goto(`${server.baseURL}/settings/security/tokens`);
	await page.getByRole('button', { name: /Create (a )?token|New token/ }).first().click();
	await expect(page.getByRole('dialog').getByRole('radio', { name: /Write/ })).toHaveCount(1);
	await expect(page.getByRole('dialog').getByRole('radio', { name: /Admin/ })).toHaveCount(0);
	await page.keyboard.press('Escape');
});

test('Activity names who did it', async ({ page, server, admin }) => {
	await mockActivity(page, [
		{ at: new Date().toISOString(), kind: 'person_joined', subject: 'bob', by: 'user', by_name: 'carol' },
		{ at: new Date().toISOString(), kind: 'role_changed', subject: 'dave', by: 'api_token', by_name: 'alice, token ci' }
	]);
	await asAdmin(page, server, admin, '/infrastructure');
	await expect(page.locator('main')).toContainText('by carol');
	await expect(page.locator('main')).toContainText('by alice, token ci');
});

const dlg = (page: Page) => page.getByRole('dialog');
const startInvite = async (page: Page, name: string) => {
	await page.getByRole('button', { name: 'Invite someone…' }).click();
	await dlg(page).getByLabel('Username').fill(name);
	await dlg(page).getByRole('button', { name: 'Create link…' }).click();
};

test('The one-time link closes only by “I have copied it”; Escape says so, and Back keeps it', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin, '/settings');
	await page.getByRole('link', { name: /^People/ }).first().click();
	await startInvite(page, 'bob');
	const link = page.locator('#invite-link');
	await expect(link).toBeVisible();
	for (let i = 0; i < 2; i++) await page.keyboard.press('Escape');
	await expect(dlg(page).getByRole('status')).toContainText('Choose "I have copied it" to close.');
	await expect(link).toBeVisible();
	await page.goBack();
	await expect(page).toHaveURL(/\/settings\/people$/);
	await expect(link).toBeVisible();
	await dlg(page).getByRole('button', { name: 'I have copied it' }).click();
	await expect(status(page)).toContainText('under Open invitations');
	await page.getByRole('button', { name: 'Invite someone…' }).click();
	await expect(dlg(page).getByLabel('Username')).toHaveValue('');
	await expect(link).toHaveCount(0);
});

test('While the link is being made the dialog stays, and the name typed is the name sent, also after the code', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await expect(h1(page, 'People')).toBeVisible();
	const names: string[] = [];
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	await page.route('**/api/v1/actions/members.invite', async (route) => {
		names.push(route.request().postDataJSON().username);
		await held;
		await route.fallback();
	});
	expireStepUp(server);
	await startInvite(page, 'carol');
	const dialog = page.getByRole('dialog', { name: 'Invite someone' });
	await expect(dialog.getByRole('status')).toContainText('Creating the invitation');
	await page.keyboard.press('Escape');
	await page.keyboard.press('Escape');
	await expect(dialog.getByRole('status')).toContainText('The link is being made. Wait for it');
	await dialog.getByRole('button', { name: 'Cancel' }).click({ force: true });
	await expect(dialog).toBeVisible();
	release();
	await expect(page.getByRole('dialog', { name: 'Invitation for carol' })).toBeVisible();
	expect(names).toEqual(['carol']);
	await expect(page.getByRole('dialog', { name: 'Confirm it is you' })).toHaveCount(0);
});

test('An invitation the server never answers ends by itself, and the dialog can be closed', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await expect(h1(page, 'People')).toBeVisible();
	await page.route('**/api/v1/actions/members.invite', () => {}); // never answered
	await page.clock.install();
	await startInvite(page, 'dora');
	const dialog = page.getByRole('dialog', { name: 'Invite someone' });
	await expect(dialog.getByRole('status')).toContainText('Creating the invitation');
	await page.clock.runFor(29_000);
	await page.keyboard.press('Escape');
	await expect(dialog.getByRole('status')).toContainText('The link is being made. Wait for it');
	// The list is read again after a lost answer, and that read can be slow: the message asks to
	// close, so closing works already.
	await page.route('**/api/v1/actions/members.list', () => {});
	await page.clock.runFor(2_000);
	await expect(dialog.getByRole('alert')).toContainText(UNSURE);
	await page.keyboard.press('Escape');
	await expect(dialog).toBeHidden();
	await expect(page.getByRole('button', { name: 'Invite someone…' })).toBeFocused();
});

test('A taken name marks the field; a cancelled removal stays on its button; the dialogs read plainly and fit', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await join(server, await invite(page, server, 'bob'));
	await page.reload();
	await startInvite(page, 'bob');
	await expect(dlg(page).getByLabel('Username')).toHaveAttribute('aria-invalid', 'true');
	await expect(dlg(page).getByLabel('Username')).toBeFocused();
	await expect(dlg(page)).toContainText('somebody here is already called bob');
	await page.keyboard.press('Escape');

	const inView = async (heading: string) => {
		await expect(dlg(page).getByRole('heading', { name: heading })).toBeInViewport();
		await expect(dlg(page).locator('p').filter({ visible: true }).first()).toBeInViewport();
	};
	const removeRow = rowButton(page, page.getByRole('button', { name: 'Remove… bob' }), 'bob', 'Remove…');
	const remove = removeRow.opener;
	await removeRow.press();
	await inView('Remove bob?');
	await page.keyboard.press('Escape');
	await expect(remove).toBeFocused();
	await expect(status(page)).toContainText('Nobody was removed.');
	await rowButton(page, page.getByRole('button', { name: 'Sign out… bob' }), 'bob', 'Sign out…').press();
	await expect(dlg(page)).toContainText('the jobs they queued or are running are cancelled');
	await expect(status(page)).toBeEmpty();
	await page.keyboard.press('Escape');
	await rowButton(page, page.getByRole('button', { name: 'Make administrator… bob' }), 'bob', 'Make administrator…').press();
	await inView('Make bob an administrator?');
});

/** The request reaches the server and is done; only the answer is lost. */
const loseAnswer = (page: Page, path: string) =>
	page.route(path, async (route) => {
		await route.fetch();
		await route.abort();
	});
const UNSURE = 'The request may or may not have gone through';

test('A lost answer never says nothing changed; a list that cannot be read again is marked', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await join(server, await invite(page, server, 'bob'));
	await letTheAccountAge();
	await page.reload();
	await expect(row(page, 'bob')).toBeVisible();

	// The change goes through and the list cannot be read after it.
	await page.route('**/api/v1/actions/members.list', (r) => r.abort());
	await rowButton(page, page.getByRole('button', { name: 'Make administrator… bob' }), 'bob', 'Make administrator…').press();
	await dlg(page).getByRole('button', { name: 'Make administrator' }).click();
	await expect(status(page)).toContainText('The list could not be read again.');
	await expect(page.getByTestId('people-stale')).toContainText('may be out of date');
	await page.unroute('**/api/v1/actions/members.list');
	await page.reload();

	await loseAnswer(page, '**/api/v1/actions/members.remove');
	await rowButton(page, page.getByRole('button', { name: 'Remove… bob' }), 'bob', 'Remove…').press();
	await dlg(page).getByRole('textbox').fill('bob');
	await dlg(page).getByRole('button', { name: 'Remove person' }).click();
	await expect(alert(page)).toContainText(UNSURE);
	await expect(page.locator('main')).not.toContainText('Nothing was changed');
	await expect(page.getByRole('region', { name: 'People', exact: true })).not.toContainText('bob');
});

test('A lost answer to an invitation: the dialog says what to do, and the list shows that it was made', async ({ page, server, admin }) => {
	await asAdmin(page, server, admin);
	await expect(h1(page, 'People')).toBeVisible();
	await loseAnswer(page, '**/api/v1/actions/members.invite');
	await startInvite(page, 'erin');
	await expect(dlg(page).getByRole('alert')).toContainText(`${UNSURE}: close this, and if the name is under Open invitations, cancel it and invite again.`);
	await expect(page.getByRole('region', { name: 'Open invitations' })).toContainText('erin');
});

test('Joining: a lost answer says the account may exist; Try again announces the step', async ({ page, server, admin, context }) => {
	await asAdmin(page, server, admin);
	const token = await invite(page, server, 'dana');
	await context.clearCookies();
	await page.route('**/api/v1/join/begin', (r) => r.abort());
	await page.goto(`${server.baseURL}/join#${token}`);
	await expect(alert(page)).toContainText('Could not reach the server.');
	await expect(alert(page)).not.toContainText('Nothing was changed');
	await page.unroute('**/api/v1/join/begin');
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(h1(page, 'Choose your password')).toBeFocused();
	await page.getByLabel('Password', { exact: true }).fill(PASSWORD);
	await page.getByRole('button', { name: 'Continue' }).click();
	const secret = (await page.locator('.codeblock code').textContent())!.replace(/\s/g, '');
	await loseAnswer(page, '**/api/v1/join/complete');
	await page.getByLabel('Code from your authenticator').fill(totp(secret));
	await page.getByRole('button', { name: 'Create account' }).click();
	await expect(alert(page)).toContainText(`${UNSURE}: your account may exist, so try to sign in`);
});

test('A token’s name cannot reorder the text of an activity line or of a change request', async ({ page, server, admin }) => {
	const name = 'ci\u202egnp';
	await mockActivity(page, [{ at: new Date().toISOString(), kind: 'role_changed', subject: 'dave', by: 'api_token', by_name: name }]);
	await mockAction(page, 'changes.list', {
		requests: [{ id: 1, action: 'services.deploy', token: name, owner: 'bob', owner_role: 'member', status: 'pending', created_at: new Date().toISOString(), expires_at: new Date().toISOString(), plan: { title: 'Deploy shop/web', lines: [] } }, { id: 2, action: 'services.restart', token: `old ${name}`, owner: 'bob', owner_role: 'member', target: 'shop/web', status: 'rejected', created_at: new Date().toISOString(), expires_at: new Date().toISOString() }]
	});
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'web' }), [deployFixture({ number: 1, triggered_by: 'token', by: name })]);
	await asAdmin(page, server, admin, '/infrastructure');
	await expect(page.locator('main')).toContainText('by cignp');
	await page.goto(`${server.baseURL}/services/shop/web/deploys`);
	await expect(page.locator('main [data-row="1"]:visible')).toContainText('by cignp');
	expect(await page.locator('main').textContent()).not.toContain('\u202e');
	await page.goto(`${server.baseURL}/changes`);
	await expect(page.locator('main [data-row]:visible')).toContainText('old cignp'); // the decided one: without a plan
	expect(await page.locator('main').textContent()).not.toContain('\u202e');
	await page.getByRole('button', { name: /Approve/ }).first().click();
	await expect(dlg(page)).toContainText('Asked by API token “cignp” of bob, a member');
});

test('Forced colours: a filled button looks like a button, with its words', async ({ page, server, admin, browserName }) => {
	test.skip(browserName === 'webkit', 'WebKit has no forced-colors mode');
	await page.emulateMedia({ forcedColors: 'active' });
	await asAdmin(page, server, admin);
	const look = (name: string) => page.getByRole('button', { name }).evaluate((e) => [getComputedStyle(e).color, getComputedStyle(e).backgroundColor]);
	await page.getByRole('button', { name: 'Invite someone…' }).click();
	const [primary, ordinary] = [await look('Create link…'), await look('Cancel')];
	expect(primary).toEqual(ordinary);
	expect(primary[0]).not.toBe(primary[1]);
});
