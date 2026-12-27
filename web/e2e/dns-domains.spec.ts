import type { Page } from '@playwright/test';
import { expect, signIn, test } from './fixtures';
import { dom, mockAction, mockDomains, msg, refusal } from './domains-helpers';
import { atDoubleText, sound, zones } from './dns-helpers';
import { seedService, serviceFixture } from './seed';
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
	await expect(page.getByRole('dialog')).toContainText('a proxied DNS record of a.b.example.com in the Cloudflare zone example.com');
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

test('The proxy switch: warnings first, no code, the server’s own reason when refused', async ({ page, server, admin }) => {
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

test('Add a wildcard: it says what it serves and needs, and the server’s refusals stay whole', async ({ page, server, admin }) => {
	await open(page, server, admin, '/services/shop/api/domains/new');
	const name = page.getByLabel('Domain name');
	await name.fill('*.other.org');
	const note = page.getByTestId('wildcard-note');
	await expect(note).toContainText('every name one level below other.org, such as a.other.org');
	await expect(note).toContainText('needs a stored Cloudflare zone for other.org');
	await page.getByLabel(/upload my own/).check();
	await expect(note).toContainText('must be for exactly *.other.org');
	await page.getByLabel(/^Automatic/).check();
	await name.fill('*.example.com');
	await expect(note).toContainText('a DNS check in the Cloudflare zone example.com');
	await expect(page.getByLabel('Create the DNS record for me')).toBeVisible();
	await expect(page.getByLabel("Behind Cloudflare's proxy")).toHaveCount(0);
	await expect(page.locator('main')).not.toContainText(/this server only/i);
	await sound(page, 'Add a wildcard');
	await atDoubleText(page, 'Add a wildcard');

	const why = 'web1 needs a newer agent for a certificate by DNS check: upgrade it first';
	await mockAction(page, 'domains.add', refusal('server_agent_old', why), 409);
	await page.getByRole('button', { name: 'Add domain' }).click();
	const dialog = page.getByRole('dialog');
	await dialog.getByRole('button', { name: 'Add *.example.com' }).click();
	await expect(alert(page)).toContainText(why);
	await expect(name).not.toHaveAttribute('aria-invalid', 'true');
});

test('Names that a DNS check would also cover are listed, and exactly that list is sent back', async ({ page, server, admin }) => {
	await open(page, server, admin, '/services/shop/api/domains/new');
	const sent: { accept_names?: string[] }[] = [];
	await page.route('**/api/v1/actions/domains.add', (r) => {
		const body = r.request().postDataJSON();
		sent.push(body);
		return body.accept_names
			? r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'another reason')) })
			: r.fulfill({
					status: 409,
					contentType: 'application/json',
					body: JSON.stringify({ ...refusal('names_covered', 'a DNS check also covers other names'), names: ['a.example.com', 'b.example.com'] })
				});
	});
	await page.getByLabel('Domain name').fill('*.example.com');
	await page.getByRole('button', { name: 'Add domain' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Add *.example.com' }).click();
	const ask = page.getByRole('dialog', { name: 'Also cover these names?' });
	await expect(ask).toContainText('a.example.com, b.example.com');
	await sound(page, 'names covered');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('The domain was not added.');
	expect(sent).toHaveLength(1);

	await page.getByRole('button', { name: 'Add domain' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Add *.example.com' }).click();
	await ask.getByRole('button', { name: 'Accept and add *.example.com' }).click();
	await expect(alert(page)).toContainText('another reason');
	expect(sent.at(-1)?.accept_names).toEqual(['a.example.com', 'b.example.com']);
});

test('A wildcard’s page: the certificate check, and a CNAME in its way with what to do', async ({ page, server, admin }) => {
	const cname = msg('dns_cname', '▲ The check’s name is a CNAME', '_acme-challenge of example.com is a CNAME record that points elsewhere.', 'Remove that CNAME record at Cloudflare.');
	await open(page, server, admin, '/services/shop/api/domains/*.example.com', [{ name: '*.example.com', state: 'needs_action', code: 'dns_cname', challenge: 'dns', message: cname }]);
	await expect(page.locator('main')).toContainText('Serves every name one level below example.com');
	await expect(page.locator('main')).toContainText('By a DNS check at Cloudflare');
	await expect(page.locator('main')).toContainText('Remove that CNAME record at Cloudflare.');
	await sound(page, 'wildcard page');
	await atDoubleText(page, 'wildcard page');
});

test('Remove a name below a wildcard: it says where its visitors go then', async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [{ name: NAME, state: 'secure', challenge: 'http' }, { name: '*.example.com', state: 'secure', service: 'shop/wild' }]);
	await expect(page.locator('main')).toContainText('Over HTTP');
	await page.getByRole('button', { name: `Remove ${NAME}` }).click();
	await expect(page.getByRole('dialog')).toContainText(`visitors of ${NAME}, their cookies included, reach shop/wild through *.example.com.`);
});

