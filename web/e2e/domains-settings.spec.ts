import type { Page } from '@playwright/test';
import { expectDialogStart, countApiRequests, expect, expectNoAxeViolations, expectSettingsCrumb, signIn, test } from './fixtures';
import { dom, mockAction, mockDomains, msg, PANEL_IDLE, refusal } from './domains-helpers';
import { attentionKind, mockServices, seedService, serviceFixture } from './seed';

// Plan 0006 step 13: Settings > HTTPS, Settings > Panel address, the re-secure checklist, the Overview, the
// Services list's Domain column and the refused IP sign-in page. Faked answers show every state; the
// server's own answers are tested in Go and, with Pebble, in domains.pebble.spec.ts.
test.use({ storageState: { cookies: [], origins: [] } });
test.setTimeout(90_000);

const status = (page: Page) => page.getByRole('main').getByRole('status').first(); // the sidebar has a status of its own on Settings pages
const ACME_CONN = msg('acme_connection', "▲ Let's Encrypt couldn't connect", "Let's Encrypt couldn't reach 198.51.100.20 on port 80 or 443.", 'Open ports 80 and 443 to the internet.');



/** A 403 mfa_required the first time, then the answer: the step-up dialog is shown between them. */
async function stepUpThen(page: Page, name: string, data: unknown, seen: unknown[] = []) {
	let n = 0;
	await page.route(`**/api/v1/actions/${name}`, (r) => {
		seen.push(r.request().postDataJSON());
		n++;
		if (n === 1) return r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify(refusal('mfa_required', 'A fresh code is needed.')) });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data }) });
	});
}
async function typeCode(page: Page, verb: string) {
	await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ contentType: 'application/json', body: '{}' }));
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toBeVisible();
	await expect(step.getByLabel('Code from your authenticator')).toBeFocused();
	await expect(step.getByRole('button', { name: verb })).toBeVisible();
	await step.getByLabel('Code from your authenticator').fill('123456');
	await step.getByRole('button', { name: verb }).click();
	await expect(step).toBeHidden();
}

