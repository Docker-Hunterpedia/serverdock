import type { Page } from '@playwright/test';
import { expect, signIn, test } from './fixtures';
import { dom, mockAction, mockDomains, msg, refusal } from './domains-helpers';
import { atDoubleText, sound, zones } from './dns-helpers';
import { seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0041, 41-F2: the record and the proxy on the domain pages. Cloudflare is faked at the action.
test.use({ storageState: { cookies: [], origins: [] } });

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]');
const NAME = 'shop.example.com';
const DETAIL = `/services/shop/api/domains/${NAME}`;
const REC = { type: 'A', name: NAME, content: '93.184.216.34', state: 'ok', checked_at: '2026-12-20T10:00:00Z' };
const SECURE = { name: NAME, state: 'secure', primary: true, zone: 'example.com', records: [REC] };
const NONE = msg('dns_none', '▲ No DNS record', `${NAME} has no address.`, 'Add a record.');

async function open(page: Page, server: TestServer, admin: Admin, path: string, domains: Record<string, unknown>[] = []) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, domains.map((d) => dom(d as never)));
	await mockAction(page, 'dns.zones_list', zones());
	await page.goto(`${server.baseURL}${path}`);
}

test('Add domain: the record is offered only inside a stored zone, and a proxied name says what it risks', async ({ page, server, admin }) => {
	await open(page, server, admin, '/services/shop/api/domains/new');
	const name = page.getByLabel('Domain name');
	const create = page.getByLabel('Create the DNS record for me');
	await name.fill('shop.other.org');
	await expect(create).toHaveCount(0);
	await name.fill('a.b.example.com');
	await create.check();
	await page.getByLabel("Behind Cloudflare's proxy").check();
	await expect(page.getByTestId('proxy-warnings')).toContainText('Flexible or Off is refused');
	await expect(page.getByTestId('proxy-warnings')).toContainText('DNS check in this zone');
	await sound(page, 'Add domain with a zone');
	await atDoubleText(page, 'Add domain with a zone');

	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/domains.add', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'no address is entered for this server')) });
	});
	await page.getByRole('button', { name: 'Add domain' }).click();
	await expect(alert(page)).toContainText('Accept the certificate warning');
	expect(sent).toEqual([]);
	await page.getByLabel(/^I accept/).check();
	await page.getByRole('button', { name: 'Add domain' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Add a.b.example.com' }).click();
	await expect(alert(page)).toContainText('no address is entered for this server');
	await expect(name).not.toHaveAttribute('aria-invalid', 'true');
	expect(sent).toEqual([{ service: 'shop/api', name: 'a.b.example.com', source: 'automatic', dns: { create: true, proxied: true, accept_deep_name: true } }]);
});

test("A domain's page: the record as last seen, Fix it, and what stayed", async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [{ ...SECURE, state: 'needs_action', records: [{ ...REC, state: 'missing' }], dns: { checked_at: '2026-12-20T10:00:00Z', code: 'dns_none', message: NONE } }]);
	await expect(page.getByTestId('dns-records')).toContainText('Missing in Cloudflare');
	await sound(page, 'domain with a missing record');
	const fix = page.getByRole('button', { name: `Fix it for ${NAME}` });
	await mockAction(page, 'domains.dns_fix', { name: NAME, record_result: { done: false, message: `${NAME} already points to 203.0.113.9. ServerDock did not make that record and won't change it.`, left: [{ zone: 'example.com', type: 'A', name: NAME, content: '203.0.113.9' }] } });
	await fix.click();
	await page.getByRole('dialog').getByRole('button', { name: 'Fix it' }).click();
	await expect(page.getByTestId('record-result')).toContainText("won't change it");
	await expect(page.getByTestId('record-result')).toContainText(`A ${NAME} to 203.0.113.9`);
	await expect(status(page)).toContainText('not all changed');
	await expect(status(page)).toBeFocused();

	await page.unroute('**/api/v1/actions/domains.dns_fix');
	await page.route('**/api/v1/actions/domains.dns_fix', (r) => r.abort());
	await fix.click();
	await page.getByRole('dialog').getByRole('button', { name: 'Fix it' }).click();
	await expect(alert(page)).toContainText('may or may not have gone through');
});

test('The proxy switch: warnings first, a fresh code, the server’s own reason when refused', async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [SECURE]);
	const on = page.getByRole('button', { name: "Turn on Cloudflare's proxy" });
	await on.click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText("The zone's SSL/TLS mode, as last read");
	await expect(dialog).toContainText('error 526');
	await sound(page, 'proxy confirmation');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(on).toBeFocused();
	await mockAction(page, 'domains.dns_set', refusal('conflict', 'the SSL/TLS mode of example.com is flexible, which gives visitors a redirect loop'), 409);
	await on.click();
	await dialog.getByRole('button', { name: "Turn on Cloudflare's proxy" }).click();
	await expect(alert(page)).toContainText('redirect loop');
	await page.unroute('**/api/v1/actions/domains.dns_set');
	await mockAction(page, 'domains.dns_set', { applied: true, domain: dom(SECURE), record_result: { done: true, message: 'The record is proxied now.' }, warnings: ['The SSL/TLS mode is Full. Full (strict) is safer.'] });
	await on.click();
	await dialog.getByRole('button', { name: "Turn on Cloudflare's proxy" }).click();
	await expect(page.getByTestId('record-result')).toContainText('proxied now');
	await expect(page.getByTestId('dns-warnings')).toContainText('Full (strict) is safer');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).not.toContainText('Not everything changed');

	await page.unroute('**/api/v1/actions/domains.dns_set');
	await mockAction(page, 'domains.dns_set', { applied: true, domain: dom(SECURE), record_result: { done: false, message: 'Cloudflare has not confirmed the record.' }, warnings: [] });
	await on.click();
	await dialog.getByRole('button', { name: "Turn on Cloudflare's proxy" }).click();
	await expect(status(page)).toContainText('is marked as proxied. Not everything changed: see below.');
	await expect(status(page)).toBeFocused();
});

