import type { Page, Route } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockServiceDetail, mockServices, serviceFixture } from './seed';

// Plan 0069: logs by time, the links of a crash, and the seconds while a service stops. A test server has no Docker,
// so the actions are answered here; what they do is tested in Go.
test.use({ storageState: { cookies: [], origins: [] } });

const live = [deployFixture({ number: 1, active: true, was_live: true })];
const app = serviceFixture({ project: 'shop', name: 'api' });
const several = serviceFixture({ project: 'shop', name: 'api', instances: [1, 2].map((n) => ({ name: `web.${n}`, process: 'web', number: n, state: 'running' })) });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

const answer = (route: Route, data: unknown) => route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });

/** logs.search, with the requests it got. */
async function search(page: Page, note = '') {
	const asked: Record<string, unknown>[] = [];
	await page.route('**/api/v1/actions/logs.search', (r) => {
		const body = r.request().postDataJSON() as Record<string, unknown>;
		asked.push(body);
		return answer(r, {
			matches: [{ service: 'shop/api', line: `line for ${body.instance ?? 'web.1'}`, ...(body.since || body.until ? { time: '2026-11-20T14:02:00.6Z' } : {}) }],
			services: [{ service: 'shop/api', searched: 1, note }],
			truncated: false
		});
	});
	return asked;
}

const open = async (page: Page, base: string, query = '') => {
	await page.goto(`${base}/services/shop/api/logs${query}`);
	await expect(page.getByRole('heading', { level: 2, name: 'Read or search output' })).toBeVisible();
};
const card = (page: Page) => page.getByTestId('log-search');
const row = (page: Page, text: string) => card(page).getByText(text).filter({ visible: true });

test('reads by time: To includes its second, lines have their time, and what was left out is said', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, app, live);
	const asked = await search(page, 'Cut: only the newest 1,000 lines were read, back to 14:02:00 UTC. Set To to that time to see older ones.');
	await open(page, server.baseURL);
	await expect(card(page).getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/app-logs\/$/);
	await page.getByRole('button', { name: 'Search', exact: true }).click();
	await expect(card(page)).toContainText('Enter a text or a time.');
	await expect(page.getByLabel('Look for')).toBeFocused();
	await page.getByLabel('From (UTC)').fill('2026-11-20T14:02');
	await page.getByLabel('To (UTC)').fill('2026-11-20T14:02');
	await expect(page.getByTestId('tail-fixed')).toBeVisible();
	await expect(page.getByLabel('Lines to read from each service')).toHaveCount(0);
	// The browser of the tests is on UTC: there is no other time to tell.
	await expect(page.getByTestId('your-time')).toHaveCount(0);
	await page.getByRole('button', { name: 'Read', exact: true }).click();
	await expect(page.getByTestId('search-status')).toHaveText('Read 1 line from 14:02:00 to 14:02:00 UTC. Not everything may be shown: see the notes below.');
	expect(asked).toEqual([{ query: '', literal: true, since: '2026-11-20T14:02:00.000Z', until: '2026-11-20T14:02:01.000Z', services: ['shop/api'] }]);
	await expect(row(page, '2026-11-20 14:02:00')).toBeVisible();
	await expect(card(page)).toContainText('shop/api: Cut: only the newest 1,000 lines were read');
	await sound(page, 'logs read by time');
	await page.setViewportSize({ width: 320, height: 800 });
	await sound(page, 'logs read by time at 320 px');
	await page.getByRole('button', { name: 'Clear times' }).click();
	await expect(page.getByRole('button', { name: 'Clear times' })).toBeFocused();
	await expect(page.getByLabel('From (UTC)')).toHaveValue('');
	await expect(page.getByLabel('To (UTC)')).toHaveValue('');
	expect(asked).toHaveLength(1);
});

test('a time that cannot be is refused beside its field, with focus there', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, app, live);
	const asked = await search(page);
	await open(page, server.baseURL);
	await page.getByLabel('From (UTC)').fill('2099-01-01T00:00');
	await page.getByRole('button', { name: 'Read', exact: true }).click();
	await expect(page.getByLabel('From (UTC)')).toBeFocused();
	await expect(page.getByLabel('From (UTC)')).toHaveAccessibleDescription(/From is in the future\./);
	await page.getByLabel('From (UTC)').fill('2026-11-20T14:00');
	await page.getByLabel('To (UTC)').fill('2026-11-20T13:00');
	await page.getByRole('button', { name: 'Read', exact: true }).click();
	await expect(page.getByLabel('To (UTC)')).toBeFocused();
	await expect(page.getByLabel('To (UTC)')).toHaveAccessibleDescription(/To is before From\./);
	await sound(page, 'logs with a field error');
	expect(asked).toHaveLength(0);
});

