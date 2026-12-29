import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, test, target } from './fixtures';
import { PASSWORD, type TestServer } from './server';

// Plan 0025 batch B: the sign-in card, the password field, the passkey waiting state with Cancel, the signed-out card, the
// one-time code cells and the two-factor step. Setup's own screens are in setup.spec.ts.
test.use({ storageState: { cookies: [], origins: [] } });
// Setup has run on every test's server: without an admin, /login sends the browser to /setup.
test.beforeEach(({ admin }) => void admin);

const url = (s: TestServer, path: string) => s.baseURL + path;
const h1 = (page: Page, name: string | RegExp) => page.getByRole('heading', { level: 1, name });
const alert = (page: Page) => page.getByRole('alert');
const status = (page: Page) => page.locator('.alerts [role="status"]');
const json = (data: unknown) => ({ contentType: 'application/json', body: JSON.stringify(data) });
const REQ = { challenge: 'Y2hhbGxlbmdl', rp_id: 'panel.example.com', allow_credentials: [], timeout_ms: 120000 };

async function offerPasskey(page: Page) {
	await page.route('**/api/v1/setup/status', (r) => r.fulfill(json({ setup_required: false, server_time: new Date().toISOString(), passkey_sign_in: true })));
	await page.route('**/api/v1/auth/passkey/begin', (r) => r.fulfill(json(REQ)));
	await page.route('**/api/v1/auth/2fa/passkey/begin', (r) => r.fulfill(json(REQ)));
}

/**
 * A passkey prompt that stays open until the page's signal aborts. `how` is how the stub rejects: the signal's own reason (what a
 * browser does after abort() with no argument), or a plain Error whatever the reason (the page must still treat it as cancelled).
 */
async function holdPasskey(page: Page, how: 'reason' | 'plain-error' = 'reason') {
	await page.addInitScript((mode) => {
		Object.defineProperty(window, 'PublicKeyCredential', { value: function PublicKeyCredential() {}, configurable: true });
		const get = (o: { signal?: AbortSignal }) =>
			new Promise((_, reject) => {
				(window as unknown as { __passkeyAsked: number }).__passkeyAsked = ((window as unknown as { __passkeyAsked?: number }).__passkeyAsked ?? 0) + 1;
				o.signal?.addEventListener('abort', () => reject(mode === 'reason' ? o.signal!.reason : new Error('boom')));
			});
		Object.defineProperty(navigator, 'credentials', { value: { get }, configurable: true });
	}, how);
}

async function toTwoFactor(page: Page, server: TestServer) {
	await page.goto(url(server, '/login'));
	await page.getByLabel('Username').fill('admin');
	await page.getByLabel('Password').fill(PASSWORD);
	await page.getByRole('button', { name: 'Sign in', exact: true }).click();
	await expect(h1(page, 'Two-factor sign-in')).toBeVisible();
}

