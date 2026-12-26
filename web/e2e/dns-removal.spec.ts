import type { Page } from '@playwright/test';
import { expect, expireStepUp, nextCode, signIn, test } from './fixtures';
import { dom, mockAction, mockDomains, refusal } from './domains-helpers';
import { sound, zones } from './dns-helpers';
import { seedService } from './seed';

// Plan 0041, 41-F2/F3: what the dialogs that delete services or revoke a server say about DNS records, and what they send.
test.use({ storageState: { cookies: [], origins: [] } });

const REC = { type: 'A', name: 'shop.example.com', content: '93.184.216.34', state: 'ok' };
const records = (service: string) => [dom({ name: 'shop.example.com', service, state: 'secure', zone: 'example.com', records: [REC] })];
const CHECK = "Keep ServerDock's DNS records at Cloudflare";

async function capture(page: Page, action: string, data: unknown) {
	const sent: Record<string, unknown>[] = [];
	await page.route(`**/api/v1/actions/${action}`, (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data }) });
	});
	return sent;
}

test('Delete service: the records are named, and kept when chosen', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 80 });
	await signIn(page, server, admin);
	await mockDomains(page, records('shop/api'));
	const sent = await capture(page, 'services.delete', { cancelled: 0, flagged: false });
	await page.goto(`${server.baseURL}/services/shop/api/settings?part=delete`);
	await page.getByRole('button', { name: 'Delete service' }).click();
	const dialog = page.getByRole('dialog', { name: 'Delete shop/api?' });
	await expect(dialog).toContainText('A shop.example.com to 93.184.216.34');
	await expect(dialog).toContainText('Records you made by hand stay');
	await sound(page, 'delete service with records');
	await dialog.getByLabel(CHECK).check();
	await dialog.getByLabel('Type shop/api to confirm').fill('shop/api');
	await dialog.getByRole('button', { name: 'Delete service' }).click();
	await expect(page).toHaveURL(/\/services$/);
	expect(sent).toEqual([{ service: 'shop/api', keep_dns: true }]);
});

test('Delete environment: the records are named; unread records still offer to keep them', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	seedService(server, { project: 'shop', name: 'web' });
	seedService(server, { project: 'shop-staging', name: 'web' });
	server.sql("UPDATE projects SET environment = 'staging', environment_of = 'shop' WHERE name = 'shop-staging'");
	await signIn(page, server, admin);
	await mockAction(page, 'domains.list', refusal('unavailable', 'the database is busy'), 503);
	const sent = await capture(page, 'environments.delete', { project: 'shop-staging', queued: [{ service: 'shop-staging/web' }] });
	await page.goto(`${server.baseURL}/services/environments?project=shop`);
	const open = page.getByRole('button', { name: /^Delete this environment…/ });
	await open.click();
	const dialog = page.getByRole('dialog', { name: 'Delete the staging environment?' });
	await expect(dialog).toContainText('could not read the DNS records');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await page.unroute('**/api/v1/actions/domains.list');
	await mockDomains(page, records('shop-staging/web'));
	await open.click();
	await expect(dialog).toContainText('A shop.example.com to 93.184.216.34');
	await dialog.getByLabel(CHECK).check();
	await dialog.getByLabel('Type shop-staging to confirm').fill('shop-staging');
	await dialog.getByRole('button', { name: 'Delete shop-staging', exact: true }).click();
	await expect.poll(() => sent).toEqual([{ project: 'shop-staging', services: ['web'], keep_dns: true }]);
});

const SERVER = { name: 'web-2', kind: 'remote', state: 'enrolled', status: 'connected', connected: true, projects: 1, services: 1, agent_version: '0.3.0', hub_version: '0.3.0', caps: [], apps: [{ service: 'shop/api' }], created_at: '2026-12-13T09:00:00Z' };

