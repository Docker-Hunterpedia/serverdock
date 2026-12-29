import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test, target } from './fixtures';
import { mockAction } from './domains-helpers';

// Plan 0013 (M4b): the passkey screens. The e2e server answers on 127.0.0.1, which can never be a
// WebAuthn RP ID, so the browser's navigator.credentials is replaced by a stub and the passkey
// endpoints are faked. The WebAuthn checks themselves (origin, RP ID, signature, counter,
// single-use challenges) are tested in Go with a software authenticator
// (internal/auth/passkeys_test.go, internal/api/passkeyflow_test.go).
test.use({ storageState: { cookies: [], origins: [] } });

const status = (page: Page) => page.locator('.alerts [role="status"]');
const json = (data: unknown) => ({ contentType: 'application/json', body: JSON.stringify(data) });
const REQ = { challenge: 'Y2hhbGxlbmdl', rp_id: 'panel.example.com', allow_credentials: [], timeout_ms: 120000 };

/** Replaces navigator.credentials with a stub that answers like an authenticator (or cancels). */
async function stubCredentials(page: Page, mode: 'ok' | 'cancel' = 'ok') {
	await page.addInitScript((m) => {
		const buf = (s: string) => new TextEncoder().encode(s).buffer;
		const fake = {
			rawId: buf('cred-1'),
			response: {
				clientDataJSON: buf('{}'),
				authenticatorData: buf('ad'),
				signature: buf('sig'),
				getPublicKey: () => buf('spki'),
				getAuthenticatorData: () => buf('ad'),
				getPublicKeyAlgorithm: () => -7,
				getTransports: () => ['internal']
			}
		};
		// As a real authenticator does: it keeps the user handle it was given, and returns it at every sign-in.
		let kept: BufferSource = buf('handle');
		const answer = async (o?: CredentialCreationOptions) => {
			if (m === 'cancel') throw new DOMException('cancelled', 'NotAllowedError');
			kept = o?.publicKey?.user?.id ?? kept;
			return { ...fake, response: { ...fake.response, userHandle: kept } };
		};
		Object.defineProperty(window, 'PublicKeyCredential', { value: function PublicKeyCredential() {}, configurable: true });
		Object.defineProperty(navigator, 'credentials', { value: { create: answer, get: answer }, configurable: true });
	}, mode);
}

