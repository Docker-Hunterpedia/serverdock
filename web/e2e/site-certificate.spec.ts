import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockServiceDetail, seedService, serviceFixture } from './seed';
import { mockDomains, msg } from './domains-helpers';
import type { Page } from '@playwright/test';

// Plan 0046 D: a certificate of your own authority, on the domain's Certificate page. All answers
// are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const NAME = 'shop.example.com';
const domain = (over: Record<string, unknown> & { name: string }) => ({ service: 'shop/web', source: 'automatic', state: 'secure', ...over });
const domainList = (domains: unknown[]) => ({ domains });
const alert = (page: Page) => page.getByRole('alert').filter({ hasText: /\S/ });
const status = (page: Page) => page.getByRole('status').filter({ hasText: /\S/ });
const expectNoSidewaysScroll = (page: Page) => expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const CSR = '-----BEGIN CERTIFICATE REQUEST-----\nMIIBmzCCAUECAQAwADBZ\n-----END CERTIFICATE REQUEST-----\n';
// Not a certificate: the page says that it cannot read it, and the server decides.
const CHAIN = '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n';
const own = (state: string, over: Record<string, unknown> = {}) => domain({ name: NAME, state: 'secure', source: 'upload', site_certificate: { state, requested_at: '2026-12-20T10:00:00Z', ...over } });

async function open(page: import('@playwright/test').Page, server: { baseURL: string }, admin: Parameters<typeof signIn>[2], d: ReturnType<typeof domain>, at = 'web-2') {
	const app = serviceFixture({ project: 'shop', name: 'web', ...(at ? { server: at, server_status: 'connected' } : {}) });
	await mockServiceDetail(page, app);
	await mockDomains(page, [d]);
	await mockAction(page, 'certificates.list', { certificates: [] });
	await signIn(page, server as Parameters<typeof signIn>[1], admin);
	await page.goto(`${server.baseURL}/services/shop/web/domains/${NAME}/certificate`);
}

test('on another server: the request is made, shown with the one name, copied and downloaded', async ({ page, server, admin }) => {
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/certificates.site_request', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { server: 'web-2', name: NAME, csr: CSR } }) });
	});
	await open(page, server, admin, domain({ name: NAME }));
	await expect(page.getByRole('radio', { name: 'A stored certificate' })).toHaveCount(0);
	await page.getByRole('radio', { name: 'A certificate signed by your own authority' }).check();
	const card = page.getByTestId('site-cert');
	await expect(card).toContainText('The private key is made on web-2 and never leaves it, so a certificate that was bought together with its key cannot be used here.');
	await expect(card).toContainText('revoke the certificate at your own authority');
	await expect(card.getByRole('textbox', { name: 'Signed certificate and intermediates' })).toHaveCount(0);
	await mockAction(page, 'domains.list', domainList([own('requested')]));
	await card.getByRole('button', { name: 'Make a signing request…' }).click();
	await expect(card.getByTestId('csr')).toContainText(`read one name out of this request: ${NAME}`);
	await expect(card.getByLabel('Signing request', { exact: true })).toHaveValue(CSR);
	await expect(card.getByTestId('site-state')).toContainText('Waiting for the signed certificate. The present certificate serves');
	await expect(status(page)).toContainText('The signing request for shop.example.com is ready');
	expect(sent).toEqual([{ name: NAME }]);
	const [file] = await Promise.all([page.waitForEvent('download'), card.getByRole('button', { name: 'Download the signing request' }).click()]);
	expect(file.suggestedFilename()).toBe(`${NAME}.csr`);
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'signing request');
});

test('a pasted private key never leaves the browser, and the box is cleared', async ({ page, server, admin }) => {
	let calls = 0;
	await page.route('**/api/v1/actions/certificates.site_install', (r) => {
		calls++;
		return r.abort();
	});
	await open(page, server, admin, own('requested'));
	const card = page.getByTestId('site-cert');
	const box = card.getByRole('textbox', { name: 'Signed certificate and intermediates' });
	await box.fill(`${CHAIN}-----BEGIN EC PRIVATE KEY-----\nAAAA\n-----END EC PRIVATE KEY-----\n`);
	await expect(box).toHaveValue('');
	await expect(alert(page)).toContainText('The box was cleared and nothing was sent.');
	await card.getByRole('button', { name: 'Install the certificate…' }).click();
	await expect(page.getByRole('dialog')).toHaveCount(0);
	expect(calls).toBe(0);
});

