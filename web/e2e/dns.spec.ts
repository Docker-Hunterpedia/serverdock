import type { Page } from '@playwright/test';
import { expect, expireStepUp, signIn, tabToElement, test, rowButton } from './fixtures';
import { mockAction, refusal } from './domains-helpers';
import { atDoubleText, RECORD, sound, ZONE, zones } from './dns-helpers';
import type { Admin, TestServer } from './server';

// Plan 0041, 41-F1: Settings > DNS. Cloudflare is faked at the action (the actions are tested in Go).
test.use({ storageState: { cookies: [], origins: [] } });

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]');
const TOKEN = 'cf-secret-token-0123456789abcdef';

async function open(page: Page, server: TestServer, admin: Admin, list: unknown) {
	await signIn(page, server, admin);
	await mockAction(page, 'dns.zones_list', list);
	await page.goto(`${server.baseURL}/settings/dns`);
	await expect(page.getByRole('heading', { level: 1, name: 'DNS' })).toBeVisible();
}

test('Add zone: the permissions word for word, the token is a secret, a refusal stays in the dialog', async ({ page, server, admin }) => {
	await open(page, server, admin, zones({ zones: [] }));
	await expect(page.locator('main')).toContainText('No zone yet.');
	const add = page.getByRole('button', { name: 'Add zone' });
	await tabToElement(page, add, 'Add zone');
	await page.keyboard.press('Enter');
	const dialog = page.getByRole('dialog', { name: 'Add a zone' });
	await expect(dialog.getByLabel('Zone')).toBeFocused();
	for (const row of ['Zone · DNS · Edit records and DNS-01', "Zone · Zone · Read finding the zone's and the account's id", 'Zone · Zone Settings · Read the SSL mode warning; without it the page says "SSL mode not checked"'])
		await expect(dialog.getByRole('row', { name: row })).toBeVisible();
	await expect(dialog.getByRole('link', { name: /token page/ })).toHaveAttribute('href', 'https://dash.cloudflare.com/profile/api-tokens');
	await expect(dialog.getByLabel('API token')).toHaveAttribute('type', 'password');
	await expect(dialog.getByLabel('API token')).toHaveAttribute('autocomplete', 'off');
	await expect(dialog.getByLabel('API token')).toHaveAttribute('data-lpignore', 'true');
	await dialog.getByRole('button', { name: 'Add zone' }).click();
	await expect(dialog.getByLabel('Zone')).toBeFocused();
	await expect(dialog.getByLabel('Zone')).toHaveAccessibleDescription(/Enter the zone\./);
	await expect(dialog.getByLabel('API token')).toHaveAttribute('aria-invalid', 'true');
	await sound(page, 'Add zone dialog');

	await mockAction(page, 'dns.zone_set', refusal('invalid_input', 'Cloudflare refuses this token.'), 400);
	await dialog.getByLabel('Zone').fill('example.com');
	await dialog.getByLabel('API token').fill(TOKEN);
	await dialog.getByRole('button', { name: 'Add zone' }).click();
	await expect(dialog.getByRole('alert')).toContainText('Cloudflare refuses this token');
	await page.keyboard.press('Escape');
	await expect(add).toBeFocused();
	await add.click();
	await expect(dialog.getByLabel('API token')).toHaveValue('');

	await page.unroute('**/api/v1/actions/dns.zone_set');
	await mockAction(page, 'dns.zone_set', { zone: ZONE, warnings: ['This token has no end date. Consider giving it one.'], resumed: [] });
	await mockAction(page, 'dns.zones_list', zones());
	await dialog.getByLabel('Zone').fill('example.com');
	await dialog.getByLabel('API token').fill(TOKEN);
	await dialog.getByRole('button', { name: 'Add zone' }).click();
	await expect(dialog).toBeHidden();
	await expect(status(page)).toHaveText('Added example.com. Cloudflare accepted it.');
	await expect(page.getByTestId('zone-notes')).toContainText('has no end date');
	await expect(page.locator('main [data-row]:visible')).toContainText(['Full (strict)']);
	expect(await page.evaluate((t) => document.documentElement.outerHTML.includes(t) || [...document.querySelectorAll('input')].some((i) => i.value === t), TOKEN), 'the token is gone from the page').toBe(false);
	await sound(page, 'zones');
	await atDoubleText(page, 'zones');
});