test("A server's page: its address, and Revoke lists its records and asks for a fresh code to delete them", async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'servers.get', SERVER);
	await mockAction(page, 'services.list', { services: [{ service: 'shop/api', project: 'shop', name: 'api', server: 'web-2', state: 'running' }] });
	await mockDomains(page, records('shop/api'));
	await mockAction(page, 'dns.zones_list', zones({ server_addresses: [{ server: 'web-2', ipv4: '93.184.216.50' }] }));
	await page.goto(`${server.baseURL}/servers/web-2`);
	await expect(page.locator('main')).toContainText('93.184.216.50');
	const sent: Record<string, unknown>[] = [];
	await page.route('**/api/v1/actions/servers.revoke', (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length === 1) return r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify(refusal('mfa_required', 'fresh two-factor confirmation required to delete DNS records')) });
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { name: 'web-2', disconnected: true, dns_records: ['A shop.example.com 93.184.216.50'], dns_notice: 'These records are being deleted.' } }) });
	});
	const revoke = page.getByRole('button', { name: 'Revoke web-2' });
	await revoke.click();
	const dialog = page.getByRole('dialog', { name: 'Revoke web-2?' });
	await expect(dialog).toContainText('A shop.example.com to 93.184.216.34');
	await sound(page, 'revoke with records');
	await dialog.getByLabel('Also delete these DNS records at Cloudflare').check();
	expireStepUp(server);
	await dialog.getByRole('button', { name: 'Revoke web-2' }).click();
	const code = page.getByRole('dialog', { name: 'Confirm it is you' });
	await code.getByRole('textbox').fill(nextCode(admin));
	const go = code.getByRole('button', { name: 'Revoke web-2' });
	if (await go.isVisible()) await go.click();
	await expect(page.getByTestId('revoked-records')).toContainText('These records are being deleted.');
	expect(sent).toEqual([
		{ name: 'web-2', delete_dns: true },
		{ name: 'web-2', delete_dns: true }
	]);
});

test('Revoke without records offers no choice; declining the code changes nothing', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'servers.get', SERVER);
	await mockAction(page, 'services.list', { services: [] });
	await mockDomains(page, []);
	await mockAction(page, 'dns.zones_list', zones());
	await page.goto(`${server.baseURL}/servers/web-2`);
	await page.getByRole('button', { name: 'Revoke web-2' }).click();
	const dialog = page.getByRole('dialog', { name: 'Revoke web-2?' });
	await expect(dialog.getByRole('checkbox')).toHaveCount(0);
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.locator('main')).toContainText('Cancelled. web-2 was not revoked.');
});

// Security review of F3: the alert of a revoked server asks for its records to be deleted, so the page keeps that way.
for (const reload of ['slow', 'failing'] as const) {
	test(`A revoked server's records can still be deleted, after a ${reload} reload`, async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await mockAction(page, 'servers.get', SERVER);
		await mockAction(page, 'services.list', { services: [] });
		await mockDomains(page, []);
		await mockAction(page, 'dns.zones_list', zones());
		await page.goto(`${server.baseURL}/servers/web-2`);
		const sent = await capture(page, 'servers.revoke', { name: 'web-2', disconnected: true, dns_records: ['A shop.example.com 93.184.216.50'], dns_notice: 'These DNS records still point to the server.' });
		await page.getByRole('button', { name: 'Revoke web-2' }).click();
		await page.unroute('**/api/v1/actions/servers.get');
		let gets = 0;
		await page.route('**/api/v1/actions/servers.get', (r) => {
			gets++;
			// The read after the revoke does not come back; a later one says revoked.
			if (gets === 1) return reload === 'slow' ? new Promise(() => {}) : r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify(refusal('unavailable', 'the database is busy')) });
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { ...SERVER, state: 'revoked', status: 'revoked', connected: false } }) });
		});
		await page.getByRole('dialog', { name: 'Revoke web-2?' }).getByRole('button', { name: 'Revoke web-2' }).click();
		await expect.poll(() => gets).toBe(1);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await page.getByRole('button', { name: 'Delete its DNS records of web-2' }).click();
		const dialog = page.getByRole('dialog', { name: 'Delete the DNS records of web-2?' });
		await expect(dialog).toContainText('Records made by hand stay');
		await sound(page, 'delete the records of a revoked server');
		await dialog.getByRole('button', { name: 'Delete the records' }).click();
		await expect.poll(() => sent.length).toBe(2);
		// Never a revoke: the name may belong to a new server by now.
		expect(sent[1]).toEqual({ name: 'web-2', delete_dns: true, dns_only: true });
		await expect(page.getByTestId('revoked-records')).toContainText('A shop.example.com');
	});
}