test('choosing another container empties what was found for the first', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, several, live);
	await search(page);
	await open(page, server.baseURL);
	await page.getByLabel('Look for').fill('line');
	await page.getByRole('button', { name: 'Search', exact: true }).click();
	await expect(row(page, 'line for web.1')).toBeVisible();
	await page.getByLabel('Container to search').selectOption('web.2');
	await expect(card(page).getByText('line for web.1')).toHaveCount(0);
	await expect(page.getByTestId('search-status')).toHaveText('');
});

test('a link to a time fills the fields and reads once, with focus on the card', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, app, live);
	const asked = await search(page);
	await open(page, server.baseURL, '?since=2026-11-20T13%3A57%3A00.000Z&until=2026-11-20T14%3A02%3A10.000Z#search');
	await expect(page.getByTestId('search-status')).toHaveText('Read 1 line from 13:57:00 to 14:02:09 UTC.');
	await expect(page.locator('#search-title')).toBeFocused();
	await expect(page.getByLabel('From (UTC)')).toHaveValue('2026-11-20T13:57');
	await expect(page.getByLabel('To (UTC)')).toHaveValue('2026-11-20T14:02:09');
	expect(asked).toEqual([{ query: '', literal: true, since: '2026-11-20T13:57:00.000Z', until: '2026-11-20T14:02:10.000Z', services: ['shop/api'] }]);
	// Neither new data of the app nor coming back to the tab nor a skip link reads again.
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
	await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
	await page.getByTestId('live-skip').focus();
	await page.keyboard.press('Enter');
	await page.getByLabel('From (UTC)').fill('2026-11-20T13:00');
	await page.waitForTimeout(500);
	expect(asked).toHaveLength(1);
});

test('a refused read of a link is told and not repeated; a time that is not one is ignored', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, app, live);
	let tries = 0;
	page.on('request', (r) => r.url().endsWith('/actions/logs.search') && tries++);
	await mockActionError(page, 'logs.search', 429, 'rate_limited', 'you have a search running: wait for it to end');
	await open(page, server.baseURL, '?since=2026-11-20T13%3A57%3A00.000Z#search');
	await expect(card(page)).toContainText('you have a search running: wait for it to end');
	await page.waitForTimeout(500);
	expect(tries).toBe(1);
	await open(page, server.baseURL, '?since=yesterday#search');
	await expect(page.getByTestId('search-status')).toHaveText('The time in the link was not valid.');
	await expect(page.getByLabel('From (UTC)')).toHaveValue('');
	expect(tries).toBe(1);
});

test.describe('a browser in another time zone', () => {
	test.use({ timezoneId: 'Asia/Damascus' });

	test('the fields stay UTC and say the person’s own time; a server’s clock that differs is named', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'connected', clock_offset_s: 240 }), live);
		const asked = await search(page);
		await open(page, server.baseURL);
		await expect(page.getByTestId('clock-differs')).toHaveText('The clock of web-2 is 4 min ahead.');
		await page.getByLabel('From (UTC)').fill('2026-11-20T14:02');
		await page.getByLabel('To (UTC)').fill('2026-11-20T14:05');
		await expect(page.getByTestId('your-time')).toHaveText('That is 17:02 to 17:05 your time.');
		await expect(page.getByLabel('From (UTC)')).toHaveAccessibleDescription(/17:02 to 17:05 your time/);
		await page.getByRole('button', { name: 'Read', exact: true }).click();
		await expect(page.getByTestId('search-status')).toContainText('from 14:02:00 to 14:05:00 UTC');
		expect(asked[0]).toMatchObject({ since: '2026-11-20T14:02:00.000Z', until: '2026-11-20T14:05:01.000Z' });
		await sound(page, 'logs with another server and time zone');
	});
});

// A screen reader hears the status line only: what was left out must reach it, and nothing may say "no line" then.
const answers = async (page: Page, matches: unknown[], searched: number, note: string, truncated = false) =>
	page.route('**/api/v1/actions/logs.search', (r) => answer(r, { matches, services: [{ service: 'shop/api', searched, note }], truncated }));
const NOT_ALL = 'Not everything may be shown: see the notes below.';
const one = { service: 'shop/api', line: 'a line', time: '2026-11-20T14:02:00.6Z' };

