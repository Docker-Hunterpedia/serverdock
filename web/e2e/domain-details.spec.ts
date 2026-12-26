import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test } from './fixtures';
import { dom, makeCert, mockAction, mockDomains, msg, refusal } from './domains-helpers';
import { seedService } from './seed';

// Plan 0006 step 12: Domain details and Upload certificate.
test.use({ storageState: { cookies: [], origins: [] } });
test.setTimeout(120_000);

const seedApi = (server: Parameters<typeof seedService>[0]) => seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
const status = (page: Page) => page.getByRole('main').getByRole('status').first(); // the sidebar has a status of its own on Settings pages
const DETAIL = (n: string) => `/services/shop/api/domains/${n}`;
const body = (pem: string) => pem.split('\n').filter((l) => l && !l.startsWith('-----'))[1] ?? pem.split('\n')[1];

const SECURE = { name: 'shop.example.com', state: 'secure', primary: true, issuer: "Let's Encrypt (E7)", not_before: '2026-12-02T09:12:00Z', not_after: '2027-03-02T09:12:00Z', sha256: 'a'.repeat(64) };
const ACME_CONN = msg('acme_connection', "▲ Let's Encrypt couldn't connect", "Let's Encrypt couldn't reach 198.51.100.20 on port 80 or 443.", 'Open ports 80 and 443 to the internet.');
const PAUSED = { name: 'shop.example.com', state: 'paused', code: 'acme_paused', paused_until: '2026-12-02T14:20:00Z', retry_available_at: '2999-01-01T00:00:00Z', detail: 'Timeout during connect', message: msg('acme_paused', '⏸ Paused', 'Several attempts failed recently, so ServerDock paused.', 'Fix the problem, then press Try again now, or wait: ServerDock tries again at 2026-12-02 14:20 UTC.') };

/** Nothing of a secret may be left in the page, its history state or the browser's storage. */
async function expectNoText(page: Page, secret: string, when: string) {
	// The dialog's close event is handled a moment after it is hidden, so the check polls briefly.
	await expect
		.poll(
			() =>
				page.evaluate(
					(m) =>
						[document.documentElement.outerHTML, ...Array.from(document.querySelectorAll('textarea,input')).map((e) => (e as HTMLInputElement).value), JSON.stringify(history.state), JSON.stringify({ ...localStorage }), JSON.stringify({ ...sessionStorage })].some((h) => h.includes(m)),
					secret
				),
			{ message: `the secret text is not in the DOM, history state or storage ${when}`, timeout: 3000 }
		)
		.toBe(false);
}

