import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, expireStepUp, signIn, test } from './fixtures';
import type { TestServer } from './server';

// Plan 0064 A: the health page of a database. The actions are faked (no Docker here): what the page shows of an answer,
// and what it asks, is checked.
test.use({ storageState: { cookies: [], origins: [] } });

const READING = {
	connections: 84,
	max_connections: 100,
	size_bytes: 1.5 * 2 ** 30,
	longest_query_s: 400,
	lock_waits: 0,
	running: [{ kind: 'SELECT', seconds: 400 }],
	slow: [
		{ id: '1', calls: 7, mean_ms: 1200, max_ms: 3000 },
		{ id: '2', calls: 1, mean_ms: 0.4, max_ms: 0.4 }
	]
};
const HTML = '<img src=x onerror="window.pwned=1">';
const health = (over: Record<string, unknown> = {}) => ({
	service: 'shop/db',
	engine: 'postgres',
	read_at: new Date().toISOString(),
	findings: [{ text: '84 of 100 connections are used.', try: 'Check for an app.' }],
	slow: { state: 'on', can_turn_off: true, can_reset: true },
	texts: false,
	reading: READING,
	...over
});

const open = (page: Page, server: TestServer) => page.goto(`${server.baseURL}/databases/shop/db/health`);
const announced = (page: Page) => page.locator('main p.sr[role="status"]:not([data-testid="said"])');

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

/** Answers an action with the next of the answers, the last one again and again, and keeps what was sent. */
async function answers(page: Page, name: string, ...list: (unknown | [number, string, string])[]) {
	const sent: unknown[] = [];
	await page.route(`**/api/v1/actions/${name}`, (route) => {
		sent.push(route.request().postDataJSON());
		const data = list[Math.min(sent.length, list.length) - 1];
		if (Array.isArray(data)) return route.fulfill({ status: data[0] as number, contentType: 'application/json', body: JSON.stringify({ error: { code: data[1], message: data[2] } }) });
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return sent;
}

test('a reading: figures, what stands out, no text until it is asked for', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const plain = await answers(page, 'databases.health', health());
	const texts = await answers(page, 'databases.health_texts', health({ texts: true, reading: { ...READING, slow: [{ ...READING.slow[0], text: `SELECT ${HTML}` }, READING.slow[1]] } }));
	await open(page, server);
	const main = page.locator('main');
	await expect(main).toContainText('84 of 100');
	await expect(main).toContainText('Try: Check for an app.');
	await expect(main).toContainText('Not available'); // cache hits were not given: not zero
	await expect(main).toContainText('SELECT for 6 min 40 s');
	await expect(main.getByText('Query 1 (text hidden)').filter({ visible: true })).toBeVisible();
	expect(texts).toHaveLength(0);
	await expect(page.locator('#main').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/database-health\/$/);
	await sound(page, 'the health of a database');

	const show = page.getByRole('button', { name: 'Show query texts' });
	await expect(show).toHaveAttribute('aria-pressed', 'false');
	await show.click();
	await expect(show).toHaveAttribute('aria-pressed', 'true');
	await expect(main.getByText(`SELECT ${HTML}`).filter({ visible: true })).toBeVisible();
	await expect(main.getByText('Not shown: ServerDock cannot tell what in it is a value').filter({ visible: true })).toBeVisible();
	await expect(announced(page)).toHaveText('Query texts are shown.');
	expect(await page.evaluate(() => (window as { pwned?: number }).pwned)).toBeUndefined();
	await sound(page, 'the health with query texts');
	await show.click();
	await expect(main.getByText(HTML)).toHaveCount(0);
	expect(plain).toHaveLength(2);
});

test('turning on asks first, then for a code, and says so only when it is done', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await answers(page, 'databases.health', health({ slow: { state: 'off', can_turn_on: true }, findings: [], reading: { ...READING, slow: [] } }), health({ reading: { ...READING, slow: [] } }));
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/databases.slow_queries_set', async (route) => {
		sent.push(route.request().postDataJSON());
		await held;
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { on: true, note: 'Slow queries are recorded from now on.' } }) });
	});
	await open(page, server);
	await expect(page.locator('main')).toContainText('Nothing stands out in this reading.');
	await page.getByRole('button', { name: 'Turn on slow queries…' }).click();
	const dialog = page.getByRole('dialog');
	await expect(dialog).toContainText('its apps lose their connection');
	// A question taller than the screen (320 px) is read from its heading; elsewhere Cancel has the focus.
	const tall = await dialog.evaluate((d) => d.scrollHeight > d.clientHeight);
	await expect(tall ? dialog.getByRole('heading') : dialog.getByRole('button', { name: 'Cancel' })).toBeFocused();
	await dialog.getByRole('button', { name: 'Turn on' }).click();
	await expect(page.getByTestId('changing')).toContainText('Leaving this page does not stop it.');
	await expect(page.locator('main')).not.toContainText('recorded from now on');
	await expect(page.getByRole('button', { name: 'Read again' })).toHaveAttribute('aria-disabled', 'true');
	release();
	await expect(page.getByTestId('said')).toHaveText('Slow queries are recorded from now on.');
	await expect(page.getByTestId('said')).toBeVisible();
	await expect(page.getByRole('heading', { name: 'Slow queries' })).toBeFocused();
	expect(sent).toEqual([{ service: 'shop/db', on: true }]);
});