test('Without a zone: marking is offered only once DNS answers Cloudflare', async ({ page, server, admin }) => {
	const bare = { name: NAME, state: 'secure' };
	await open(page, server, admin, DETAIL, [bare]);
	await expect(page.getByRole('button', { name: 'Mark as proxied' })).toHaveCount(0);
	await expect(page.locator('main')).toContainText("once DNS answers with Cloudflare's addresses");
	await page.unroute('**/api/v1/actions/domains.list');
	await mockDomains(page, [{ ...bare, dns: { checked_at: '2026-12-20T10:00:00Z', code: 'dns_cloudflare', message: msg('dns_cloudflare', '◇ Behind Cloudflare', 'Cloudflare answers.', 'Nothing.') } }]);
	await page.reload();
	await page.getByRole('button', { name: 'Mark as proxied' }).click();
	await expect(page.getByRole('dialog')).toContainText('cannot read the SSL/TLS mode');
});

test('Remove: the records that go and those that stay are named, and they can be kept', async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [{ ...SECURE, records: [REC, { ...REC, type: 'AAAA', content: '2606:4700::1111', state: 'changed_outside' }] }]);
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/domains.remove', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { applied: true, domain: dom(SECURE), record_result: { done: false, message: 'Somebody changed a record.', left: [{ zone: 'example.com', type: 'AAAA', name: NAME, content: '2606:4700::1111' }] } } }) });
	});
	await page.getByRole('button', { name: `Remove ${NAME}` }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText(`also deletes its DNS records at Cloudflare: A ${NAME} to 93.184.216.34.`);
	await expect(dialog).toContainText('delete them by hand: AAAA');
	await sound(page, 'Remove with records');
	await dialog.getByLabel("Keep ServerDock's DNS records at Cloudflare").check();
	await page.unroute('**/api/v1/actions/domains.list');
	await mockDomains(page, []);
	await dialog.getByRole('button', { name: `Remove ${NAME}` }).click();
	await expect(page.getByTestId('record-result')).toContainText('AAAA shop.example.com');
	expect(sent).toEqual([{ name: NAME, keep_dns: true }]);
});

test('A member reads the records and is offered nothing', async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [{ ...SECURE, dns: { checked_at: '2026-12-20T10:00:00Z', code: 'dns_none', message: NONE } }]);
	await page.route('**/api/v1/auth/session', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		await r.fulfill({ response: res, json: { ...body, role: 'member', may: [] } });
	});
	await page.reload();
	await expect(page.getByTestId('dns-records')).toContainText('In Cloudflare');
	await expect(page.getByRole('button', { name: /Fix it|Create record|proxy|proxied/ })).toHaveCount(0);
});

test("The panel's record: created on request, always DNS only, and named when the domain is cleared", async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'dns.zones_list', zones());
	const st = { applied: true, trusted: true, trusted_for_redirects: true, keep_ip: false, keep_ip_source: 'none', dropped_events: 0, domain: 'panel.example.com', state: 'secure' };
	await mockAction(page, 'panel.status', st);
	await page.goto(`${server.baseURL}/settings/panel`);
	await page.getByRole('button', { name: 'Create the DNS record' }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText('always DNS only');
	await mockAction(page, 'panel.dns_set', refusal('conflict', 'no address is entered for this server'), 409);
	await dialog.getByRole('button', { name: 'Create the record' }).click();
	await expect(alert(page)).toContainText('no address is entered');
	await page.unroute('**/api/v1/actions/panel.dns_set');
	await mockAction(page, 'panel.dns_set', { name: 'panel.example.com', record_result: { done: true, message: 'The record was created.' } });
	await page.unroute('**/api/v1/actions/panel.status');
	await mockAction(page, 'panel.status', { ...st, records: [{ ...REC, name: 'panel.example.com' }] });
	await page.getByRole('button', { name: 'Create the DNS record' }).click();
	await dialog.getByRole('button', { name: 'Create the record' }).click();
	await expect(page.getByTestId('record-result')).toContainText('The record was created.');
	await expect(page.getByTestId('dns-records')).toContainText('A panel.example.com to 93.184.216.34');
	await sound(page, 'panel with its record');
	await page.getByRole('button', { name: 'Clear panel domain' }).click();
	await expect(dialog).toContainText('also deletes its DNS records at Cloudflare: A panel.example.com');
});