test.describe('sign-in', () => {
	test('the passkey button shows only when the server offers it, and signs in', async ({ page, server, admin }) => {
		await stubCredentials(page);
		// On the IP address (the real server's answer) there is no passkey button.
		await page.goto(`${server.baseURL}/login`);
		await expect(page.getByRole('heading', { level: 1, name: 'Sign in' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Sign in with a passkey' })).toHaveCount(0);
		// On the panel domain the server says passkey_sign_in.
		await page.route('**/api/v1/setup/status', (r) => r.fulfill(json({ setup_required: false, server_time: new Date().toISOString(), passkey_sign_in: true })));
		const seen: unknown[] = [];
		await page.route('**/api/v1/auth/passkey/begin', (r) => r.fulfill(json(REQ)));
		await page.route('**/api/v1/auth/passkey/login', async (r) => {
			seen.push(r.request().postDataJSON());
			// Sign in for real behind the fake, so the Overview that follows works.
			const state = await signIn(page, server, admin);
			void state;
			return r.fulfill(json({ username: admin.username, csrf: 'x', notice: {} }));
		});
		await page.goto(`${server.baseURL}/login`);
		const btn = page.getByRole('button', { name: 'Sign in with a passkey' });
		await expect(btn).toBeVisible();
		await expectNoAxeViolations(page, 'sign-in with a passkey offered');
		const box = await btn.boundingBox();
		expect(box!.height).toBeGreaterThanOrEqual(target(page));
		await btn.click();
		await expect(page).toHaveURL(`${server.baseURL}/`);
		const sent = seen[0] as { assertion: Record<string, string> };
		expect(Object.keys(sent.assertion).sort()).toEqual(['authenticator_data', 'client_data_json', 'credential_id', 'signature', 'user_handle']);
		expect(sent.assertion.user_handle).toBe('aGFuZGxl'); // base64url of "handle"
		expect(sent.assertion.credential_id).toBe('Y3JlZC0x'); // base64url of "cred-1"
	});

	test('a cancelled passkey prompt sends nothing and says so; a refusal is an alert', async ({ page, server }) => {
		await stubCredentials(page, 'cancel');
		await page.route('**/api/v1/setup/status', (r) => r.fulfill(json({ setup_required: false, server_time: new Date().toISOString(), passkey_sign_in: true })));
		await page.route('**/api/v1/auth/passkey/begin', (r) => r.fulfill(json(REQ)));
		let logins = 0;
		await page.route('**/api/v1/auth/passkey/login', (r) => {
			logins++;
			return r.fulfill({ status: 401, ...json({ error: { code: 'passkey_invalid', message: 'That passkey was not accepted. Try another one, or sign in with your password.', request_id: 'r' } }) });
		});
		await page.goto(`${server.baseURL}/login`);
		await page.getByRole('button', { name: 'Sign in with a passkey' }).click();
		await expect(status(page)).toContainText('The passkey request timed out or was closed. Nothing was sent.');
		expect(logins).toBe(0);
		// Now an authenticator that answers, and a server that refuses.
		await page.evaluate(() => {
			const buf = (s: string) => new TextEncoder().encode(s).buffer;
			const r = { clientDataJSON: buf('{}'), authenticatorData: buf('a'), signature: buf('s'), userHandle: buf('handle') };
			Object.defineProperty(navigator, 'credentials', { value: { get: async () => ({ rawId: buf('x'), response: r }) }, configurable: true });
		});
		await page.getByRole('button', { name: 'Sign in with a passkey' }).click();
		await expect(page.getByRole('alert')).toContainText('That passkey was not accepted.');
		await expect(page.getByRole('alert')).toBeFocused();
		await expectNoAxeViolations(page, 'sign-in, passkey refused');
	});
});

test.describe('Settings › Security › Passkeys', () => {
	test('on the IP address: the list and a link to the panel domain, no add form', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/security/passkeys`);
		const section = page.getByTestId('passkeys');
		await expect(section.getByRole('heading', { level: 2, name: 'Passkeys' })).toBeVisible();
		await expect(section.getByText('No passkeys yet.')).toBeVisible();
		await expect(section.getByText('Passkeys need a panel domain with a trusted certificate.')).toBeVisible();
		await expect(section.getByRole('button', { name: 'Add a passkey…' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'Security with passkeys (IP)');
	});

	test('on the panel domain: add with step-up, list, remove', async ({ page, server, admin }) => {
		await stubCredentials(page);
		await signIn(page, server, admin);
		const row = { id: 7, name: 'work laptop', credential_hint: 'a1b2c3d4', transports: ['internal'], backup_eligible: true, rp_id: 'panel.example.com', usable_here: true, created_at: '2026-12-10T10:00:00Z' };
		const old = { ...row, id: 3, name: 'old key', backup_eligible: false, rp_id: 'old.example.com', usable_here: false, last_used_at: '2026-12-01T10:00:00Z' };
		let list = [old];
		await page.route('**/api/v1/actions/auth.passkeys_list', (r) => r.fulfill(json({ data: { passkeys: list, available: true, panel_domain: 'panel.example.com' } })));
		let begins = 0;
		await page.route('**/api/v1/actions/auth.passkey_register_begin', (r) => {
			begins++;
			if (begins === 1) return r.fulfill({ status: 403, ...json({ error: { code: 'mfa_required', message: 'A fresh code is needed.', request_id: 'r' } }) });
			return r.fulfill(json({ data: { challenge: 'Y2g', rp_id: 'panel.example.com', user_handle: 'dQ', user_name: 'admin', exclude_credentials: [], timeout_ms: 120000 } }));
		});
		const sent: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/auth.passkey_register', (r) => {
			sent.push(r.request().postDataJSON());
			list = [old, row];
			return r.fulfill(json({ data: row }));
		});
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill(json({})));
		await page.goto(`${server.baseURL}/settings/security/passkeys`);
		const section = page.getByTestId('passkeys');
		await expect(section.getByText('Not usable: made for old.example.com').filter({ visible: true }).first()).toBeVisible();
		await expectNoAxeViolations(page, 'Security with passkeys (domain)');
		// An empty name is refused before anything is sent.
		await section.getByRole('button', { name: 'Add a passkey…' }).click();
		const add = page.getByRole('dialog', { name: 'Add a passkey' });
		await add.getByRole('button', { name: 'Add passkey…' }).click();
		await expect(add.getByLabel('Passkey name')).toBeFocused();
		expect(begins).toBe(0);
		await add.getByLabel('Passkey name').fill('work laptop');
		await add.getByRole('button', { name: 'Add passkey…' }).click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(step).toBeVisible();
		await step.getByLabel('Code from your authenticator').fill('123456');
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(status(page)).toContainText('Passkey “work laptop” added.');
		await expect(section.getByText('Usable at panel.example.com').filter({ visible: true }).first()).toBeVisible();
		expect(sent[0].name).toBe('work laptop');
		expect(Object.keys(sent[0].response as object).sort()).toEqual(['algorithm', 'authenticator_data', 'client_data_json', 'credential_id', 'public_key', 'transports']);
		// Remove: a confirm dialog, then the row is gone.
		await mockAction(page, 'auth.passkey_remove', { removed: 1, name: 'old key' });
		await section.getByRole('button', { name: 'Remove passkey old key' }).filter({ visible: true }).first().click();
		const dlg = page.getByRole('dialog', { name: 'Remove this passkey?' });
		await expect(dlg).toContainText('Your password, authenticator app and recovery codes are not changed.');
		await dlg.getByRole('button', { name: 'Remove passkey' }).click();
		await expect(status(page)).toContainText('Passkey “old key” removed.');
		await expect(section.getByText('Not usable: made for old.example.com')).toHaveCount(0);
		await expectNoAxeViolations(page, 'Security after removing a passkey');
	});
});