test('A lost answer to Add zone never says nothing changed', async ({ page, server, admin }) => {
	await open(page, server, admin, zones({ zones: [] }));
	let answer = () => {};
	const held = new Promise<void>((done) => (answer = done));
	await page.route('**/api/v1/actions/dns.zone_set', async (r) => {
		await held;
		await r.abort();
	});
	await page.getByRole('button', { name: 'Add zone' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a zone' });
	await dialog.getByLabel('Zone').fill('example.com');
	await dialog.getByLabel('API token').fill(TOKEN);
	await dialog.getByRole('button', { name: 'Add zone' }).click();
	await expect(dialog.getByRole('status')).toHaveText('Asking Cloudflare…');
	answer();
	await expect(dialog.getByRole('alert')).toContainText('may or may not have gone through');
	await expect(dialog.getByRole('alert')).not.toContainText('Nothing was');
});

test('Adding a zone does not ask for a code when the last one is old', async ({ page, server, admin }) => {
	await open(page, server, admin, zones({ zones: [] }));
	await mockAction(page, 'dns.zone_set', { zone: ZONE, warnings: [], resumed: [] });
	await page.getByRole('button', { name: 'Add zone' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a zone' });
	await dialog.getByLabel('Zone').fill('example.com');
	await dialog.getByLabel('API token').fill(TOKEN);
	await expireStepUp(server);
	await dialog.getByRole('button', { name: 'Add zone' }).click();
	await expect(dialog).toBeHidden();
	await expect(page.getByRole('dialog', { name: 'Confirm it is you' })).toHaveCount(0);
});

test('Remove a zone with records: it says they stay, and names them after', async ({ page, server, admin }) => {
	await open(page, server, admin, zones({ zones: [{ ...ZONE, records: 1 }] }));
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/dns.zone_remove', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { zone: 'example.com', left: [RECORD] } }) });
	});
	const zone = rowButton(page, page.getByRole('button', { name: 'Remove example.com' }).locator('visible=true'), 'example.com', 'Remove');
	const remove = zone.opener;
	await zone.press();
	const dialog = page.getByRole('dialog', { name: 'Remove example.com?' });
	await expect(dialog).toContainText('they stay at Cloudflare');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(remove).toBeFocused();
	await expect(status(page)).toHaveText('Cancelled. example.com was not removed.');
	expect(sent).toEqual([]);
	await zone.press();
	await dialog.getByRole('button', { name: 'Remove and leave the records' }).click();
	await expect(page.getByTestId('zone-left')).toContainText('A gone.example.com to 93.184.216.34');
	expect(sent).toEqual([{ zone: 'example.com', forget_records: true }]);

	await page.unroute('**/api/v1/actions/dns.zone_remove');
	await mockAction(page, 'dns.zone_remove', refusal('conflict', 'example.com is used for DNS-01.'), 409);
	await zone.press();
	await dialog.getByRole('button', { name: 'Remove and leave the records' }).click();
	await expect(alert(page)).toContainText('used for DNS-01');
});

test('The restore hold: one way out, the waiting deletions listed before the address is confirmed', async ({ page, server, admin }) => {
	const held = zones({ hold: { since: '2026-12-22T10:00:00Z', pending_deletions: [RECORD] }, pending_deletions: [RECORD] });
	await open(page, server, admin, held);
	const notice = page.getByTestId('dns-hold');
	await expect(notice).toContainText('both would change the same DNS records');
	await expect(notice.getByRole('button')).toHaveCount(1);
	await expect(page.getByRole('button', { name: /Delete now/ })).toHaveCount(0);
	await sound(page, 'restore hold');
	await notice.getByRole('button', { name: 'This machine replaces the old one' }).click();
	const dialog = page.getByRole('dialog', { name: 'Does this machine replace the old one?' });
	await expect(dialog).toContainText('then deletes these records');
	await expect(dialog).toContainText('A gone.example.com to 93.184.216.34');
	await expect(dialog.getByLabel('Public IPv4 address')).toHaveValue('93.184.216.34');
	await sound(page, 'confirm machine dialog');
	await mockAction(page, 'dns.confirm_machine', refusal('invalid_input', 'that is not a public address'), 400);
	await dialog.getByRole('button', { name: 'This machine replaces the old one' }).click();
	await expect(dialog.getByRole('alert')).toContainText('not a public address');
	await page.unroute('**/api/v1/actions/dns.confirm_machine');
	await mockAction(page, 'dns.confirm_machine', { ipv4: '93.184.216.34', pending_deletions: [] });
	await mockAction(page, 'dns.zones_list', zones());
	await dialog.getByRole('button', { name: 'This machine replaces the old one' }).click();
	await expect(notice).toHaveCount(0);
	await expect(status(page)).toContainText('ServerDock changes DNS records again');
	await expect(status(page)).toBeFocused();
});

test('Delete now: what stayed is named; a failure says why', async ({ page, server, admin }) => {
	await open(page, server, admin, zones({ pending_deletions: [RECORD] }));
	const del = page.getByRole('button', { name: 'Delete now the records of gone.example.com' });
	await del.click();
	const dialog = page.getByRole('dialog', { name: 'Delete the records of gone.example.com now?' });
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(del).toBeFocused();
	const asked: unknown[] = [];
	page.on('request', (r) => r.url().endsWith('/domains.dns_fix') && asked.push(r.postDataJSON()));
	await mockAction(page, 'domains.dns_fix', { name: 'gone.example.com', record_result: { done: false, message: 'Cloudflare did not answer; the record was not deleted. Try again.', left: [{ ...RECORD, type: 'AAAA', content: '2606:4700::1111' }] } });
	await del.click();
	await dialog.getByRole('button', { name: 'Delete now' }).click();
	await expect(page.getByTestId('record-result')).toContainText('was not deleted');
	await expect(page.getByTestId('record-result')).toContainText('AAAA gone.example.com to 2606:4700::1111');
	await expect(status(page)).toContainText('Not everything was deleted');
	expect(asked).toEqual([{ name: 'gone.example.com', delete_only: true }]);
	await sound(page, 'pending deletions');
});

test("This server's address: records holding another one are listed and changed only on request", async ({ page, server, admin }) => {
	await open(page, server, admin, zones());
	const sent: { update_records?: boolean }[] = [];
	await page.route('**/api/v1/actions/dns.address_set', (r) => {
		const body = r.request().postDataJSON();
		sent.push(body);
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { ipv4: '93.184.216.50', records: [{ ...RECORD, name: 'shop.example.com', updated: !!body.update_records, ...(body.update_records ? {} : { note: 'Not tried: Cloudflare did not answer or asked to wait. Save the address again with update_records to go on.' }) }] } }) });
	});
	await page.getByRole('button', { name: 'Change address of this server' }).click();
	const dialog = page.getByRole('dialog', { name: 'Address of this server' });
	await dialog.getByLabel('Public IPv4 address').fill('93.184.216.50');
	await dialog.getByRole('button', { name: 'Save address' }).click();
	await expect(dialog).toBeHidden();
	await expect(page.getByTestId('stale-records')).toContainText('shop.example.com to 93.184.216.34: not changed');
	await expect(page.getByTestId('stale-records')).toContainText('Use the button below to go on');
	await expect(page.locator('main')).not.toContainText('update_records');
	await expect(status(page)).toContainText('1 record still holds another address');
	await sound(page, 'stale records');
	await page.getByRole('button', { name: 'Change this record at Cloudflare' }).click();
	await expect(page.getByTestId('stale-records')).toContainText(': changed');
	expect(sent.map((s) => !!s.update_records)).toEqual([false, true]);
});