for (const [what, matches, searched, note, truncated] of [
	['a cut read', [one], 240, 'Cut: only the newest 1,000 lines were read, back to 14:02:00 UTC.', false],
	['more than 500', [one], 240, '', true]
] as const) {
	test(`the status line says that not everything may be shown: ${what}`, async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockServiceDetail(page, app, live);
		await answers(page, [...matches], searched, note, truncated);
		await open(page, server.baseURL);
		await page.getByLabel('From (UTC)').fill('2026-11-20T14:02');
		await page.getByLabel('To (UTC)').fill('2026-11-20T14:05');
		await page.getByRole('button', { name: 'Read', exact: true }).click();
		await expect(page.getByTestId('search-status')).toHaveText(`Read 240 lines from 14:02:00 to 14:05:00 UTC. ${NOT_ALL}`);
		await expect(card(page).locator('caption')).toHaveText('Lines, oldest first');
	});
}

for (const [what, searched, note] of [
	['nothing was read', 0, 'Not read: this server is too old to read by time.'],
	['the only line was left out', 1, '1 line at 14:02:00 UTC was left out: it had no end yet.']
] as const) {
	test(`never "no lines" when ${what}`, async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockServiceDetail(page, app, live);
		await answers(page, [], searched, note);
		await open(page, server.baseURL);
		await page.getByLabel('From (UTC)').fill('2026-11-20T14:02');
		await page.getByLabel('To (UTC)').fill('2026-11-20T14:05');
		await page.getByRole('button', { name: 'Read', exact: true }).click();
		const status = page.getByTestId('search-status');
		await expect(status).toHaveText(searched ? `Read 1 line from 14:02:00 to 14:05:00 UTC. ${NOT_ALL}` : 'No lines shown from 14:02:00 to 14:05:00 UTC. See the notes below.');
		await expect(row(page, 'No line to show. See the notes above.')).toBeVisible();
		await expect(card(page)).not.toContainText('No lines.');
	});
}

test('the time fields are read and cleared with the keyboard, and each says whose clock it is', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, app, live);
	const asked = await search(page);
	await open(page, server.baseURL);
	for (const label of ['From (UTC)', 'To (UTC)']) await expect(page.getByLabel(label)).toHaveAccessibleDescription(/clock of the server/);
	await page.getByLabel('To (UTC)').fill('2026-11-20T14:05');
	await page.getByLabel('To (UTC)').press('Enter');
	await expect(page.getByTestId('search-status')).toContainText('up to 14:05:00 UTC');
	expect(asked).toHaveLength(1);
	await page.getByRole('button', { name: 'Clear times' }).press('Enter');
	await expect(page.getByLabel('To (UTC)')).toHaveValue('');
});

test('a memory kill on the Overview links to the output before it', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const killed = serviceFixture({
		project: 'shop',
		name: 'api',
		oom: { at: '2026-11-20T14:02:00.000Z', live: true, deploy: 1, memory_mb: 256, logs_from: '2026-11-20T13:57:00.000Z', logs_until: '2026-11-20T14:02:10.000Z' }
	});
	await mockServices(page, [killed]);
	await mockServiceDetail(page, killed, live);
	const asked = await search(page);
	await page.goto(`${server.baseURL}/`);
	await page.getByTestId('needs-attention').getByRole('link', { name: /See the output before it/ }).click();
	await expect(page.getByTestId('search-status')).toContainText('from 13:57:00 to 14:02:09 UTC');
	await expect(page.locator('#search-title')).toBeFocused();
	expect(asked).toHaveLength(1);
});

test('an app that exited links to its Logs tab', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const gone = serviceFixture({ project: 'shop', name: 'api', state: 'exited' });
	await mockServices(page, [gone]);
	await mockServiceDetail(page, gone, live);
	await page.goto(`${server.baseURL}/`);
	const link = page.getByTestId('needs-attention').getByRole('link', { name: /Open its output/ });
	await expect(link).toHaveAttribute('href', '/services/shop/api/logs');
	await link.click();
	await expect(page.getByRole('button', { name: 'Start live output' })).toBeVisible();
	await expect(page.locator('h1')).toBeFocused();
});

// ---- the seconds of a stop ----

const stopping = (progress?: { elapsed_s: number; longest_s: number; over: boolean }) =>
	serviceFixture({ project: 'shop', name: 'api', state: 'stopping', stop: { at: '2026-11-20T14:02:00.000Z', ...(progress ? { progress } : {}) } });

