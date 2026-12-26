import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction } from './seed';
import type { TestServer } from './server';

// Plan 0047 C4: the data explorer's page. The actions are faked (no Docker here): what the page shows of an answer, and
// what it asks, is checked.
test.use({ storageState: { cookies: [], origins: [] } });

const PROMISE = "It cannot change your app's tables.";
const HTML = '<img src=x onerror="window.pwned=1"><b>bold</b>';
const table = (name: string, over: Record<string, unknown> = {}) => ({ schema: 'public', name, kind: 'table', estimate: 120, openable: true, ...over });
const TABLES = {
	engine: 'postgres',
	enabled: true,
	tables: [table('wide'), table('theirs', { kind: 'view', openable: false, reason: 'owner' }), table('far', { openable: false, reason: 'foreign' })]
};

const text = (value: string, cut = false, size = value.length) => ({ kind: 'text', text: value, size, ...(cut ? { cut } : {}) });

/** A page of 50 rows by 100 columns; the first row holds one value of each sort. */
function rows(offset: number) {
	const columns = Array.from({ length: 100 }, (_, i) => ({ name: `c${i}`, type: 'text', key: i === 0 }));
	const all = Array.from({ length: 50 }, (_, r) => columns.map((_, c) => (c === 0 ? text(String(offset + r + 1)) : text(`value ${r}.${c}`))));
	const first = all[0] as (Record<string, unknown> | null)[];
	first[1] = null;
	first[2] = text('');
	first[3] = text(HTML);
	first[4] = text('9223372036854775807');
	first[5] = text('مرحبا 123');
	first[6] = text('x'.repeat(1024), true, 5000);
	first[7] = { kind: 'binary', text: '00ff10', size: 3 };
	first[8] = { kind: 'large', text: '', size: 3 * 1024 * 1024 };
	return { columns, columns_left: 30, rows: all, offset, estimate: 120, more: offset < 100, no_primary_key: true, row_security: true };
}

const open = (page: Page, server: TestServer) => page.goto(`${server.baseURL}/databases/shop/db/data`);
const announced = (page: Page) => page.locator('main p.sr[role="status"]');

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

/** Answers an action by its input, and keeps what was sent. `refuse` numbers the calls answered "a fresh code". */
async function answers(page: Page, name: string, data: (input: Record<string, never>) => unknown, refuse: number[] = []) {
	const sent: Record<string, unknown>[] = [];
	await page.route(`**/api/v1/actions/${name}`, (route) => {
		const input = route.request().postDataJSON();
		sent.push(input);
		if (refuse.includes(sent.length))
			return route.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'A fresh code is needed.' } }) });
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: data(input) }) });
	});
	return sent;
}

test('off: what turning it on adds, and an old account that could only be shut', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', { engine: 'postgres', enabled: false, old_account_kept: true, tables: [] });
	await open(page, server);
	await expect(page.getByRole('button', { name: 'Turn on the data explorer' })).toBeVisible();
	await expect(page.locator('main')).toContainText('serverdock_reader');
	await expect(page.locator('main')).toContainText(PROMISE);
	await expect(page.getByTestId('old-account')).toHaveText(
		'The old read-only account was not removed, because it owns something or has rights in a database that takes no connections. It cannot sign in. Turning the explorer on names what it owns.'
	);
	await expect(page.getByRole('button', { name: 'Turn off and remove the account' })).toBeVisible();
	await sound(page, 'the explorer while off');
});