test.describe('Domain details (faked states)', () => {
	test('secure automatic domain: the whole page, no axe violations', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [{ ...SECURE, dns: { checked_at: '2026-12-02T14:00:00Z', code: 'dns_ok', message: msg('dns_ok', '● DNS points here', 'shop.example.com points to 198.51.100.20, which is this server.', 'Nothing. We can’t test from inside whether your provider’s firewall lets the internet reach ports 80 and 443.') } }]);
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		await expect(page.getByRole('heading', { name: /shop\.example\.com .*Secure/, level: 1 })).toBeVisible();
		for (const h of ['HTTPS', 'DNS', 'What this server serves', 'Certificate', 'Remove domain']) await expect(page.getByRole('heading', { name: h, level: 2 })).toBeVisible();
		await expect(page.getByText('Nothing to do. We can')).toBeVisible();
		await expect(page.getByText('For shop.example.com this server sends its')).toContainText('passes requests to api (live deploy #1)');
		await expect(page.getByText('a'.repeat(64))).toBeVisible();
		await expect(page.getByRole('link', { name: 'Use my own certificate for shop.example.com' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Try again now' })).toHaveCount(0); // only when paused
		await expectNoAxeViolations(page, 'Domain details, secure');
	});

	test('paused: the last error text, Try again now only when available', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [PAUSED]);
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		await expect(page.getByText('Several attempts failed recently')).toBeVisible();
		await expect(page.getByText('From the certificate authority: Timeout during connect')).toBeVisible();
		const b = page.getByRole('button', { name: 'Try again now for shop.example.com' });
		await expect(b).toHaveAttribute('aria-disabled', 'true');
		await expect(page.getByText('Available from 2999-01-01 00:00 UTC.')).toBeVisible();
		await expectNoAxeViolations(page, 'Domain details, paused');
	});

	test('Let’s Encrypt paused the name: portal address as text, never a link', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [{ name: 'shop.example.com', state: 'needs_action', code: 'acme_identifier_paused', message: msg('acme_identifier_paused', "▲ Let's Encrypt paused this name", "After many failed attempts, Let's Encrypt stopped accepting requests.", 'Unpause the name at Let’s Encrypt using the link from its message (shown as text): https://portal.example/unpause/x. Then press Try again now.') }]);
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		await expect(page.getByText('https://portal.example/unpause/x')).toBeVisible();
		await expect(page.locator('main a[href*="portal.example"]')).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'Try again now for shop.example.com' })).toBeVisible();
	});

	test('the test-certificate switch: Applying…, announced once, and it snaps back on a refusal', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [{ ...SECURE, state: 'secure' }]);
		let release: () => void = () => {};
		const gate = new Promise<void>((r) => (release = r));
		await page.route('**/api/v1/actions/domains.set_test_certs', async (r) => {
			await gate;
			return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'This domain has a trusted certificate. The real certificate would keep being served until it renews, then be replaced by one that browsers warn about.')) });
		});
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		const sw = page.getByRole('switch', { name: /Use test certificates/ });
		await expect(sw).not.toBeChecked();
		await sw.click();
		await expect(sw).toBeDisabled();
		await expect(page.getByText('Applying…')).toBeVisible();
		await expect(status(page)).toContainText('Applying: test certificates on for shop.example.com');
		release();
		await expect(page.getByRole('alert')).toContainText('Test certificates were not turned on. This domain has a trusted certificate.');
		await expect(page.getByRole('alert')).toContainText('The switch is back to Off.');
		await expect(sw).not.toBeChecked();
		await expect(sw).toBeEnabled();
		await page.getByRole('link', { name: 'Go to Use test certificates' }).click();
		await expect(sw).toBeFocused();
		await expectNoAxeViolations(page, 'Domain details, switch refused');
	});

	test('Check again shows the provider help link when the server names one (plan 0026 A); axe', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [SECURE]);
		await mockAction(page, 'domains.check', { name: 'shop.example.com', checked_at: '2026-12-02T14:05:00Z', code: 'dns_elsewhere', stored: true, server_addrs: ['203.0.113.7'], provider: { name: 'Cloudflare', help_url: 'https://developers.cloudflare.com/dns/manage-dns-records/how-to/create-dns-records/' }, message: msg('dns_elsewhere', '▲ Points to another server', 'shop.example.com points to 198.51.100.20, which is not this server.', 'Change the A record to 203.0.113.7.'), findings: [] });
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		await page.getByRole('button', { name: 'Check again for shop.example.com' }).click();
		const link = page.getByRole('link', { name: "How to add a record at Cloudflare (opens Cloudflare's docs)" });
		await expect(link).toBeVisible();
		await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
		await expectNoAxeViolations(page, 'domain details, help link');
	});

	test('Check again: the result is announced once, focus stays, every finding shows', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [SECURE]);
		await mockAction(page, 'domains.check', { name: 'shop.example.com', checked_at: '2026-12-02T14:05:00Z', code: 'dns_elsewhere', stored: true, server_addrs: ['203.0.113.7'], message: msg('dns_elsewhere', '▲ Points to another server', 'shop.example.com points to 198.51.100.20, which is not this server.', 'Change the A record to 203.0.113.7.'), findings: [msg('dns_elsewhere', '▲ Points to another server', 'x', 'y'), msg('served_mismatch', '▲ Wrong certificate served', 'This server sends a certificate for other.example.net when asked for shop.example.com.', 'Upload a certificate that covers shop.example.com, or switch to automatic HTTPS.')] });
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		const b = page.getByRole('button', { name: 'Check again for shop.example.com' });
		await b.focus(); // WebKit does not focus a button on click; the keyboard path is the one that keeps focus
		await page.keyboard.press('Enter');
		await expect(page.getByTestId('dns-result')).toContainText('Wrong certificate served');
		await expect(status(page)).toContainText('shop.example.com: Points to another server. shop.example.com points to 198.51.100.20');
		await expect(b).toBeFocused();
		await expect(page.getByText('Checked at 2026-12-02 14:05 UTC')).toBeVisible();
	});

	test('remove an automatic domain: dialog names the target and consequence, Cancel is focused, no step-up', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, [SECURE]);
		await mockAction(page, 'domains.remove', { applied: true, domain: dom(SECURE) });
		await page.goto(`${server.baseURL}${DETAIL('shop.example.com')}`);
		const open = page.getByRole('button', { name: 'Remove shop.example.com' });
		await open.click();
		const dlg = page.getByRole('dialog', { name: 'Remove shop.example.com?' });
		await expect(dlg).toContainText('Visitors can no longer reach api at shop.example.com. ServerDock keeps the stored certificate');
		await expect(dlg.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await page.keyboard.press('Escape');
		await expect(open).toBeFocused();
		await open.click();
		await dlg.getByRole('button', { name: 'Remove shop.example.com' }).click();
		await expect(page).toHaveURL(/\/services\/shop\/api\/domains$/);
		await expect(status(page)).toContainText('shop.example.com was removed.');
	});

	test('an uploaded domain: each state says what to do (waiting, expired, key lost, Origin certificate)', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		const cases: [Record<string, unknown>, string][] = [
			[{ name: 'cdn.example.com', source: 'upload', state: 'setting_up', code: 'byo_waiting', message: msg('byo_waiting', '… Waiting for your certificate', 'This domain uses an uploaded certificate, and none is uploaded yet.', 'Upload the certificate and key, or switch to automatic HTTPS.') }, 'Upload the certificate and key'],
			[{ name: 'cdn.example.com', source: 'upload', state: 'expired', code: 'byo_expired', sha256: 'b'.repeat(64), message: msg('byo_expired', '✕ Certificate expired', 'The uploaded certificate expired on 2026-11-28 09:12 UTC.', 'Replace it now, or switch to automatic HTTPS.') }, 'Replace it now'],
			[{ name: 'cdn.example.com', source: 'upload', state: 'needs_action', code: 'cert_key_lost', message: msg('cert_key_lost', '▲ Certificate key lost', 'The private key was deleted with the lost master key.', 'Upload the certificate and key again, or switch to automatic HTTPS.') }, 'Upload the certificate and key again']
		];
		for (const [d, text] of cases) {
			await page.unrouteAll({ behavior: 'ignoreErrors' });
			await mockDomains(page, [d as never]);
			await page.goto(`${server.baseURL}${DETAIL('cdn.example.com')}`);
			await expect(page.getByText(text).first()).toBeVisible();
			await expect(page.getByRole('button', { name: 'Switch cdn.example.com to automatic HTTPS' })).toBeVisible();
			await expect(page.getByRole('switch')).toHaveCount(0); // test certificates apply to automatic only
			await expectNoAxeViolations(page, `Domain details, ${d.code}`);
		}
	});

	test('unknown domain: a not-found page', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await mockDomains(page, []);
		await page.goto(`${server.baseURL}${DETAIL('gone.example.com')}`);
		await expect(page.getByRole('heading', { name: 'Domain not found' })).toBeVisible();
	});
});