/** services.get gives what `now` holds, or fails. Every status line that was said is kept. */
async function stops(page: Page) {
	const now: { service: ReturnType<typeof serviceFixture>; fail?: boolean; asked: number } = { service: stopping({ elapsed_s: 0, longest_s: 30, over: false }), asked: 0 };
	await mockAction(page, 'deploys.list', { service: 'shop/api', deploys: live });
	await page.route('**/api/v1/actions/services.get', (r) => {
		now.asked++;
		if (now.fail) return r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"no"}}' });
		return answer(r, now.service);
	});
	await page.addInitScript(() => {
		const said: string[] = [];
		(window as unknown as { said: string[] }).said = said;
		// What a screen reader would be given: each change of each live region.
		const last = new WeakMap<Element, string>();
		new MutationObserver(() => {
			for (const e of document.querySelectorAll('[role="status"], [aria-live], [role="alert"]')) {
				const text = e.textContent?.trim() ?? '';
				if (text && last.get(e) !== text) said.push(text);
				last.set(e, text);
			}
		}).observe(document, { subtree: true, childList: true, characterData: true });
	});
	return now;
}
const said = async (page: Page) => (await page.evaluate(() => (window as unknown as { said: string[] }).said)).filter((t) => /stop|second/i.test(t));

test('the seconds change only with an answer, and are never read out', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.clock.install();
	const now = await stops(page);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const banner = page.getByTestId('stopping');
	await expect(banner).toHaveText('Stopping, 0 of 30 s');
	await sound(page, 'a service that stops');
	// Time passes without an answer: the page counts nothing by itself.
	await page.clock.runFor(1500);
	await expect(banner).toHaveText('Stopping, 0 of 30 s');
	now.service = stopping({ elapsed_s: 4, longest_s: 30, over: false });
	await page.clock.runFor(1000);
	await expect(banner).toHaveText('Stopping, 4 of 30 s');
	now.service = stopping({ elapsed_s: 30, longest_s: 30, over: true });
	await page.clock.runFor(2500);
	await expect(banner).toHaveText('Stopping. The 30 s are over; waiting for Docker to end it.');
	now.service = serviceFixture({ project: 'shop', name: 'api', state: 'stopped', stop: { at: '2026-11-20T14:02:00.000Z' } });
	await page.clock.runFor(2500);
	await expect(page.getByTestId('stopped')).toContainText('This service is stopped.');
	const spoken = await said(page);
	expect(spoken).toEqual(['Stopping shop/api. This can take up to 30 seconds.', 'The 30 seconds are over. Waiting for Docker to end shop/api.', expect.stringMatching(/shop\/api.*stopped/i)]);
});

test('after an answer that failed no old number is shown', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await signIn(page, server, admin);
	await page.clock.install();
	const now = await stops(page);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.getByTestId('stopping')).toHaveText('Stopping, 0 of 30 s');
	now.fail = true;
	await page.clock.runFor(2500);
	await expect(page.getByTestId('stopping')).toHaveText('Stopping. Use Refresh to see how it goes.');
	// The follow gives up after ten minutes: still no number.
	now.fail = false;
	await page.clock.fastForward('11:00');
	await page.clock.runFor(15_000);
	await expect(page.getByTestId('stopping')).not.toContainText(' of 30 s');
});

test('Refresh after the follow gave up brings the count back', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await signIn(page, server, admin);
	await page.clock.install();
	const now = await stops(page);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const banner = page.getByTestId('stopping');
	await expect(banner).toHaveText('Stopping, 0 of 30 s');
	now.fail = true;
	for (let i = 0; i < 6; i++) await page.clock.runFor(3000);
	await expect(banner).toHaveText('Stopping. Use Refresh to see how it goes.');
	now.fail = false;
	now.service = stopping({ elapsed_s: 9, longest_s: 30, over: false });
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(banner).toHaveText('Stopping, 9 of 30 s');
	now.service = stopping({ elapsed_s: 14, longest_s: 30, over: false });
	await page.clock.runFor(5000);
	await expect(banner).toHaveText('Stopping, 14 of 30 s');
});

test('a second stop on the same page is said too', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await signIn(page, server, admin);
	await page.clock.install();
	const now = await stops(page);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.getByTestId('stopping')).toHaveText('Stopping, 0 of 30 s');
	now.service = serviceFixture({ project: 'shop', name: 'api', state: 'stop_failed', stop: { at: '2026-11-20T14:02:00.000Z', reason: 'Docker did not answer' } });
	for (let i = 0; i < 2; i++) await page.clock.runFor(2500);
	await expect(page.getByTestId('stopped')).toContainText('Failed to stop');
	now.service = stopping({ elapsed_s: 0, longest_s: 30, over: false });
	await mockAction(page, 'services.stop', { service: 'shop/api', job: 7, status: 'queued' });
	await page.getByRole('button', { name: 'Retry stop', exact: true }).click();
	await page.getByRole('dialog').getByRole('button', { name: /^(Retry stop|Stop)$/ }).click();
	await expect(page.getByTestId('stopping')).toHaveText('Stopping, 0 of 30 s');
	for (let i = 0; i < 2; i++) await page.clock.runFor(2500);
	expect((await said(page)).filter((t) => t.startsWith('Stopping shop/api.'))).toHaveLength(2);
});