test('rows: every sort of value as text, the limits said, the table by keyboard', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', TABLES);
	const sent = await answers(page, 'explorer.rows', (input) => rows(input.offset));
	await open(page, server);
	// What is not opened has no control, and says why.
	await expect(page.getByRole('button', { name: 'theirs' })).toHaveCount(0);
	await expect(page.locator('li', { hasText: 'theirs' })).toContainText('a database role that is not a superuser');
	await expect(page.locator('li', { hasText: 'far' })).toContainText('it reads from another server');
	await expect(page.locator('main')).toContainText('Opening a view runs its query.');
	expect(sent).toHaveLength(0);

	await page.getByRole('button', { name: 'public.wide' }).click();
	const region = page.getByRole('region', { name: 'Table public.wide' });
	await expect(region.locator('tbody th, tbody td')).toHaveCount(5000);
	await expect(region.locator('caption')).toBeFocused();
	await expect(announced(page)).toHaveText('Rows 1 to 50');
	const cell = (i: number) => region.locator('tbody tr').first().locator('th, td').nth(i);
	await expect(cell(1)).toHaveText('no value (NULL)');
	await expect(cell(2)).toHaveText('empty text');
	await expect(cell(3)).toHaveText(HTML);
	await expect(cell(3).locator('img, b')).toHaveCount(0);
	expect(await page.evaluate(() => (window as { pwned?: number }).pwned)).toBeUndefined();
	await expect(cell(4)).toHaveText('9223372036854775807');
	await expect(cell(5).locator('bdi')).toHaveAttribute('dir', 'auto');
	await expect(cell(6)).toContainText('(cut, 4.9 KB in all)');
	await expect(cell(7)).toHaveText('binary, 3 bytes: 00ff10');
	await expect(cell(8)).toHaveText('too large to show (3.0 MB)');
	// One long value has a box of its own, reached by the keyboard: its row stays low, and the header stays on top.
	const box = cell(6).getByRole('group', { name: 'Long value' });
	await expect(box).toHaveAttribute('tabindex', '0');
	expect((await region.locator('tbody tr').first().boundingBox())!.height).toBeLessThan(260);
	const header = region.locator('thead th').first();
	// The key column stays at the left, except where large text leaves it too little room.
	const left = () => region.locator('tbody th').first().evaluate((e) => getComputedStyle(e).left);
	expect(await left()).toBe('0px');
	const narrow = page.viewportSize()!.width <= 320;
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await expect.poll(left).toBe(narrow ? 'auto' : '0px');
	if (process.env.SHOTS) {
		await box.scrollIntoViewIfNeeded();
		await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-200.png` });
	}
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await expect.poll(left).toBe('0px');
	const before = (await header.boundingBox())!.y;
	await region.evaluate((e) => (e.scrollTop = 600));
	await expect.poll(async () => Math.abs((await header.boundingBox())!.y - (await region.boundingBox())!.y)).toBeLessThan(before);
	if (process.env.SHOTS) {
		await region.evaluate((e) => ((e.scrollTop = 0), (e.scrollLeft = 0)));
		await box.scrollIntoViewIfNeeded();
		await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-long.png` });
		await region.evaluate((e) => (e.scrollTop = 400));
		await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-scrolled.png` });
		await region.evaluate((e) => (e.scrollTop = 0));
	}
	for (const said of ['30 more columns are not shown', 'There is no primary key', 'hidden by the database', 'More rows exist.'])
		await expect(page.locator('main')).toContainText(said);
	await sound(page, '50 rows of 100 columns');

	// The box scrolls, the page does not.
	await region.focus();
	await expect(region).toBeFocused();
	for (let i = 0; i < 5; i++) await page.keyboard.press('ArrowRight');
	await expect.poll(() => region.evaluate((e) => e.scrollLeft)).toBeGreaterThan(0);

	await page.getByRole('button', { name: 'Next rows' }).click();
	await expect(announced(page)).toHaveText('Rows 51 to 100');
	expect(sent.at(-1)).toMatchObject({ schema: 'public', table: 'wide', offset: 50 });
});

test('a fresh code asked again keeps the place', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', TABLES);
	const sent = await answers(page, 'explorer.rows', (input) => rows(input.offset), [2, 3]);
	await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ contentType: 'application/json', body: '{}' }));
	await open(page, server);
	await page.getByRole('button', { name: 'public.wide' }).click();
	const region = page.getByRole('region', { name: 'Table public.wide' });
	await expect(region.locator('caption')).toContainText('Rows 1 to 50');

	const dialog = page.getByRole('dialog', { name: 'Confirm it is you' });
	await page.getByRole('button', { name: 'Next rows' }).click();
	await expect(dialog).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(announced(page)).toHaveText('Cancelled. Nothing was done.');
	await expect(region.locator('caption')).toContainText('Rows 1 to 50');
	await expect(page.getByRole('button', { name: 'Next rows' })).toBeFocused();

	await page.getByRole('button', { name: 'Next rows' }).click();
	await expect(dialog).toContainText('to show rows of public.wide in shop/db');
	await dialog.getByLabel('Code from your authenticator').fill('123456');
	await dialog.getByRole('button', { name: 'Show rows' }).click();
	await expect(region.locator('caption')).toContainText('Rows 51 to 100');
	expect(sent.map((s) => s.offset)).toEqual([0, 50, 50, 50]);
});

test('turning off says what is removed, and the code asked for says what it is for', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', TABLES);
	const sent = await answers(page, 'explorer.disable', () => ({ service: 'shop/db', enabled: false }), [1, 2]);
	await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ contentType: 'application/json', body: '{}' }));
	await open(page, server);
	const off = page.getByRole('button', { name: 'Turn off and remove the account' });
	const question = page.getByRole('dialog', { name: 'Turn off the data explorer of shop/db?' });

	await off.click();
	await expect(question).toContainText('The account serverdock_reader is removed from this database. Your tables and data stay.');
	await expect(question).toContainText('If somebody gave that account something of its own, it is not removed: it can no longer sign in and keeps it.');
	await expect(question.getByRole('button', { name: 'Cancel' })).toBeFocused();
	await sound(page, 'the question before turning off');
	await question.getByRole('button', { name: 'Cancel' }).click();
	await expect(off).toBeFocused();
	expect(sent).toHaveLength(0);

	await off.click();
	await question.getByRole('button', { name: 'Turn off and remove the account' }).click();
	const code = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(code).toContainText('to turn off the data explorer of shop/db and remove its account');
	await code.getByLabel('Code from your authenticator').fill('123456');
	await page.keyboard.press('Escape');
	await expect(announced(page)).toHaveText('Cancelled. Nothing was done.');
	await expect(off).toBeFocused();

	await off.click();
	await question.getByRole('button', { name: 'Turn off and remove the account' }).click();
	await code.getByLabel('Code from your authenticator').fill('123456');
	await code.getByRole('button', { name: 'Turn off', exact: true }).click();
	await expect.poll(() => sent.length).toBe(3);
});

test('a read that fails and one that takes long are said where they were asked', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', TABLES);
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	let calls = 0;
	await page.route('**/api/v1/actions/explorer.rows', async (r) => {
		if (++calls === 1) return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: rows(0) }) });
		await held;
		await r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'busy, try again' } }) });
	});
	await open(page, server);
	await page.getByRole('button', { name: 'public.wide' }).click();
	const next = page.getByRole('button', { name: 'Next rows' });
	await next.click();
	const waiting = page.locator('main p.word', { hasText: 'Reading rows…' });
	await expect(waiting).toBeInViewport();
	await expect(next).toBeFocused();
	release();
	await expect(page.locator('main p.banner', { hasText: 'busy, try again' })).toBeInViewport();
	await expect(waiting).toHaveCount(0);
	await expect(next).toBeFocused();
});

test('nothing else is asked while the explorer is turned off', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', TABLES);
	let release = () => {};
	const held = new Promise<void>((r) => (release = r));
	await page.route('**/api/v1/actions/explorer.disable', async (r) => {
		await held;
		await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { service: 'shop/db', enabled: false } }) });
	});
	await open(page, server);
	await page.getByRole('button', { name: 'Turn off and remove the account' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Turn off and remove the account' }).click();
	await expect(page.getByRole('button', { name: 'public.wide' })).toHaveAttribute('aria-disabled', 'true');
	await expect(page.locator('main')).toContainText('Turning it off…');
	release();
	await expect(page.getByRole('button', { name: 'public.wide' })).not.toHaveAttribute('aria-disabled', 'true');
});

test('redis: database 0 only, keys left out are said, a key is not put into the address', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'explorer.tables', { engine: 'redis', enabled: true, tables: [] });
	const keys = await answers(page, 'explorer.keys', () => ({
		note: 'database 0 only',
		cursor: '17',
		cut_short: true,
		keys: [
			{ id: 'c2Vzc2lvbg==', name: 'session', type: 'hash', ttl_ms: -1 },
			{ id: null, name: 'very-long', type: '', ttl_ms: -1 }
		]
	}));
	const one = await answers(page, 'explorer.key', () => ({
		value: { type: 'hash', ttl_ms: 90_000, bytes: 2048, count: 80, items: [{ name: text('user'), value: text(HTML) }] }
	}));
	await open(page, server);
	await expect(page.locator('main')).toContainText('Database 0 only');
	await page.getByLabel('Pattern (empty: every key)').fill('s*');
	await page.getByRole('button', { name: 'Show keys' }).click();
	await expect(page.locator('main')).toContainText('Some keys of this step were left out');
	await expect(page.locator('li', { hasText: 'very-long' })).toContainText('too long to open');
	await expect(page.getByRole('button', { name: 'Look for more keys' })).toBeVisible();
	await page.getByRole('button', { name: 'session' }).click();
	const region = page.getByRole('region', { name: 'Elements of the key' });
	await expect(region).toContainText(HTML);
	await expect(page.locator('main')).toContainText('The first 1 of 80 elements.');
	expect(keys[0]).toMatchObject({ pattern: 's*' });
	expect(one[0]).toMatchObject({ key: 'c2Vzc2lvbg==' });
	expect(page.url()).toBe(`${server.baseURL}/databases/shop/db/data`);
	await sound(page, 'a Redis key');
});