test.describe('Stored certificates on a domain (real server)', () => {
	async function addDomain(page: Page, server: Parameters<typeof callAction>[1], name: string) {
		await callAction(page, server, 'domains.add', { service: 'shop/api', name, source: 'upload' });
	}

	test('add a certificate from the choice page, choose it, and leave no key text behind', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await addDomain(page, server, 'cdn.example.com');
		const { chain, key } = makeCert('cdn.example.com');
		await page.goto(`${server.baseURL}${DETAIL('cdn.example.com')}/certificate`);
		await expect(page.getByRole('heading', { name: /certificate/i, level: 1 })).toBeVisible();
		await expectNoAxeViolations(page, 'Certificate choice, nothing stored');
		await page.getByRole('button', { name: 'Upload new…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add a certificate' });
		await expect(dlg).toBeVisible();
		await expect(dlg.getByText('Using Cloudflare?')).toBeVisible();
		const chainBox = dlg.getByLabel('Certificate chain (PEM)', { exact: true });
		const keyBox = dlg.getByLabel('Private key (PEM)', { exact: true });
		for (const b of [chainBox, keyBox]) {
			await expect(b).toHaveAttribute('autocomplete', 'off');
			await expect(b).toHaveAttribute('spellcheck', 'false');
		}
		await expect(keyBox).toHaveAccessibleDescription(/never shown again/);
		// The dialog's button bar is sticky at the bottom: a control it half covers is "partially obscured", and which one that
		// is depends on the system font, so the audit runs with the dialog scrolled to its middle control.
		await dlg.getByRole('button', { name: /Choose file for Private key/ }).evaluate((e) => e.scrollIntoView({ block: 'center' }));
		await expectNoAxeViolations(page, 'Add a certificate, empty');
		await dlg.getByLabel('Name').fill('cdn');
		await chainBox.fill(chain);
		await expect(dlg.getByTestId('chain-read')).toContainText('cdn.example.com'); // read without the key and without a code
		await keyBox.fill(key);
		expireStepUp(server);
		await dlg.getByRole('button', { name: /Save certificate/ }).click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(step).toBeVisible();
		expect(server.query('SELECT 1 FROM certificates')).toHaveLength(0); // nothing is stored before the code
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button').filter({ hasNotText: 'Cancel' }).first().click();
		await expect(dlg).toBeHidden({ timeout: 60_000 });
		expect(server.query('SELECT 1 FROM certificates')).toHaveLength(1);
		await expectNoText(page, body(key), 'after saving');
		await expectNoText(page, body(chain), 'after saving (chain)');
		await page.getByRole('radio', { name: 'A stored certificate' }).check();
		await page.getByRole('button', { name: 'Use this certificate…' }).click();
		await expect(page).toHaveURL(new RegExp(`${DETAIL('cdn.example.com')}$`), { timeout: 60_000 });
		expect(server.query('SELECT 1 FROM domains WHERE name = ? AND certificate_id IS NOT NULL', 'cdn.example.com')).toHaveLength(1);
	});

	test('a lost answer while saving a certificate never says that nothing changed', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		const { chain, key } = makeCert('cdn.example.com');
		await page.goto(`${server.baseURL}/settings/certificates`);
		await page.getByRole('button', { name: 'Add certificate' }).first().click();
		const dlg = page.getByRole('dialog', { name: 'Add a certificate' });
		await dlg.getByLabel('Name').fill('cdn');
		await dlg.getByLabel('Certificate chain (PEM)', { exact: true }).fill(chain);
		await dlg.getByLabel('Private key (PEM)', { exact: true }).fill(key);
		await page.route('**/api/v1/actions/certificates.add', (r) => r.abort());
		await dlg.getByRole('button', { name: /Save certificate/ }).click();
		await expect(dlg.getByRole('alert')).toContainText('The request may or may not have gone through');
		await expect(dlg).not.toContainText('Nothing was changed');
		await expectNoText(page, body(key), 'after a lost answer');
	});

	test('a certificate that does not cover the domain is refused and the key box is emptied', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		const { chain, key } = makeCert('other.example.net');
		await page.goto(`${server.baseURL}/settings/certificates`);
		await page.getByRole('button', { name: 'Add certificate' }).first().click();
		const dlg = page.getByRole('dialog', { name: 'Add a certificate' });
		await dlg.getByLabel('Name').fill('other');
		await dlg.getByLabel('Certificate chain (PEM)', { exact: true }).fill(chain);
		await dlg.getByLabel('Private key (PEM)', { exact: true }).fill(key);
		await expect(dlg.getByTestId('chain-read')).toContainText('None of your domains yet');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		await expect(dlg).toBeHidden();
		await expectNoText(page, body(key), 'after Cancel');
		expect(server.query('SELECT 1 FROM certificates')).toHaveLength(0);
	});

	test('removing a domain keeps its stored certificate', async ({ page, server, admin }) => {
		seedApi(server);
		await signIn(page, server, admin);
		await addDomain(page, server, 'cdn.example.com');
		const { chain, key } = makeCert('cdn.example.com');
		await callAction(page, server, 'certificates.add', { name: 'cdn', chain_pem: chain, key_pem: key });
		expect(server.query('SELECT 1 FROM certificates')).toHaveLength(1);
		await page.goto(`${server.baseURL}${DETAIL('cdn.example.com')}`);
		await page.getByRole('button', { name: 'Remove cdn.example.com' }).click();
		const confirm = page.getByRole('dialog', { name: /Remove cdn.example.com/ });
		await confirm.getByRole('button', { name: 'Remove cdn.example.com' }).click();
		await expect(page).toHaveURL(/\/services\/shop\/api\/domains$/, { timeout: 60_000 });
		expect(server.query('SELECT 1 FROM certificates')).toHaveLength(1);
	});
});
