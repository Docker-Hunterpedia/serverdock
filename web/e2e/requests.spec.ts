import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, target, test } from './fixtures';
import { mockAction, mockActionError, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0040, G3: a service's Requests tab.
// Not UTC, so that a local time would show: end times are given and typed in UTC.
test.use({ storageState: { cookies: [], origins: [] }, timezoneId: 'Asia/Tokyo' });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main input:not([type=radio]):not([type=checkbox]):visible, main select:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5 && !e.classList.contains('link')).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();

async function open(page: Page, server: TestServer, admin: Admin, tab = 'requests') {
	seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 1, live: true }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/${tab}`);
}

const EVIL = `/a\u202E<img src=x onerror=alert(1)>/${'x'.repeat(200)}`;
const LINE = { time: '2026-12-23T14:00:00Z', id: '0123456789abcdef0123456789abcdef', method: 'GET', path: EVIL, status: 403, duration_ms: 3, bytes: 12, address: '203.0.113.9', via: 'cloudflare', country_from_cloudflare: 'DE', ray: '230b030023ae2822-SJC', decision: 'block', rule: 1, user_agent: 'curl/8' };
const FOUND = { service: 'shop/api', lines: [LINE], done: false, cursor: 'c1', examined: 1, limited_lines: 7, disk_lines: 0, oldest: '2026-12-22T00:00:00Z', logging: 'all', addresses: true };
const ZONES = { zones: [{ id: 1, label: 'Shop', zone_id: 'a'.repeat(32), has_token: true, last_used_at: '', limits_at: '' }], max: 8, token_note: '' };
const bodies = (page: Page, name: string) => {
	const seen: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith(`/actions/${name}`) && seen.push(r.postDataJSON()));
	return seen;
};

test('search, a request, its trace, Block from the row and Look up at Cloudflare', async ({ page, server, admin }) => {
	await page.route('**/api/v1/actions/requests.search', (r) =>
		// the second page is the last one
		r.fulfill({ json: { audit: 'not_audited', data: r.request().postDataJSON().cursor ? { ...FOUND, done: true, cursor: '' } : FOUND } })
	);
	await mockAction(page, 'cf_analytics.list', ZONES);
	await mockAction(page, 'requests.trace', { id: LINE.id, at: LINE.time, notes: ['No request log has a line with this ID.'], output: [{ service: 'shop/api', line: `handled ${LINE.id}` }] });
	await mockAction(page, 'cf_analytics.lookup', { events: [], from: '2026-12-23T13:00:00Z', to: '2026-12-23T14:05:00Z', cut: true, more: false, sampled: 'Sampled by Cloudflare.', scope: '', empty: 'Cloudflare has no security event for this Ray ID. That does not prove that the request reached your server.' });
	await open(page, server, admin);
	await expect(page.locator('main')).toContainText('This app keeps no request log.');
	const asked = bodies(page, 'requests.search');
	await page.getByRole('textbox', { name: 'Status', exact: true }).fill('403');
	await page.getByRole('button', { name: 'Search requests' }).click();
	await expect(status(page)).toContainText('1 request shown.');
	await expect(page.getByTestId('search-info')).toContainText('7 lines over the limit a second');
	expect(asked[0]).toEqual({ service: 'shop/api', status: '403' });
	// A stranger's path is text, cut, with a way to see all.
	await expect(page.locator('main img')).toHaveCount(0);
	await page.getByRole('button', { name: /Show all/ }).filter({ visible: true }).click();
	await expect(page.locator('main')).toContainText('x'.repeat(200));
	await sound(page, 'the requests tab with a result');
	await page.getByRole('button', { name: 'Read older lines' }).click();
	await expect(status(page)).toContainText('2 requests shown.');
	// The button that was pressed is gone: focus is on what was said.
	await expect(page.getByRole('button', { name: 'Read older lines' })).toHaveCount(0);
	await expect(status(page)).toBeFocused();
	expect(asked[1]).toMatchObject({ cursor: 'c1', status: '403' });

	const opener = page.getByRole('button', { name: /^Details of GET/ }).filter({ visible: true }).first();
	await expect(opener).toHaveCSS('white-space', 'nowrap');
	// A bidi override in a path reorders nothing: it is shown as what it is.
	const results = page.getByTestId('requests-card');
	await expect(results).toContainText('/a\\u202E<img');
	expect(await results.textContent()).not.toContain('\u202E');
	await opener.click();
	const dialog = page.getByRole('dialog', { name: 'Request' });
	// The dialog is read from its top: the heading has focus and the request is in view.
	await expect(dialog.getByRole('heading', { level: 2, name: 'Request' })).toBeFocused();
	await expect(dialog.getByTestId('request-detail').locator('dt').first()).toBeInViewport();
	await expect(dialog.getByRole('combobox', { name: 'Cloudflare zone' })).toHaveValue('1');
	await dialog.getByRole('button', { name: 'Trace' }).click();
	await expect(dialog.getByTestId('trace')).toContainText('handled 0123456789abcdef');
	// Only one line is live; the lines of output are beside it.
	const traced = dialog.getByTestId('trace').getByRole('status');
	await expect(traced).toHaveText('Trace ready: 1 line of output.');
	await expect(traced).toBeFocused();
	await dialog.getByRole('button', { name: 'Ask Cloudflare' }).click();
	await expect(dialog.getByTestId('cf-result')).toContainText('does not prove that the request reached your server');
	await expect(dialog.getByTestId('cf-result')).toContainText('The time range was cut');
	await expect(dialog.getByTestId('cf-result').getByRole('status')).toHaveText('Cloudflare answered: 0 events.');
	await expect(dialog.getByTestId('cf-result').getByRole('status')).toBeFocused();
	await sound(page, 'the request dialog');
	await page.keyboard.press('Escape');
	await expect(opener).toBeFocused();

	await opener.click();
	await dialog.getByRole('button', { name: 'Block this address…' }).click();
	const rule = page.getByRole('dialog', { name: 'Add a rule' });
	await expect(rule.getByLabel('Addresses or ranges')).toHaveValue('203.0.113.9');
	const inADay = new Date(Date.now() + 24 * 3_600_000).toISOString();
	await expect(rule.getByLabel('Ends (UTC)')).toHaveValue(new RegExp(`^${inADay.slice(0, 13)}`));
	// Members see rule names: none holds a visitor's address.
	await expect(rule.getByLabel('Name')).toHaveValue(/^Blocked address \d{4}-\d\d-\d\d \d\d:\d\d$/);
	const saved = bodies(page, 'guard.rules_set');
	await rule.getByRole('button', { name: 'Save rule' }).click();
	await expect(status(page)).toContainText('Saved the rule Blocked address ');
	expect(saved[0]).toMatchObject({ service: 'shop/api', rules: [{ action: 'block', match: { cidrs: ['203.0.113.9'] } }] });
});

// The browser is on Asia/Tokyo: a field read as local time would send nine hours less.
test('From and To are UTC, the clock of the list', async ({ page, server, admin }) => {
	await mockAction(page, 'requests.search', FOUND);
	await open(page, server, admin);
	await page.getByText('More filters').click();
	await page.getByLabel('From (UTC)').fill('2026-12-23T13:00');
	await page.getByLabel('To (UTC)').fill('2026-12-23T14:05');
	const sent = bodies(page, 'requests.search');
	await page.getByRole('button', { name: 'Search requests' }).click();
	await expect.poll(() => sent.length).toBeGreaterThan(0);
	expect(sent.at(-1)).toMatchObject({ from: '2026-12-23T13:00:00Z', to: '2026-12-23T14:05:00Z' });
	await expect(page.locator('main')).toContainText('2026-12-23 14:00 UTC');
});

test('the request log that cannot be searched, and log settings that save', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockActionError(page, 'requests.search', 503, 'unavailable', 'web1 did not answer');
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Search requests' }).click();
	await expect(alert(page)).toContainText('The request log was not searched. web1 did not answer');
	await page.getByRole('button', { name: 'Trace this request ID' }).click();
	await expect(alert(page)).toContainText('Enter a request ID first.');
	await page.getByRole('combobox', { name: 'Request ID' }).selectOption('replace');
	await expect(page.locator('main')).toContainText('Mercado Pago');
	await page.getByLabel('Request log', { exact: true }).selectOption('errors');
	await page.getByLabel('Days kept (1 to 30)').fill('90');
	await page.getByRole('button', { name: 'Save log settings' }).click();
	await expect(alert(page)).toContainText('a whole number from 1 to 30');
	await expect(page.getByLabel('Days kept (1 to 30)')).toHaveAttribute('aria-invalid', 'true');
	await expect(page.getByLabel('Days kept (1 to 30)')).toHaveAccessibleDescription(/a whole number from 1 to 30/);
	await page.getByLabel('Days kept (1 to 30)').fill('3');
	await page.getByRole('button', { name: 'Save log settings' }).click();
	// The state named after a save is the protection's, not the log's.
	await expect(status(page)).toContainText(/Protection: (Off|On)/);
	const got = await callAction<{ settings: { log: { mode: string; days: number }; request_id: string } }>(page, server, 'guard.get', { service: 'shop/api' });
	expect(got.settings).toMatchObject({ request_id: 'replace', log: { mode: 'errors', days: 3 } });
	await sound(page, 'the requests tab settings');
});

test('a member searches, sees no address and can neither block nor ask Cloudflare', async ({ page, server, admin }) => {
	await page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['guard.get', 'requests.search', 'requests.trace', 'services.get', 'deploys.list', 'services.runtime', 'system.info'] } });
	});
	await mockAction(page, 'requests.search', { ...FOUND, addresses: false, lines: [{ ...LINE, address: undefined }] });
	const cloudflare = bodies(page, 'cf_analytics.list');
	await open(page, server, admin);
	await expect(page.getByRole('textbox', { name: 'Visitor address or range' })).toHaveCount(0);
	await page.getByRole('button', { name: 'Search requests' }).click();
	await expect(page.getByTestId('search-info')).toContainText('Visitor addresses are not shown to you.');
	await page.getByRole('button', { name: /^Details of GET/ }).filter({ visible: true }).click();
	const dialog = page.getByRole('dialog', { name: 'Request' });
	await expect(dialog.getByRole('button', { name: 'Trace' })).toBeVisible();
	await expect(dialog.getByRole('button', { name: /Block|Ask Cloudflare/ })).toHaveCount(0);
	await expect(page.locator('main')).not.toContainText('203.0.113.9');
	await expect(page.getByRole('button', { name: 'Save log settings' })).toHaveCount(0);
	expect(cloudflare).toHaveLength(0);
});

test('how long addresses are kept is not guessed when it could not be loaded', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockActionError(page, 'guard.get', 503, 'unavailable', 'no answer');
	await open(page, server, admin);
	await expect(page.locator('main')).toContainText('How long they are kept could not be loaded.');
	await expect(page.locator('main')).not.toContainText('at most');
});

test('after the last older lines and after saving the log settings, the result is on screen', async ({ page, server, admin }) => {
	const many = Array.from({ length: 40 }, (_, i) => ({ ...LINE, path: `/p/${i}` }));
	await page.route('**/api/v1/actions/requests.search', (r) => {
		const more = !!r.request().postDataJSON().cursor;
		return r.fulfill({ json: { audit: 'not_audited', data: { ...FOUND, lines: many, done: more, cursor: more ? '' : 'c1' } } });
	});
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Search requests' }).click();
	await page.getByRole('button', { name: 'Read older lines' }).click();
	await expect(status(page)).toContainText('80 requests shown.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport({ ratio: 1 });
	await page.getByRole('button', { name: 'Save log settings' }).click();
	await expect(status(page)).toContainText('Saved.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport({ ratio: 1 });
});