test('a waiting request is replaced only after a yes; a refused chain is said with its reason and kept', async ({ page, server, admin }) => {
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/certificates.site_request', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { name: NAME, csr: CSR } }) });
	});
	await page.route('**/api/v1/actions/certificates.site_install', (r) => r.fulfill({ status: 400, contentType: 'application/json', body: JSON.stringify({ error: { code: 'invalid_input', message: 'the certificate is for another key' } }) }));
	await open(page, server, admin, own('requested'), '');
	const card = page.getByTestId('site-cert');
	await expect(card).toContainText('The private key is made on this server');
	await expect(page.getByRole('radio', { name: 'A stored certificate' })).toBeVisible();
	await card.getByRole('button', { name: 'Make a new signing request…' }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText('A certificate signed for the earlier request can then not be installed.');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	expect(sent).toEqual([]);
	await card.getByRole('button', { name: 'Make a new signing request…' }).click();
	await dialog.getByRole('button', { name: 'Replace the request' }).click();
	await expect(card.getByTestId('csr')).toBeVisible();
	expect(sent).toEqual([{ name: NAME, replace: true }]);
	await card.getByRole('textbox', { name: 'Signed certificate and intermediates' }).fill(CHAIN);
	await expect(card.getByTestId('cert-names')).toHaveCount(0);
	await card.getByRole('button', { name: 'Install the certificate…' }).click();
	await expect(dialog).toContainText('The names in it could not be read here.');
	await dialog.getByRole('button', { name: 'Install' }).click();
	await expect(alert(page)).toContainText('Not installed: the certificate is for another key');
	await expect(card.getByRole('textbox', { name: 'Signed certificate and intermediates' })).toHaveValue(CHAIN);
});

test('each state is said, and automatic is one choice away', async ({ page, server, admin }) => {
	const waiting = 'The certificate is on the server, but it is not in use yet.';
	await open(page, server, admin, { ...own('waiting', { installed: true, reason: waiting }), state: 'needs_action', message: msg('site_cert_waiting', '▲ Certificate not in use', waiting, '') });
	const state = page.getByTestId('site-state');
	const use = page.getByTestId('site-use');
	await expect(use).toContainText(`Installed on the server, but not in use yet. ${waiting}`);
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'own certificate, not in use');
	for (const [d, text] of [
		[own('installed', { installed: true, not_after: '2099-01-02T00:00:00Z', names: [NAME, 'www.example.com'] }), `Installed. It ends on`],
		[own('installed', { installed: true, not_after: '2020-01-02T00:00:00Z' }), 'Expired.'],
		[own('not_served', { installed: true, reason: 'The agent on web-2 cannot serve this certificate.' }), 'Not in use: ServerDock there is too old.']
	] as const) {
		await mockDomains(page, [d]);
		await page.reload();
		await expect(use).toContainText(text);
		// The domain uses it: nothing of it can be removed.
		await expect(page.getByRole('button', { name: /^Remove the certificate/ })).toHaveCount(0);
	}
	await mockDomains(page, [own('installed', { installed: true, not_after: '2099-01-02T00:00:00Z', names: [NAME, 'www.example.com'] })]);
	await page.reload();
	await expect(use).toContainText(`It holds: ${NAME}, www.example.com.`);
	await mockDomains(page, [own('failed', { reason: 'the server does not hold this certificate.' })]);
	await page.reload();
	await expect(state).toContainText('Not on the server. Why: the server does not hold this certificate.');
	await expect(use).toHaveCount(0);
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/domains.use_automatic', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { domain: domain({ name: NAME }), applied: true } }) });
	});
	await page.getByRole('radio', { name: "Let's Encrypt (automatic)" }).check();
	await expect(page.getByTestId('site-cert')).toHaveCount(0);
	await page.getByRole('button', { name: "Use Let's Encrypt…" }).click();
	await expect.poll(() => sent).toEqual([{ name: NAME }]);
});