test('The list cannot be read: it says so and offers Try again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await signIn(page, server, admin);
	await mockAction(page, 'dns.zones_list', refusal('unavailable', 'The database is busy.'), 503);
	await page.goto(`${server.baseURL}/settings/dns`);
	await expect(alert(page)).toContainText('The database is busy');
	await page.unroute('**/api/v1/actions/dns.zones_list');
	await mockAction(page, 'dns.zones_list', zones());
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(page.getByRole('heading', { name: 'Zones' })).toBeVisible();
});

// Security review of F1: the button after a save sends what was saved, whatever the page could read again.
for (const reload of ['slow', 'failing'] as const) {
	test(`Changing records sends the saved address, not the page's old one, with a ${reload} reload`, async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await open(page, server, admin, zones());
		const sent: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/dns.address_set', (r) => {
			const body = r.request().postDataJSON();
			sent.push(body);
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { ipv4: '93.184.216.50', records: [{ ...RECORD, updated: !!body.update_records }] } }) });
		});
		await page.getByRole('button', { name: 'Change address of this server' }).click();
		const dialog = page.getByRole('dialog', { name: 'Address of this server' });
		await dialog.getByLabel('Public IPv4 address').fill('93.184.216.50');
		await page.unroute('**/api/v1/actions/dns.zones_list');
		await page.route('**/api/v1/actions/dns.zones_list', (r) =>
			reload === 'slow' ? new Promise(() => {}) : r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify(refusal('unavailable', 'The database is busy.')) })
		);
		await dialog.getByRole('button', { name: 'Save address' }).click();
		await expect(dialog).toBeHidden();
		await expect(status(page)).toBeFocused();
		await page.getByRole('button', { name: 'Change this record at Cloudflare' }).click();
		await expect.poll(() => sent.length).toBe(2);
		expect(sent[1]).toEqual({ ipv4: '93.184.216.50', ipv6: '', update_records: true });
	});

	test(`A cleared address says the records are deleted, with a ${reload} reload`, async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await open(page, server, admin, zones());
		const sent: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/dns.address_set', (r) => {
			const body = r.request().postDataJSON();
			sent.push(body);
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { records: [{ ...RECORD, updated: !!body.update_records }] } }) });
		});
		await page.getByRole('button', { name: 'Change address of this server' }).click();
		const dialog = page.getByRole('dialog', { name: 'Address of this server' });
		await dialog.getByLabel('Public IPv4 address').fill('');
		await page.unroute('**/api/v1/actions/dns.zones_list');
		await page.route('**/api/v1/actions/dns.zones_list', (r) =>
			reload === 'slow' ? new Promise(() => {}) : r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify(refusal('unavailable', 'The database is busy.')) })
		);
		await dialog.getByRole('button', { name: 'Save address' }).click();
		await expect(page.getByTestId('stale-records')).toContainText('these records are deleted');
		await expect(page.getByTestId('stale-records')).toContainText('A gone.example.com to 93.184.216.34');
		await expect(page.getByRole('button', { name: /Change .* at Cloudflare/ })).toHaveCount(0);
		await page.getByRole('button', { name: 'Delete this record at Cloudflare' }).click();
		await expect(page.getByTestId('stale-records')).toContainText(': deleted');
		expect(sent[1]).toEqual({ ipv4: '', ipv6: '', update_records: true });
	});
}