test.describe('sign-in card', () => {
	test('the card is centred; the footer shows the host and no fingerprint; Can’t sign in? holds the reset sentence', async ({ page, server }) => {
		await page.goto(url(server, '/login'));
		await expect(h1(page, 'Sign in')).toBeVisible();
		const card = page.locator('main.auth');
		const box = (await card.boundingBox())!;
		const vp = page.viewportSize()!;
		expect(Math.abs(box.x + box.width / 2 - vp.width / 2), 'horizontally centred').toBeLessThanOrEqual(2);
		if (box.height < vp.height) expect(Math.abs(box.y + box.height / 2 - vp.height / 2), 'vertically centred').toBeLessThanOrEqual(2);
		expect(box.width).toBeLessThanOrEqual(400.5);
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no sideways scroll').toBe(true);
		const foot = page.locator('.foot');
		await expect(foot.getByTestId('auth-host')).toHaveText(new URL(server.baseURL).host);
		await expect(foot.getByRole('link', { name: 'How to check this page is your server' })).toHaveAttribute('href', /docs\/security\.md$/);
		await expect(foot).not.toContainText(/[0-9a-f]{2}(:[0-9a-f]{2}){7,}/i); // no certificate fingerprint
		const help = page.locator('details.help');
		await expect(help).not.toHaveAttribute('open', '');
		await help.getByText("Can't sign in?").click();
		await expect(help.locator('code')).toHaveText(['serverdock admin reset-login your-name', 'serverdock admin reset']);
		await expect(help.getByRole('link', { name: 'I have a reset code' })).toHaveAttribute('href', '/reset');
		for (const c of [page.getByLabel('Username'), page.getByLabel('Password'), page.getByRole('button', { name: 'Sign in', exact: true })]) {
			expect((await c.boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
		}
		await expectNoAxeViolations(page, 'sign-in card');
	});

	test('Show and Hide toggle the field, go back to hidden after a failed submit, and the toggle is a 44 px button', async ({ page, server }) => {
		await page.goto(url(server, '/login'));
		const pw = page.getByLabel('Password');
		const toggle = page.getByRole('button', { name: 'Show password' });
		await expect(pw).toHaveAttribute('type', 'password');
		await expect(toggle).toHaveAttribute('aria-pressed', 'false');
		await expect(toggle).toHaveAttribute('aria-controls', 'password');
		expect((await toggle.boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
		await pw.fill('not the password');
		await toggle.click();
		await expect(pw).toHaveAttribute('type', 'text');
		await expect(toggle).toHaveAttribute('aria-pressed', 'true');
		await page.getByLabel('Username').fill('admin');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toContainText('Wrong username or password.');
		await expect(pw).toHaveAttribute('type', 'password');
		await expect(toggle).toHaveAttribute('aria-pressed', 'false'); // the name never changes; aria-pressed carries the state
	});

	test('Caps Lock: a persistent polite status region, filled only while Caps Lock is on, and described', async ({ page, server }) => {
		await page.goto(url(server, '/login'));
		const pw = page.getByLabel('Password');
		await pw.focus();
		const hint = page.locator('#password-caps');
		await expect(hint).toHaveAttribute('role', 'status');
		await expect(hint).toBeEmpty();
		await pw.evaluate((el) => el.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', modifierCapsLock: true, bubbles: true })));
		await expect(hint).toHaveText('Caps Lock is on');
		await expect(hint.locator('[data-icon="warn"]')).toHaveCount(1);
		await expect(pw).toHaveAccessibleDescription(/Caps Lock is on/);
		await expectNoAxeViolations(page, 'sign-in, Caps Lock hint');
		await pw.evaluate((el) => el.dispatchEvent(new KeyboardEvent('keyup', { key: 'a', modifierCapsLock: false, bubbles: true })));
		await expect(hint).toBeEmpty();
	});

	test('wrong password: one inline link that focuses the password field; username kept; no backticks', async ({ page, server }) => {
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('not the password at all');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toBeFocused();
		await expect(alert(page)).toContainText("Wrong username or password. Check both and try again. Forgot it? Ask an administrator. If none can help, ask the server's operator to run serverdock admin reset-login with your name; serverdock admin reset, which removes every account, is the last way.");
		await expect(alert(page)).not.toContainText('`');
		await expect(alert(page).locator('[data-icon="error"]')).toHaveCount(1);
		await expect(alert(page).locator('ul')).toHaveCount(0);
		await expect(alert(page).locator('p a')).toHaveCount(1);
		await expectNoAxeViolations(page, 'sign-in, wrong password');
		await alert(page).getByRole('link', { name: 'Type the password again' }).click();
		await expect(page.getByLabel('Password')).toBeFocused();
		await expect(page.getByLabel('Password')).toHaveAttribute('aria-invalid', 'true');
		await expect(page.getByLabel('Username')).toHaveValue('admin');
	});

	test('the rate-limit box has the warning icon and an amber border', async ({ page, server }) => {
		await page.goto(url(server, '/login'));
		await page.route('**/api/v1/auth/login', (r) => r.fulfill({ status: 429, headers: { 'Retry-After': '125' }, contentType: 'application/json', body: '{"error":{"code":"rate_limited","message":"x","request_id":"r"}}' }));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		const box = page.locator('.banner.countdown');
		await expect(box).toContainText('Try again in');
		await expect(box.locator('[data-icon="warn"]')).toHaveCount(1);
		await expectNoAxeViolations(page, 'sign-in, rate limit');
	});
});

test.describe('passkey on the sign-in card', () => {
	test('the button needs passkey_sign_in, has the fingerprint, a name and a hint', async ({ page, server }) => {
		await page.goto(url(server, '/login'));
		await expect(page.getByRole('button', { name: 'Sign in with a passkey' })).toHaveCount(0);
		await expect(page.locator('.divider')).toHaveCount(0);
		await offerPasskey(page);
		await holdPasskey(page);
		await page.goto(url(server, '/login'));
		const btn = page.getByRole('button', { name: 'Sign in with a passkey' });
		await expect(btn).toBeVisible();
		await expect(btn.locator('[data-icon="fingerprint"]')).toHaveCount(1);
		await expect(btn).toHaveAccessibleDescription(/fingerprint, your face, its PIN or a security key/);
		await expect(page.locator('.divider')).toHaveAttribute('aria-hidden', 'true');
		await expectNoAxeViolations(page, 'sign-in with a passkey');
	});

	for (const how of ['reason', 'plain-error'] as const) {
		test(`waiting, then Cancel (${how}): a polite status, an empty alert, focus back on the button, nothing sent`, async ({ page, server }) => {
			await offerPasskey(page);
			await holdPasskey(page, how);
			let logins = 0;
			await page.route('**/api/v1/auth/passkey/login', (r) => {
				logins++;
				return r.fulfill({ status: 500, ...json({}) });
			});
			await page.goto(url(server, '/login'));
			const btn = page.getByRole('button', { name: 'Sign in with a passkey' });
			await page.locator('.alerts [role="status"]').evaluate((e) => (e.dataset.keep = '1'));
			await btn.click();
			await expect(h1(page, 'Waiting for your passkey')).toBeVisible();
			await expect(page.locator('.alerts [role="status"][data-keep="1"]')).toHaveCount(1); // the same region, not a new one
			await expect(status(page)).toHaveText('Waiting for your passkey…');
			const cancel = page.getByRole('button', { name: 'Cancel' });
			await expect(cancel).toBeFocused();
			await expect(cancel).toHaveAccessibleDescription(/Follow your browser's prompt/);
			await expect(page.locator('.waiting [data-icon="fingerprint"]')).toHaveCount(1);
			await expectNoAxeViolations(page, 'sign-in, waiting for a passkey');
			await cancel.click();
			await expect(status(page)).toHaveText('The passkey request was cancelled. Nothing was sent.');
			await expect(status(page).locator('[data-icon="info"]')).toHaveCount(1);
			await expect(alert(page)).toHaveText('');
			await expect(page.locator('[data-icon="error"]')).toHaveCount(0);
			await expect(alert(page)).not.toBeFocused();
			await expect(btn).toBeFocused();
			await expect(h1(page, 'Sign in')).toBeVisible();
			expect(logins).toBe(0);
			await expectNoAxeViolations(page, 'sign-in, passkey cancelled');
		});
	}
});

test.describe('a passkey request the browser ends', () => {
	test('a timeout or a closed sheet says so, and not "cancelled"', async ({ page, server }) => {
		await offerPasskey(page);
		await page.addInitScript(() => {
			Object.defineProperty(window, 'PublicKeyCredential', { value: function PublicKeyCredential() {}, configurable: true });
			Object.defineProperty(navigator, 'credentials', { value: { get: () => Promise.reject(new DOMException('timed out', 'NotAllowedError')) }, configurable: true });
		});
		await page.goto(url(server, '/login'));
		await page.getByRole('button', { name: 'Sign in with a passkey' }).click();
		await expect(status(page)).toHaveText('The passkey request timed out or was closed. Nothing was sent.');
		await expect(page.getByRole('button', { name: 'Sign in with a passkey' })).toBeFocused();
	});
});

test.describe('signed out', () => {
	const reasons: Record<string, string> = {
		signed_out: 'You signed out.',
		idle: 'You were signed out after 12 hours without activity.',
		expired: 'You were signed out because the 7-day session limit was reached.',
		step_up: 'You were signed out after too many wrong confirmation codes.',
		credentials: 'You were signed out because your password or authenticator changed.',
		revoked: 'This session was ended from another device.',
		ended: 'Your session ended or you are not signed in.'
	};
	test('every reason is shown in the same card, with a Sign in again button', async ({ page, server }) => {
		for (const [reason, text] of Object.entries(reasons)) {
			await page.goto(url(server, `/signed-out?reason=${reason}`));
			await expect(h1(page, 'Signed out')).toBeVisible();
			await expect(page.locator('main.auth #why')).toHaveText(text);
			await expect(page.getByRole('link', { name: 'Sign in again' })).toHaveAttribute('href', '/login');
		}
		const box = (await page.locator('main.auth').boundingBox())!;
		expect(Math.abs(box.x + box.width / 2 - page.viewportSize()!.width / 2)).toBeLessThanOrEqual(2);
		await expectNoAxeViolations(page, 'signed out');
	});
});

test.describe('two-factor step', () => {
	test('typing fills the cells and the active cell has the ring and a caret', async ({ page, server }) => {
		await toTwoFactor(page, server);
		const code = page.getByLabel('Code from your authenticator');
		await expect(page.locator('.otp .cell')).toHaveCount(6);
		await expect(page.locator('.otp .grp')).toHaveCount(2);
		await code.focus();
		await expect(page.locator('.otp .cell.cur')).toHaveCount(1);
		await code.pressSequentially('482');
		const cells = page.locator('.otp .cell');
		await expect(cells.nth(0)).toHaveText('4');
		await expect(cells.nth(2)).toHaveText('2');
		await expect(cells.nth(3)).toHaveClass(/cur/);
		await expect(cells.nth(0)).toHaveClass(/filled/);
		const forced = await page.evaluate(() => matchMedia('(forced-colors: active)').matches);
		if (!forced) await expect(cells.nth(3)).toHaveCSS('box-shadow', /0px 0px 0px 2px/);
		else await expect(cells.nth(3)).toHaveCSS('outline-width', '2px');
		const box = (await cells.nth(0).boundingBox())!;
		const narrow = page.viewportSize()!.width <= 360;
		if (narrow) expect(box.width).toBeGreaterThanOrEqual(34); // the cells shrink with the card instead of overflowing it
		else expect(Math.round(box.width)).toBe(48);
		expect(box.width).toBeLessThanOrEqual(48);
		expect(Math.round(box.height)).toBe(narrow ? 52 : 56);
		const gap = (await cells.nth(3).boundingBox())!.x - (await cells.nth(2).boundingBox())!.x - (await cells.nth(2).boundingBox())!.width;
		expect(gap).toBeGreaterThanOrEqual(8); // the group gap is wider than the 6 px between cells
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no sideways scroll').toBe(true);
		await code.click(); // the drawn cells have no caret: the real one stays at the end, wherever it is tapped
		expect(await code.evaluate((el: HTMLInputElement) => [el.selectionStart, el.selectionEnd])).toEqual([3, 3]);
		await expect(code).not.toHaveAttribute('maxlength', /.+/);
		await code.fill('4829137'); // a seventh digit (a paste with a stray one) is cut to six
		await expect(code).toHaveValue('482913');
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'no sideways scroll at any width').toBe(true);
		await expectNoAxeViolations(page, 'two-factor, typing');
	});

	test('pasting "482 913" fills six cells and sends nothing before Verify', async ({ page, server }) => {
		await toTwoFactor(page, server);
		let posts = 0;
		page.on('request', (r) => r.url().includes('/auth/2fa') && posts++);
		const code = page.getByLabel('Code from your authenticator');
		await code.fill('482 913');
		await expect(code).toHaveValue('482913');
		await expect(page.locator('.otp .cell.filled')).toHaveCount(6);
		await expect(page.locator('.otp .cell').nth(5)).toHaveText('3');
		await expect(page.locator('.otp .cell').nth(5)).toHaveClass(/cur/); // a full code keeps the last cell active
		await page.waitForTimeout(400);
		expect(posts).toBe(0);
	});

	test('a wrong code: red borders on every cell, the message below, described, alert focused, cells cleared', async ({ page, server }) => {
		await toTwoFactor(page, server);
		const code = page.getByLabel('Code from your authenticator');
		await code.fill('000000');
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page)).toBeFocused();
		await expect(alert(page).locator('[data-icon="error"]')).toHaveCount(1);
		await expect(code).toHaveValue('');
		await expect(code).toHaveAttribute('aria-invalid', 'true');
		const msg = page.locator('#code-error');
		await expect(msg).toHaveText('That code is wrong. Enter the next code your app shows.');
		await expect(code).toHaveAccessibleDescription(/That code is wrong\. Enter the next code your app shows\..*The 6 digits your app shows now/);
		const red = await page.evaluate(() => {
			const p = document.createElement('span');
			p.style.color = 'var(--red)';
			document.body.append(p);
			const c = getComputedStyle(p).color;
			p.remove();
			return c;
		});
		for (const cell of await page.locator('.otp .cell').all()) {
			const forced = await page.evaluate(() => matchMedia('(forced-colors: active)').matches);
			if (!forced) await expect(cell).toHaveCSS('border-top-color', red);
		}
		await expect(msg).toHaveCSS('color', red);
		await expectNoAxeViolations(page, 'two-factor, wrong code (red cells)');
	});

	test('the recovery toggle still moves focus and announces; Not admin? Start again goes to /login', async ({ page, server }) => {
		await toTwoFactor(page, server);
		await page.getByRole('button', { name: 'Use a recovery code instead' }).click();
		await expect(page.getByLabel('Recovery code')).toBeFocused();
		await expect(status(page)).toHaveText('Enter one of your recovery codes instead.');
		await page.getByRole('button', { name: 'Use my authenticator app instead' }).click();
		await expect(page.getByLabel('Code from your authenticator')).toBeFocused();
		await expect(status(page)).toHaveText('Enter the code from your authenticator app instead.');
		await page.getByRole('link', { name: 'Start again' }).click();
		await expect(page).toHaveURL(url(server, '/login'));
		await expect(h1(page, 'Sign in')).toBeVisible();
		await expect(page.getByLabel('Username')).toHaveValue('');
	});

	test('no answer: signing in says to try again; a recovery code may be used up, and that is said', async ({ page, server }) => {
		await page.route('**/api/v1/auth/login', (r) => r.abort());
		await page.goto(url(server, '/login'));
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill(PASSWORD);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(alert(page)).toHaveText('Could not reach the server. Try again.');
		await page.unroute('**/api/v1/auth/login');
		await toTwoFactor(page, server);
		await page.route('**/api/v1/auth/2fa', (r) => r.abort());
		await page.getByRole('button', { name: 'Use a recovery code instead' }).click();
		await page.getByLabel('Recovery code').fill('aaaa-bbbb-cccc-dddd');
		await page.getByRole('button', { name: 'Verify' }).click();
		await expect(alert(page)).toContainText('may or may not have gone through: if this recovery code is refused now, use another one.');
	});

	test('"Use a passkey instead" waits and cancels like sign-in: polite status, empty alert, focus back, nothing sent', async ({ page, server }) => {
		await offerPasskey(page);
		await holdPasskey(page);
		let sent = 0;
		await page.route('**/api/v1/auth/2fa', (r) => {
			sent++;
			return r.fulfill({ status: 500, ...json({}) });
		});
		await toTwoFactor(page, server);
		const btn = page.getByRole('button', { name: 'Use a passkey instead' });
		await expect(btn.locator('[data-icon="fingerprint"]')).toHaveCount(1);
		await btn.click();
		await expect(h1(page, 'Waiting for your passkey')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await expectNoAxeViolations(page, 'two-factor, waiting for a passkey');
		await page.getByRole('button', { name: 'Cancel' }).click();
		await expect(status(page)).toHaveText('The passkey request was cancelled. Nothing was sent.');
		await expect(alert(page)).toHaveText('');
		await expect(btn).toBeFocused();
		expect(sent).toBe(0);
	});

	test('the caret blinks only without reduced motion', async ({ page, server }) => {
		await toTwoFactor(page, server);
		await page.getByLabel('Code from your authenticator').focus();
		const reduced = await page.evaluate(() => matchMedia('(prefers-reduced-motion: reduce)').matches);
		const blinking = () => page.evaluate(() => document.getAnimations().filter((a) => ((a as CSSAnimation).animationName ?? '').includes('caret')).length);
		if (reduced) expect(await blinking()).toBe(0);
		else await expect.poll(blinking).toBeGreaterThan(0);
	});

	test('the "minute left" status has the warning icon and does not move focus', async ({ page, server }) => {
		await page.clock.install();
		await toTwoFactor(page, server);
		const code = page.getByLabel('Code from your authenticator');
		await code.focus();
		await page.clock.runFor(241_000);
		await expect(status(page)).toHaveText('About a minute left to enter your code.');
		await expect(status(page).locator('[data-icon="warn"]')).toHaveCount(1);
		await expect(code).toBeFocused();
	});
});