test('what is in use and what became of the last request are said apart', async ({ page, server, admin }) => {
	const soon = '2099-01-02T00:00:00Z';
	// A renewal was refused: the old certificate still serves, and the request still waits.
	await open(page, server, admin, own('requested', { installed: true, not_after: soon, reason: 'the certificate is for another key' }));
	const use = page.getByTestId('site-use');
	const state = page.getByTestId('site-state');
	await expect(use).toContainText('Installed. It ends on');
	await expect(state).toContainText('The last certificate was not installed. Why: the certificate is for another key The signing request still waits');
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'refused renewal');
	// A renewal waits for its signature while the old one has run out.
	await mockDomains(page, [own('requested', { installed: true, not_after: '2020-01-02T00:00:00Z' })]);
	await page.reload();
	await expect(use).toContainText('Expired. It ended on');
	await expect(state).toContainText('Waiting for the signed certificate.');
	await expect(state).not.toContainText('present certificate');
	// The domain was switched back to Let's Encrypt: nothing warns visitors, and it can be removed.
	await mockDomains(page, [{ ...own('installed', { installed: true, not_after: '2020-01-02T00:00:00Z' }), source: 'automatic' }]);
	await page.reload();
	await page.getByRole('radio', { name: 'A certificate signed by your own authority' }).check();
	await expect(use).toContainText(`Not in use. web-2 keeps the certificate installed before (it ended on`);
	await expect(use).toContainText(`${NAME} is not served with it.`);
	await expect(use).not.toContainText('Visitors are warned');
	await expect(state).toHaveCount(0);
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/certificates.site_install', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { domain: domain({ name: NAME }), applied: true } }) });
	});
	await page.getByRole('button', { name: 'Remove the certificate and its key from web-2…' }).click();
	const dialog = page.getByRole('dialog', { name: 'Remove the certificate and its key from web-2?' });
	await expect(dialog).toContainText('The key cannot be brought back');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	expect(sent).toEqual([]);
	await page.getByRole('button', { name: 'Remove the certificate and its key from web-2…' }).click();
	await mockDomains(page, [domain({ name: NAME })]);
	await dialog.getByRole('button', { name: 'Remove' }).click();
	await expect(status(page)).toContainText('The certificate and its key were removed from web-2.');
	await expect(use).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Make a signing request…' })).toBeFocused();
	expect(sent).toEqual([{ name: NAME, remove: true }]);
});

test('removing a domain with a certificate of your own says what stays on the server', async ({ page, server, admin }) => {
	await open(page, server, admin, own('installed', { installed: true, not_after: '2099-01-02T00:00:00Z' }));
	await page.goto(`${server.baseURL}/services/shop/web/domains/${NAME}`);
	await page.getByRole('button', { name: `Remove ${NAME}` }).first().click();
	const dialog = page.getByRole('dialog', { name: `Remove ${NAME}?` });
	await expect(dialog).toContainText('web-2 keeps a working key and certificate until the certificate ends. If the server was taken over, revoke the certificate at your own authority.');
	await expect(dialog).not.toContainText('none is kept');
	await expectNoAxeViolations(page, 'remove with an own certificate');
});

test('deleting the app says that the key stays; a lost key is not said to be on the server', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', containerPort: 80 });
	await signIn(page, server, admin);
	await mockDomains(page, [own('failed', { reason: 'the server does not hold this certificate.' })]);
	await page.goto(`${server.baseURL}/services/shop/web/domains/${NAME}`);
	await expect(page.getByText('Your own authority (no certificate is installed)')).toBeVisible();
	await expect(page.getByText('the key is on the server of the app')).toHaveCount(0);
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=delete`);
	await page.getByRole('button', { name: 'Delete service' }).click();
	const dialog = page.getByRole('dialog', { name: 'Delete shop/web?' });
	await expect(dialog).toContainText(`The server of ${NAME} keeps the key it made for your own authority, and any certificate installed with it.`);
	await expectNoSidewaysScroll(page);
	await expectNoAxeViolations(page, 'delete an app with a key on its server');
});
