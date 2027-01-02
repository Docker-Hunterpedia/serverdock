import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, target, test, rowButton } from './fixtures';
import { mockAction, mockActionError, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0040, G4: ShieldDock's app protection, bans, network data and Cloudflare lookups.
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main input:not([type=radio]):not([type=checkbox]):visible, main select:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5 && !e.classList.contains('link')).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();

async function open(page: Page, server: TestServer, admin: Admin, path: string) {
	seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}${path}`);
}
const bodies = (page: Page, name: string) => {
	const seen: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith(`/actions/${name}`) && seen.push(r.postDataJSON()));
	return seen;
};

test('ShieldDock leads to the protection of the apps: attack, rules for all, log settings', async ({ page, server, admin }) => {
	await open(page, server, admin, '/shield');
	const apps = page.locator('li[data-layer="apps"]');
	await expect(apps.locator('.now')).toHaveText(/Off: no app is protected/);
	await apps.getByRole('link', { name: 'Protect an app' }).click();
	await expect(page.getByTestId('protected-apps')).toContainText('No app has a domain or a public port yet, so there is nothing to protect.');
	await expect(page.getByTestId('rules-state')).toHaveAttribute('data-state', 'off');
	await sound(page, 'the app protection page');

	await page.getByRole('button', { name: 'Switch on Under attack' }).click();
	await expect(status(page)).toContainText('Under attack was saved for shop/api.');
	await expect(page.getByTestId('attack-state')).toContainText('until');
	await expect(page.getByTestId('protected-apps')).toContainText('shop/api');
	await expect(page.getByTestId('protected-apps')).not.toContainText('Enforcing');

	await page.getByRole('button', { name: 'Add a rule' }).click();
	const dialog = page.getByRole('dialog', { name: 'Add a rule' });
	await expect(dialog.getByRole('option', { name: 'Only these addresses' })).toHaveCount(0);
	await dialog.getByLabel('Name').fill('scanners');
	await dialog.getByLabel('Addresses or ranges').fill('203.0.113.0/24');
	await dialog.getByRole('button', { name: 'Save rule' }).click();
	await expect(status(page)).toContainText('Saved the rule scanners.');
	await expect(page.getByTestId('all-rules')).toContainText('203.0.113.0/24');

	await page.getByLabel('Size on each server, in MB').fill('10');
	await page.getByRole('button', { name: 'Save log settings' }).click();
	await expect(alert(page)).toContainText('50 to 2000 MB');
	await expect(alert(page)).toBeFocused();
	await expect(page.getByLabel('Size on each server, in MB')).toHaveAttribute('aria-invalid', 'true');
	await alert(page).getByRole('link', { name: 'Size on each server' }).click();
	await expect(page.getByLabel('Size on each server, in MB')).toBeFocused();
	await expect(page.locator('main')).toContainText('Who would see them: no member at present');
	await page.getByLabel('Size on each server, in MB').fill('300');
	const version = (await callAction<{ rules_version: number }>(page, server, 'guard.overview')).rules_version;
	const saves = bodies(page, 'guard.settings_set');
	await page.getByRole('button', { name: 'Save log settings' }).click();
	await expect(status(page)).toContainText('Saved the request log settings.');
	expect(saves[0]).toMatchObject({ version });
	expect((await callAction<{ log_mb: number }>(page, server, 'guard.overview')).log_mb).toBe(300);
	await sound(page, 'the app protection page with an app and a rule');
});

test('a server without the rules and a page that cannot be loaded are said', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockAction(page, 'guard.overview', { apps: [], rules_version: 2, rules_status: { state: 'not_enforced', reason: 'not confirmed by this server since ServerDock started' }, servers_behind: ['web1'], log_mb: 200, member_addresses: false });
	await open(page, server, admin, '/shield/apps');
	await expect(page.getByTestId('servers-behind')).toContainText('web1');
	await mockActionError(page, 'guard.overview', 503, 'unavailable', 'not now');
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(alert(page)).toContainText('Could not load the app protection.');
	await expect(page.locator('main')).toContainText('may be out of date');
});

const BAN = { service: 'shop/api', address: '203.0.113.9', reason: 'probes', since: '2026-12-23T14:00:00Z', until: '2026-12-23T14:15:00Z', strikes: 10, hits: 3 };

test('bans: unban, a lost answer, a range to block and View requests', async ({ page, server, admin }) => {
	await mockAction(page, 'guard.bans', { bans: [BAN, { ...BAN, address: '2001:db8::/64', per_min: 60, domain: ':8080' }], ranges: [{ service: 'shop/api', range: '203.0.113.0/24', bans: 4, search_engine: true }], full: true });
	await open(page, server, admin, '/shield/bans');
	const bans = page.getByTestId('bans');
	await expect(bans).toContainText('The ban table is full.');
	await expect(bans).toContainText('Slowed to 60 a minute');
	await sound(page, 'the bans');

	await page.route('**/api/v1/actions/guard.unban', (r) => r.abort());
	const unban = rowButton(page, page.getByRole('button', { name: 'Unban 203.0.113.9 of shop/api' }).filter({ visible: true }), '203.0.113.9 of shop/api', 'Unban');
	await unban.press();
	await page.getByRole('dialog').getByRole('button', { name: 'Unban' }).click();
	await expect(alert(page)).toContainText('may or may not have gone through');
	await page.unroute('**/api/v1/actions/guard.unban');
	await mockAction(page, 'guard.unban', { removed: true });
	const sent = bodies(page, 'guard.unban');
	await unban.press();
	await page.getByRole('dialog').getByRole('button', { name: 'Unban' }).click();
	await expect(status(page)).toContainText('took the request to unban 203.0.113.9');
	expect(sent[0]).toMatchObject({ service: 'shop/api', address: '203.0.113.9' });

	await page.getByRole('button', { name: 'Block… 203.0.113.0/24' }).click();
	const rule = page.getByRole('dialog', { name: 'Add a rule' });
	await expect(rule.getByLabel('Addresses or ranges')).toHaveValue('203.0.113.0/24');
	await expect(rule.getByLabel('Name')).toHaveValue(/^Blocked range \d{4}-\d\d-\d\d \d\d:\d\d$/);
	await rule.getByRole('button', { name: 'Cancel' }).click();

	await rowButton(page, page.getByRole('button', { name: 'View requests of 203.0.113.9' }).filter({ visible: true }), '203.0.113.9 of shop/api', 'View requests').press();
	await expect(page.getByRole('textbox', { name: 'Visitor address or range' })).toHaveValue('203.0.113.9');
	// The address is not put into the URL.
	expect(page.url()).not.toContain('203.0.113.9');
});

test('bans that cannot be read are unknown, never none', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockActionError(page, 'guard.bans', 503, 'unavailable', 'web1 did not answer');
	await open(page, server, admin, '/shield/bans');
	await expect(alert(page)).toContainText('Could not read the bans. web1 did not answer');
	await expect(page.getByTestId('bans')).toContainText('Unknown');
	await expect(page.getByTestId('bans')).not.toContainText('No address is banned');
});

const ITEM = { auto: false, present: false, servers: [], source: { name: 'the source', url: 'https://example.com' } };

test('network data: not downloaded, a refused list, queued and not done', async ({ page, server, admin }) => {
	await mockAction(page, 'netdata.status', {
		items: [
			{ ...ITEM, kind: 'country', present: true, fetched_at: 1797000000, entries: 700000, source: { name: 'DB-IP', url: 'https://db-ip.com', licence: 'CC BY 4.0' }, servers: [{ server: 'web1', state: 'sending', have: 50, size: 100 }] },
			{ ...ITEM, kind: 'tor', error: 'the list was refused', refused: { entries: 3, fetched_at: 1797000000, sha256: 'a'.repeat(64) } },
			{ ...ITEM, kind: 'hosting', not_included: ['Microsoft Azure'], parts: [{ name: 'AWS', url: 'https://example.com', error: 'no answer' }] }
		]
	});
	await mockAction(page, 'netdata.refresh', { queued: true });
	await open(page, server, admin, '/shield/network');
	await expect(page.getByTestId('net-tor')).toContainText('Not downloaded.');
	await expect(page.getByTestId('net-country')).toContainText('web1: Being sent (50 %)');
	await expect(page.getByTestId('net-country').getByRole('link', { name: 'DB-IP.com' })).toHaveAttribute('href', 'https://db-ip.com');
	await expect(page.getByTestId('net-hosting')).toContainText('Not included: Microsoft Azure.');
	await expect(page.getByTestId('refused-list')).toContainText('much shorter');
	await sound(page, 'the network data');
	await page.getByTestId('net-tor').getByRole('button', { name: 'Download now (Tor exit list)' }).click();
	await expect(status(page)).toContainText('queued, not done yet');
	await mockActionError(page, 'netdata.set', 409, 'conflict', 'not now');
	await page.getByTestId('net-tor').getByRole('button', { name: 'Download daily (Tor exit list)' }).click();
	await expect(alert(page)).toContainText('Nothing was changed. not now');
});

test('Cloudflare zones: the token is never shown again, refusals keep the form', async ({ page, server, admin }) => {
	const zones = { zones: [] as object[], max: 8, token_note: 'Zone, Analytics, Read. ServerDock cannot see what else it may do.' };
	await page.route('**/api/v1/actions/cf_analytics.list', (r) => r.fulfill({ json: { audit: 'not_audited', data: zones } }));
	await mockActionError(page, 'cf_analytics.zone_set', 409, 'conflict', 'Cloudflare refused the token', 1);
	await open(page, server, admin, '/shield/cloudflare');
	await expect(page.getByTestId('zones')).toContainText('No zone is set up.');
	await expect(page.locator('main')).toContainText('cannot see what else it may do');
	await page.getByRole('button', { name: 'Save zone' }).click();
	await expect(alert(page)).toContainText('Give a label');
	for (const field of ['Label', 'Zone ID', 'API token']) await expect(page.getByLabel(field)).toHaveAttribute('aria-invalid', 'true');
	await alert(page).getByRole('link', { name: 'Zone ID' }).click();
	await expect(page.getByLabel('Zone ID')).toBeFocused();
	await page.getByLabel('Label').fill('Shop');
	await page.getByLabel('Zone ID').fill('a'.repeat(32));
	await page.getByLabel('API token').fill('secret-token-value');
	await expect(page.getByLabel('API token')).toHaveAttribute('type', 'password');
	await page.getByRole('button', { name: 'Save zone' }).click();
	await expect(alert(page)).toContainText('The zone was not saved. Cloudflare refused the token');
	await expect(page.getByLabel('Label')).toHaveValue('Shop');
	await mockAction(page, 'cf_analytics.zone_set', {});
	zones.zones.push({ id: 1, label: 'Shop', zone_id: 'a'.repeat(32), has_token: true, last_used_at: '', limits_at: '' });
	await page.getByRole('button', { name: 'Save zone' }).click();
	await expect(status(page)).toContainText('Saved the zone Shop.');
	await expect(page.getByLabel('API token')).toHaveValue('');
	expect(await page.content()).not.toContain('secret-token-value');

	await mockActionError(page, 'cf_analytics.lookup', 409, 'cf_rate_limited', 'Cloudflare asked to wait 5 minutes');
	await page.getByLabel('Ray ID', { exact: true }).fill('230b030023ae2822');
	await page.getByRole('button', { name: 'Ask Cloudflare' }).click();
	await expect(page.getByTestId('cf-result')).toContainText('wait 5 minutes');
	await sound(page, 'the Cloudflare lookups');
});

test('the last page of bans takes its button with it: focus goes to what was said', async ({ page, server, admin }) => {
	await page.route('**/api/v1/actions/guard.bans', (r) => {
		const more = !!r.request().postDataJSON().cursor;
		return r.fulfill({ json: { audit: 'not_audited', data: { bans: [{ ...BAN, address: more ? '198.51.100.7' : BAN.address }], ranges: [], next: more ? '' : 'n1' } } });
	});
	await open(page, server, admin, '/shield/bans');
	await page.getByRole('button', { name: 'Show more bans' }).click();
	await expect(status(page)).toContainText('2 bans shown.');
	await expect(status(page)).toBeFocused();
});

test('a result at the top of a long ShieldDock page is on screen', async ({ page, server, admin }) => {
	const bans = Array.from({ length: 40 }, (_, i) => ({ ...BAN, address: `198.51.100.${i}` }));
	await page.route('**/api/v1/actions/guard.bans', (r) => {
		const more = !!r.request().postDataJSON().cursor;
		return r.fulfill({ json: { audit: 'not_audited', data: { bans: more ? bans.map((b) => ({ ...b, service: 'shop/web' })) : bans, ranges: [], next: more ? '' : 'n1' } } });
	});
	await open(page, server, admin, '/shield/bans');
	await page.getByRole('button', { name: 'Show more bans' }).click();
	await expect(status(page)).toContainText('80 bans shown.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport({ ratio: 1 });
	await page.goto(`${server.baseURL}/shield/apps`);
	await page.getByRole('button', { name: 'Save log settings' }).click();
	await expect(status(page)).toContainText('Saved the request log settings.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport({ ratio: 1 });
});