test('"Delete its DNS records" of a name that is enrolled again deletes nothing and reads the server again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await signIn(page, server, admin);
	await mockAction(page, 'servers.get', SERVER);
	await mockAction(page, 'services.list', { services: [] });
	await mockDomains(page, []);
	await mockAction(page, 'dns.zones_list', zones());
	await page.goto(`${server.baseURL}/servers/web-2`);
	await mockAction(page, 'servers.revoke', { name: 'web-2', disconnected: true, dns_records: ['A shop.example.com 93.184.216.50'], dns_notice: 'These DNS records still point to the server.' });
	await page.getByRole('button', { name: 'Revoke web-2' }).click();
	await mockAction(page, 'servers.get', { ...SERVER, state: 'revoked', status: 'revoked', connected: false });
	await page.getByRole('dialog', { name: 'Revoke web-2?' }).getByRole('button', { name: 'Revoke web-2' }).click();
	const del = page.getByRole('button', { name: 'Delete its DNS records of web-2' });
	await del.click();
	// Somebody enrolled the name again meanwhile.
	await mockAction(page, 'servers.get', SERVER);
	await page.route('**/api/v1/actions/servers.revoke', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(refusal('not_revoked', 'web-2 is enrolled again')) }));
	await page.getByRole('dialog', { name: 'Delete the DNS records of web-2?' }).getByRole('button', { name: 'Delete the records' }).click();
	await expect(page.getByRole('alert')).toContainText('web-2 is enrolled again');
	await expect(page.getByRole('button', { name: 'Revoke web-2' })).toBeVisible();
	await expect(del).toHaveCount(0);
});

// Security review of round 2: a record changed outside ServerDock stays, so no dialog offers to delete it.
test('Revoke and "Delete its DNS records" do not list a changed record as one that goes', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'servers.get', SERVER);
	await mockAction(page, 'services.list', { services: [{ service: 'shop/api', project: 'shop', name: 'api', server: 'web-2', state: 'running' }] });
	const rec = (name: string, state: string) => ({ type: 'A', name, content: '93.184.216.34', state, checked_at: '2026-12-20T10:00:00Z' });
	await mockDomains(page, [{ name: 'ours.example.com', service: 'shop/api', state: 'secure', records: [rec('ours.example.com', 'ok'), rec('theirs.example.com', 'changed_outside')] } as never]);
	await mockAction(page, 'dns.zones_list', zones());
	await page.goto(`${server.baseURL}/servers/web-2`);
	await page.getByRole('button', { name: 'Revoke web-2' }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText('that point at it: A ours.example.com to 93.184.216.34.');
	await expect(dialog).toContainText('they stay and you delete them by hand: A theirs.example.com');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await page.unroute('**/api/v1/actions/servers.get');
	await mockAction(page, 'servers.get', { ...SERVER, state: 'revoked', status: 'revoked', connected: false });
	await page.getByRole('button', { name: 'Refresh' }).click();
	await page.getByRole('button', { name: 'Delete its DNS records of web-2' }).click();
	await expect(dialog).toContainText('also deletes its DNS records at Cloudflare: A ours.example.com to 93.184.216.34.');
	await expect(dialog).toContainText('delete them by hand: A theirs.example.com');
});