test.describe('Settings > HTTPS', () => {
	test('no email, then save one, then an invalid one (real server)', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/https`);
		await expect(page.getByRole('heading', { name: 'HTTPS', level: 1 })).toBeVisible();
		await expectSettingsCrumb(page, 'HTTPS');
		await expect(page.getByText("Let's Encrypt (production)")).toBeVisible();
		await expect(page.getByText('Read only.')).toBeVisible();
		await expectNoAxeViolations(page, 'Settings HTTPS');
		const field = page.getByLabel('Contact email (optional)');
		await field.fill('not an email');
		await page.getByRole('button', { name: 'Save contact email' }).click();
		await expect(page.getByRole('alert')).toBeFocused();
		await expect(field).toHaveAttribute('aria-invalid', 'true');
		await expectNoAxeViolations(page, 'Settings HTTPS, refused');
		await field.fill('ops@example.com');
		await page.getByRole('button', { name: 'Save contact email' }).click();
		await expect(status(page)).toContainText('Contact email saved.', { timeout: 30_000 });
		await expect(field).not.toBeFocused();
		await page.reload();
		await expect(field).toHaveValue('ops@example.com');
	});

	test('custom authority by flag, no roots, contact problem, addresses from a check', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockAction(page, 'acme.get', { ca: 'custom', email_set: false });
		await mockDomains(page, [{ name: 'a.example.com', state: 'needs_action', code: 'acme_contact_default', message: msg('acme_contact_default', '▲ Contact email problem', "Let's Encrypt rejected the account contact default.", 'Set a contact email in Settings > HTTPS.') }], { no_roots: true });
		await mockAction(page, 'domains.check', { name: 'shop.example.com', checked_at: '2026-12-02T14:00:00Z', code: 'dns_ok', stored: false, server_addrs: ['203.0.113.7', '2001:db8::7'], findings: [], message: msg('dns_ok', '● DNS points here', 'x', 'Nothing.') });
		await page.goto(`${server.baseURL}/settings/https`);
		await expect(page.getByText('The server flag --acme-directory.')).toBeVisible();
		await expect(page.getByText("Can't check trust")).toBeVisible();
		await expect(page.getByText('Contact email problem')).toBeVisible();
		await page.getByLabel('Domain name to check').fill('shop.example.com');
		await page.getByRole('button', { name: 'Check DNS' }).click();
		await expect(page.getByText('203.0.113.7')).toBeVisible();
		await expect(page.getByText('2001:db8::7')).toBeVisible();
		await expectNoAxeViolations(page, 'Settings HTTPS, every notice');
	});
});

test('a DNS check that cannot reach the server says only that', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'acme.get', { ca: 'custom', email_set: false });
	await mockDomains(page, []);
	await page.route('**/api/v1/actions/domains.check', (r) => r.abort());
	await page.goto(`${server.baseURL}/settings/https`);
	await page.getByLabel('Domain name to check').fill('shop.example.com');
	await page.getByRole('button', { name: 'Check DNS' }).click();
	await expect(page.locator('main')).toContainText('Could not reach the server.');
	await expect(page.locator('main')).not.toContainText('Nothing was changed');
});

test.describe('Settings > Panel address', () => {
	test('not set: Check DNS warns about Cloudflare without refusing; Save asks, then needs a code', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockAction(page, 'panel.status', PANEL_IDLE);
		await mockAction(page, 'domains.check', { name: 'panel.example.com', checked_at: '2026-12-02T14:00:00Z', code: 'dns_cloudflare', stored: false, server_addrs: ['203.0.113.7'], findings: [], message: msg('dns_cloudflare', "◇ Behind Cloudflare's proxy", 'Requests for panel.example.com go to Cloudflare first (orange cloud).', 'This works with automatic HTTPS or an Origin certificate.') });
		const seen: unknown[] = [];
		await stepUpThen(page, 'panel.set_domain', { changed: true, applied: true, domain: 'panel.example.com' }, seen);
		await page.goto(`${server.baseURL}/settings/panel`);
		await expect(page.getByText(/You open the panel at https:\/\/127\.0\.0\.1:\d+\. Its certificate is self-signed/)).toBeVisible();
		await expect(page.getByText('Once the domain works, signing in on the IP address is switched off, except over an SSH tunnel.')).toBeVisible();
		await expectNoAxeViolations(page, 'Panel address, unset');
		await page.locator('#f-panel').fill('panel.example.com');
		const check = page.getByRole('button', { name: 'Check DNS' });
		await check.click();
		await expect(page.getByTestId('dns-result')).toContainText('we advise against this. Cloudflare can see everything you do here');
		await expect(check).toBeFocused();
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'setting_up' });
		const save = page.getByRole('button', { name: 'Save panel domain' });
		await save.click();
		const dlg = page.getByRole('dialog', { name: 'Use panel.example.com as the panel address?' });
		await expect(dlg).toContainText('Your first visit to the domain needs a new sign-in.');
		await expect(dlg).not.toContainText('signed out.'); // the first name: nobody is signed out
		await expectDialogStart(dlg);
		await page.keyboard.press('Escape');
		await expect(save).toBeFocused();
		expect(seen).toHaveLength(0);
		await save.click();
		await dlg.getByRole('button', { name: 'Use panel.example.com' }).click();
		await typeCode(page, 'Use panel.example.com');
		await expect(status(page)).toContainText('ServerDock is getting a certificate for panel.example.com');
		await expect(page.getByText('Setting up HTTPS')).toBeVisible();
		expect(seen).toHaveLength(2);
	});

	test('states: setting up, trusted (open link, redirect text), failed, keep-IP by flag', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const set = (o: Record<string, unknown>) => mockAction(page, 'panel.status', { ...PANEL_IDLE, ...o });
		await set({ domain: 'panel.example.com', state: 'setting_up' });
		await page.goto(`${server.baseURL}/settings/panel`);
		await expect(page.getByText('Setting up HTTPS')).toBeVisible();
		await expectNoAxeViolations(page, 'Panel address, setting up');
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await set({ domain: 'panel.example.com', state: 'secure', trusted: true, trusted_for_redirects: true });
		await page.reload();
		await expect(page.getByRole('link', { name: 'Open the panel at https://panel.example.com' })).toBeVisible();
		await expect(page.getByText('Requests to this address are sent to the domain.')).toBeVisible();
		await expectNoAxeViolations(page, 'Panel address, trusted');
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await set({ domain: 'panel.example.com', state: 'needs_action', code: 'acme_connection', message: ACME_CONN });
		await page.reload();
		await expect(page.getByText("The domain doesn't work yet, so nothing is redirected.")).toBeVisible();
		await expect(page.getByText("Let's Encrypt couldn't connect").first()).toBeVisible();
		await page.unrouteAll({ behavior: 'ignoreErrors' });
		await set({ domain: 'panel.example.com', state: 'secure', trusted: true, trusted_for_redirects: false, keep_ip: true, keep_ip_source: 'flag' });
		await page.reload();
		const sw = page.getByRole('switch', { name: /Keep the panel working on the IP address/ });
		await expect(sw).toBeChecked();
		await expect(sw).toHaveAttribute('aria-disabled', 'true');
		await expect(sw).toHaveAccessibleDescription(/On, set by the server flag --panel-keep-ip/);
		await sw.click({ force: true }); // aria-disabled: Playwright would wait for it to be enabled
		await expect(sw).toBeChecked();
		await expectNoAxeViolations(page, 'Panel address, keep-IP by flag');
	});

	test('keep-IP switch asks for no code and snaps back when refused', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'secure', trusted: true, trusted_for_redirects: true });
		const seen: unknown[] = [];
		await page.route('**/api/v1/actions/panel.set_keep_ip', (r) => (seen.push(r.request().postDataJSON()), r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { applied: true, keep_ip: true, keep_ip_source: 'switch' } }) })));
		await page.goto(`${server.baseURL}/settings/panel`);
		const sw = page.getByRole('switch', { name: /Keep the panel working on the IP address/ });
		await sw.click();
		await expect(status(page)).toContainText('The IP address keeps working.');
		await expect(page.getByRole('dialog', { name: 'Confirm it is you' })).toHaveCount(0);
		expect(seen).toEqual([{ on: true }]);
		// A refusal puts the switch back to what the server has.
		await page.unroute('**/api/v1/actions/panel.set_keep_ip');
		await mockAction(page, 'panel.set_keep_ip', refusal('conflict', 'Not now.'), 409);
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'secure', trusted: true, keep_ip: true, keep_ip_source: 'switch' });
		await page.reload();
		await expect(sw).toBeChecked();
		await sw.click();
		await expect(page.getByRole('alert')).toContainText('Not now.');
		await expect(sw).toBeChecked();
	});

	test('clear the panel domain: dialog, then a code', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'secure', trusted: true });
		await stepUpThen(page, 'panel.set_domain', { changed: true, applied: true });
		await page.goto(`${server.baseURL}/settings/panel`);
		await page.getByRole('button', { name: 'Clear panel domain' }).click();
		const dlg = page.getByRole('dialog', { name: 'Stop using panel.example.com for the panel?' });
		await expectDialogStart(dlg);
		await expect(dlg).toContainText('Everyone else is signed out. You stay signed in here.');
		await dlg.getByRole('button', { name: 'Stop using panel.example.com' }).click();
		await typeCode(page, 'Stop using panel.example.com');
		await expect(status(page)).toContainText('The panel no longer uses panel.example.com.');
	});
});

test.describe('Security checklist, Overview, Services, sign-in', () => {
	const CHECK = { state: 'pending', pending: true, domain: 'panel.example.com', message: 'm', items: [{ action: 'auth.totp_reenroll_begin', label: 'Set up your authenticator again' }, { action: 'auth.password_change', label: 'Change your password' }, { action: 'auth.recovery_regenerate', label: 'Make new recovery codes' }] };

	test('the checklist on the IP address links to the panel domain; Dismiss asks, then needs a code', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'secure', trusted: true, checklist: CHECK });
		await page.goto(`${server.baseURL}/settings/security`);
		const box = page.getByTestId('checklist');
		await expect(box.getByRole('heading', { name: 'Make your sign-in safe again' })).toBeVisible();
		await expect(box).toContainText('Each link opens https://panel.example.com in this tab');
		await expect(box.getByRole('link', { name: 'Set up your authenticator again at panel.example.com' })).toHaveAttribute('href', 'https://panel.example.com/settings/security/sign-in#totp-heading');
		await expectNoAxeViolations(page, 'Security, checklist');
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'secure', trusted: true });
		await stepUpThen(page, 'auth.totp_reenrol_dismiss', { dismissed: true });
		await box.getByRole('button', { name: 'Dismiss this checklist' }).click();
		const dlg = page.getByRole('dialog', { name: 'Dismiss the checklist?' });
		await expectDialogStart(dlg);
		await dlg.getByRole('button', { name: 'Dismiss the checklist' }).click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ contentType: 'application/json', body: '{}' }));
		await step.getByLabel('Code from your authenticator').fill('123456');
		await step.getByRole('button', { name: 'Dismiss the checklist' }).click();
		await expect(page.getByTestId('checklist')).toHaveCount(0);
		await expect(status(page)).toContainText('The checklist was dismissed.');
	});

	test('Overview: every kind of entry, urgent first; no Try again for the proxy; setting up sends no requests', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
		await signIn(page, server, admin);
		const exp = { sha256: 'b'.repeat(64) };
		await mockDomains(
			page,
			[
				{ name: 'doc.example.com', source: 'upload', state: 'secure', code: 'byo_expiring', days_left: 30, ...exp, message: msg('byo_expiring', '◇ Expires in 30 days', 'The uploaded certificate expires on 2027-01-01 09:12 UTC.', 'Replace it.') },
				{ name: 'blog.example.com', state: 'paused', code: 'acme_paused', message: msg('acme_paused', '⏸ Paused', 'Several attempts failed recently.', 'Wait.') },
				{ name: 'cdn.example.com', source: 'upload', state: 'expired', code: 'byo_expired', ...exp, message: msg('byo_expired', '✕ Certificate expired', 'The uploaded certificate expired on 2026-11-28 09:12 UTC.', 'Replace it now.') },
				{ name: 'soon.example.com', source: 'upload', state: 'needs_action', code: 'byo_expiring', days_left: 3, ...exp, message: msg('byo_expiring', '▲ Expires in 3 days', 'The uploaded certificate expires on 2026-12-05 09:12 UTC.', 'Replace it.') },
				{ name: 'd1.example.com', state: 'needs_action', code: 'acme_connection', message: ACME_CONN },
				{ name: 'new.example.com', state: 'setting_up' }
			],
			{ config_error: 'invalid host name in route for api.example.org' }
		);
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', state: 'needs_action', code: 'acme_connection', message: ACME_CONN, keep_ip: true, trusted: false, checklist: CHECK });
		const reqs = countApiRequests(page);
		await page.clock.install();
		await page.goto(`${server.baseURL}/`);
		const dom = attentionKind(page, 'domain');
		await expect(dom.first()).toBeVisible();
		const names = await dom.allInnerTexts();
		expect(names.map((t) => t.split(':')[0].replace(/^\S+\s+/, ''))).toEqual(['cdn.example.com', 'soon.example.com', 'd1.example.com', 'blog.example.com', 'doc.example.com']);
		await expect(dom.getByRole('link', { name: 'Replace certificate for cdn.example.com' })).toBeVisible();
		await expect(dom.getByRole('button', { name: 'Try again now for blog.example.com' })).toBeVisible();
		const proxy = attentionKind(page, 'proxy');
		await expect(proxy).toContainText("couldn't apply the latest configuration: invalid host name in route for api.example.org");
		await expect(proxy.getByRole('link', { name: /Open Domains/ })).toBeVisible();
		await expect(page.getByRole('button', { name: /apply proxy configuration/ })).toHaveCount(0); // not built
		await expect(attentionKind(page, 'panel').first()).toContainText("panel.example.com (the panel's own certificate)");
		await expect(attentionKind(page, 'panel').getByRole('link', { name: 'Open the checklist' })).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, every kind');
		reqs.reset();
		await page.clock.runFor(60_000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]); // a domain setting up sends nothing from the Overview
		// The Overview has no Domains setting up card; the service's Domains tab says it (plan 0017 D7).
		await expect(page.getByTestId('setting-up')).toHaveCount(0);
		await page.goto(`${server.baseURL}/services/shop/api/domains`);
		await expect(page.locator('[data-row="new.example.com"]:visible')).toContainText('Setting up HTTPS');
	});

	test('Services list: the Address column shows the primary domain and its state, and "Not exposed"', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockServices(page, [
			serviceFixture({ project: 'shop', name: 'api', domains: [dom({ name: 'shop.example.com', state: 'secure', primary: true }), dom({ name: 'b.example.com', state: 'secure' }), dom({ name: 'c.example.com', state: 'secure' })] }),
			serviceFixture({ project: 'shop', name: 'site', domains: [dom({ name: 'www.example.com', state: 'needs_action', code: 'acme_connection', message: ACME_CONN, primary: true })] }),
			serviceFixture({ project: 'shop', name: 'db' })
		]);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.locator('[data-row="shop/api"]:visible')).toContainText('shop.example.com');
		await expect(page.locator('[data-row="shop/api"]:visible')).toContainText('and 2 more');
		await expect(page.locator('[data-row="shop/site"]:visible')).toContainText("Needs action");
		await expect(page.locator('[data-row="shop/db"]:visible')).toContainText('Not exposed');
		await expectNoAxeViolations(page, 'Services, Address column');
	});

	test('the refused IP sign-in page shows the link, not an error', async ({ page, server, admin: _admin }) => {
		await page.route('**/api/v1/auth/login', (r) => r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ ...refusal('sign_in_elsewhere', 'Sign in at https://panel.example.com'), sign_in_url: 'https://panel.example.com' }) }));
		await page.goto(`${server.baseURL}/login`);
		await page.getByLabel('Username').fill('admin');
		await page.getByLabel('Password').fill('whatever password 1');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		const box = page.getByTestId('sign-in-elsewhere');
		await expect(box).toContainText("We did not sign you in. Sign in at the panel's secure address.");
		await expect(box.getByRole('heading')).toBeFocused();
		await expect(box.getByRole('link', { name: 'Sign in at https://panel.example.com' })).toHaveAttribute('href', 'https://panel.example.com');
		await expect(box).toContainText('through an SSH tunnel to https://localhost');
		await expect(page.getByRole('alert').filter({ hasText: /./ })).toHaveCount(0);
		await expect(page.locator('input[type=password]')).toHaveCount(0);
		await expectNoAxeViolations(page, 'refused sign-in');
	});

	test('New service: the optional Domain field and its errors', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		const f = page.getByLabel('Domain (optional)');
		await expect(f).toHaveAccessibleDescription(/Serve this service on its own name.*automatic Let's Encrypt certificate/);
		await f.fill('shop.example.com');
		await page.getByLabel('Name', { exact: true }).fill('web');
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.getByLabel('Port your app listens on (optional)')).toHaveAttribute('aria-invalid', 'true');
		await page.getByLabel('Port your app listens on (optional)').fill('80');
		await mockAction(page, 'services.create', refusal('conflict', 'domain: shop.example.com is already used by the service worker'), 409);
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.getByRole('alert')).toBeFocused();
		await expect(f).toHaveAttribute('aria-invalid', 'true');
		await expect(f).toHaveAccessibleDescription(/already used by the service worker/);
		await expectNoAxeViolations(page, 'New service, domain error');
	});
});