test('On another server a DNS check is offered with the proxy, and only sent when chosen', async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [SECURE]);
	await page.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.server = 'web-2';
		return r.fulfill({ response: res, json: body });
	});
	await page.reload();
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/domains.dns_set', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('conflict', 'web-2 needs a newer agent for a certificate by DNS check: upgrade it first')) });
	});
	const on = page.getByRole('button', { name: "Turn on Cloudflare's proxy" });
	await on.click();
	const dialog = page.getByRole('dialog');
	const check = dialog.getByLabel('Get the certificate by a DNS check on web-2');
	await expect(dialog).toContainText(`web-2 can then get certificates for ${NAME} and every name below it.`);
	await sound(page, 'proxy with a DNS check');
	await dialog.getByRole('button', { name: "Turn on Cloudflare's proxy" }).click();
	await expect(alert(page)).toContainText('needs a newer agent');
	await on.click();
	await check.check();
	await dialog.getByRole('button', { name: "Turn on Cloudflare's proxy" }).click();
	await expect.poll(() => sent).toEqual([{ name: NAME, proxied: true }, { name: NAME, proxied: true, dns01: true }]);
});

test('A new name that does not exist yet is offered Create record', async ({ page, server, admin }) => {
	const gone = msg('dns_nxdomain', "▲ Name doesn't exist", `DNS says ${NAME} does not exist.`, 'Add a record.');
	await open(page, server, admin, DETAIL, [{ name: NAME, state: 'needs_action', zone: 'example.com', dns: { checked_at: '2026-12-20T10:00:00Z', code: 'dns_nxdomain', message: gone } }]);
	await page.getByRole('button', { name: `Create record for ${NAME}` }).click();
	await expect(page.getByRole('dialog', { name: `Create the DNS record of ${NAME}?` })).toBeVisible();
});

test('With no public address entered, both pages say so and offer no record that would fail', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, [dom({ name: NAME, state: 'needs_action', zone: 'example.com', dns: { checked_at: '2026-12-20T10:00:00Z', code: 'dns_none', message: NONE } })]);
	await mockAction(page, 'dns.zones_list', zones({ address: {} }));
	await page.goto(`${server.baseURL}${DETAIL}`);
	const note = page.getByTestId('no-address');
	await expect(note).toContainText('no public address is entered for this server');
	await expect(note.getByRole('link', { name: 'Settings › DNS' })).toHaveAttribute('href', '/settings/dns');
	await expect(page.getByRole('button', { name: /Create record|Fix it/ })).toHaveCount(0);
	await sound(page, 'domain with no address entered');

	await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
	await page.getByLabel('Domain name').fill('new.example.com');
	await expect(note).toContainText('cannot make the DNS record yet');
	await expect(note.getByRole('link', { name: 'Settings › DNS' })).toHaveAttribute('href', '/settings/dns');
	await expect(page.getByLabel('Create the DNS record for me')).toHaveCount(0);
	await sound(page, 'Add domain with no address entered');
	await atDoubleText(page, 'Add domain with no address entered');
});

test("An app on another server: that server's address is what counts, entered on its page", async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80, deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await mockDomains(page, []);
	await mockAction(page, 'services.get', { ...serviceFixture({ project: 'shop', name: 'api' }), server: 'edge-1', server_status: 'connected' });
	await mockAction(page, 'dns.zones_list', zones());
	await page.goto(`${server.baseURL}/services/shop/api/domains/new`);
	await page.getByLabel('Domain name').fill('new.example.com');
	const link = page.getByTestId('no-address').getByRole('link', { name: 'Public address on the page of edge-1' });
	await expect(link).toHaveAttribute('href', '/servers/edge-1');
	await page.unroute('**/api/v1/actions/dns.zones_list');
	await mockAction(page, 'dns.zones_list', zones({ address: {}, server_addresses: [{ server: 'edge-1', ipv4: '93.184.216.34' }] }));
	await page.reload();
	await page.getByLabel('Domain name').fill('new.example.com');
	await expect(page.getByLabel('Create the DNS record for me')).toBeVisible();
	await expect(page.getByTestId('no-address')).toHaveCount(0);
});

test("A proxied name is reached through Cloudflare's proxy, not directly", async ({ page, server, admin }) => {
	await open(page, server, admin, DETAIL, [{ ...SECURE, proxied: true }]);
	const main = page.locator('main');
	await expect(main).toContainText(`Visitors reach ${NAME} through Cloudflare's proxy, which passes their requests to the server's address.`);
	await expect(main).not.toContainText(`Visitors reach ${NAME} directly`);
});

test("Add domain: every checkbox is centred on its words' line, with a gap", async ({ page, server, admin }) => {
	await open(page, server, admin, '/services/shop/api/domains/new');
	await page.getByLabel('Domain name').fill('a.b.example.com');
	await page.getByLabel("Behind Cloudflare's proxy").check();
	const boxes = await page.locator('main label.chk').evaluateAll((labels) =>
		labels.map((l) => {
			const box = l.querySelector('input')!.getBoundingClientRect();
			const words = l.querySelector('span')!.getBoundingClientRect();
			return { off: Math.abs(box.y + box.height / 2 - (words.y + words.height / 2)), gap: words.x - box.right, height: l.getBoundingClientRect().height };
		})
	);
	expect(boxes).toHaveLength(4);
	for (const b of boxes) {
		expect(b.off, 'box centred on the words').toBeLessThanOrEqual(1);
		expect(b.gap, 'gap between box and words').toBeCloseTo(8, 0);
		expect(b.height).toBeGreaterThanOrEqual(35.5);
	}
});