test('an old code is asked for again, and Cancel changes nothing', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await answers(page, 'databases.health', health({ slow: { state: 'off', can_turn_on: true } }));
	expireStepUp(server);
	await open(page, server);
	await page.getByRole('button', { name: 'Turn on slow queries…' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Turn on' }).click();
	// The real server refuses the old code, and the page asks for a new one.
	await expect(page.getByRole('dialog', { name: 'Confirm it is you' })).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(page.getByTestId('said')).toHaveText('Cancelled. Nothing was changed.');
});

test('unread shows no old number; ClickHouse and MongoDB say what is not there', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await signIn(page, server, admin);
	await answers(
		page,
		'databases.health',
		health(),
		[409, 'conflict', 'The database is too busy to answer. That is a finding by itself.'],
		{ service: 'shop/db', engine: 'clickhouse', unavailable: 'Health is not available for ClickHouse.', findings: [], slow: {}, texts: false },
		health({ engine: 'mongodb', slow: { why: 'Slow queries are not shown for MongoDB yet.' }, reading: { ...READING, running: [] } }),
		health({ engine: 'redis', slow: { state: 'on' }, reading: { connections: 2, max_connections: 100, memory_bytes: 2 ** 20, memory_max_bytes: 0, evicted_keys: 0, running: [], slow: [{ id: '4', command: 'KEYS', at: 1_800_000_000, max_ms: 14 }] } })
	);
	await open(page, server);
	const main = page.locator('main');
	await expect(main).toContainText('84 of 100');
	const again = page.getByRole('button', { name: 'Read again' });
	await again.click();
	await expect(page.getByTestId('unread')).toContainText('too busy to answer');
	await expect(main).not.toContainText('84 of 100');
	await sound(page, 'a database that did not answer');
	await again.click();
	await expect(main).toContainText('Health is not available for ClickHouse.');
	await again.click();
	await expect(main).toContainText('Slow queries are not shown for MongoDB yet.');
	await again.click();
	await expect(main.locator('code', { hasText: 'KEYS' }).filter({ visible: true })).toBeVisible();
	await expect(main).toContainText('no limit is set');
	await sound(page, 'the health of a Redis database');
});

// A proxy's error page is not ServerDock's answer: the work may go on.
for (const [what, answer] of [
	['no answer', null],
	["a proxy's 524", { status: 524, contentType: 'text/html', body: '<h1>A timeout occurred</h1>' }],
	["a proxy's 502", { status: 502, contentType: 'text/html', body: 'Bad gateway' }]
] as const) {
	test(`turning on with ${what} says that it may still be working`, async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await answers(page, 'databases.health', health({ slow: { state: 'off', can_turn_on: true } }));
		await page.route('**/api/v1/actions/databases.slow_queries_set', (route) => (answer ? route.fulfill(answer) : route.abort()));
		await open(page, server);
		await page.getByRole('button', { name: 'Turn on slow queries…' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Turn on' }).click();
		await expect(page.getByRole('alert')).toContainText('It may still be working');
	});
}

test('a database that does not answer can still have slow queries turned off', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await answers(page, 'databases.health', { ...health(), reading: undefined, read_at: undefined, unread: 'The database did not answer within 10 seconds.', slow: { can_turn_off: true } });
	await open(page, server);
	await expect(page.getByTestId('unread')).toContainText('did not answer');
	await expect(page.locator('main')).not.toContainText('84 of 100');
	await expect(page.getByRole('button', { name: 'Turn off slow queries…' })).toBeVisible();
	await sound(page, 'an unread database that runs with the module');
});

test('on a phone the tabs Data and Health under the name are targets of their own', async ({ page, server, admin }) => {
	await page.setViewportSize({ width: 390, height: 844 });
	await signIn(page, server, admin);
	const at = '2026-12-29T10:00:00.000Z';
	await answers(page, 'databases.list', { databases: [{ service: 'shop/db', engine: 'postgres', image: 'x', host: 'db', port: 5432, db_name: 'shop', user: 'shop', url: 'postgres://shop:***@db/shop', password_variable: 'PASSWORD', keep: 7, created_at: at }], engines: [] });
	await answers(page, 'backups.list', { service: 'shop/db', target: true, keep: 7, restores: [], backups: [] });
	await answers(page, 'loads.get', {});
	await page.goto(`${server.baseURL}/databases/shop/db`);
	for (const name of ['Data', 'Health']) {
		const box = (await page.getByRole('navigation', { name: 'Database pages' }).getByRole('link', { name, exact: true }).boundingBox())!;
		expect(Math.min(box.width, box.height), name).toBeGreaterThanOrEqual(44);
	}
});
