import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction } from './seed';

// Plan 0038 G: what the database page says about the newest restore test, the button that queues one, and the
// interval in the schedule form. The test itself is covered by the Go tests, on real Docker.
test.use({ storageState: { cookies: [], origins: [] } });

const noHorizontalScroll = async (page: Page) => {
	const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
	expect(over).toBeLessThanOrEqual(0);
};

const daysAgo = (n: number) => new Date(Date.now() - n * 86_400_000 - 60_000).toISOString();

const list = async (page: Page, more: Record<string, unknown>) => {
	await page.unroute('**/api/v1/actions/backups.list');
	await mockAction(page, 'backups.list', {
		service: 'shop/db', engine: 'postgres', target: true, schedule: '0 3 * * *', timezone: 'UTC', keep: 7, restore_test_days: 7, next_run: '2026-12-23T03:00:00.000Z',
		backups: [{ id: 1, kind: 'scheduled', state: 'verified', dump_bytes: 1200, stored_bytes: 2_500_000, started_at: daysAgo(3), finished_at: daysAgo(3) }], restores: [], ...more
	});
};

test.beforeEach(async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
});

test('never tested, tested, failed and running are each said in words; axe', async ({ page, server }) => {
	const backups = page.getByRole('region', { name: 'Backups', exact: true });
	const started_at = daysAgo(3), finished_at = daysAgo(3);
	for (const [more, words] of [
		[{}, 'Restore never tested.'],
		[{ restore_test: { id: 1, backup: 1, state: 'passed', detail: '42 tables', started_at, finished_at } }, /^Restore test passed 3 days ago \(.* UTC\): 42 tables$/],
		[{ restore_test: { id: 2, backup: 1, state: 'failed', detail: 'not enough free disk space: the test needs 3072 MB and 900 MB are free', started_at, finished_at } }, /^Restore test failed 3 days ago \(.* UTC\): not enough free disk space/],
		[{ restore_test: { id: 3, backup: 1, state: 'running', started_at } }, /^Restore test running since .* UTC\.$/]
	] as [Record<string, unknown>, string | RegExp][]) {
		await list(page, more);
		await page.goto(`${server.baseURL}/databases/shop/db`);
		await expect(backups.getByText(words)).toBeVisible();
		await expectNoAxeViolations(page, `restore test, ${words}`);
		await noHorizontalScroll(page);
	}
});

test('Test a restore now queues one by keyboard; a refusal is focused', async ({ page, server }) => {
	await list(page, {});
	const sent: unknown[] = [];
	let refuse = false;
	await page.route('**/api/v1/actions/backups.test_restore', async (route) => {
		sent.push(route.request().postDataJSON());
		await route.fulfill(refuse
			? { status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'a restore test of shop/db is already queued or running' } }) }
			: { status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'written', data: { service: 'shop/db', job: 9, status: 'queued' } }) });
	});
	await page.goto(`${server.baseURL}/databases/shop/db`);
	const button = page.getByRole('button', { name: 'Test a restore now' });
	await button.focus();
	await page.keyboard.press('Enter');
	await expect(page.getByRole('status')).toContainText('Restore test queued (job 9). The live database is not touched');
	await expect(button).toBeFocused();
	expect(sent).toEqual([{ service: 'shop/db' }]);
	refuse = true;
	await page.keyboard.press('Enter');
	await expect(page.getByRole('alert')).toContainText('already queued or running');
	await expect(page.getByRole('alert')).toBeFocused();
	await expectNoAxeViolations(page, 'restore test refused');
});

test('the days between tests are saved with the schedule; a bad number is tied to its field', async ({ page, server }) => {
	await list(page, {});
	const sent: { restore_test_days?: number }[] = [];
	await page.route('**/api/v1/actions/backups.schedule_set', async (route) => {
		sent.push(route.request().postDataJSON());
		await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'written', data: { schedule: '0 3 * * *', next_run: '2026-12-23T03:00:00.000Z' } }) });
	});
	await page.goto(`${server.baseURL}/databases/shop/db`);
	const days = page.getByLabel('Days between restore tests');
	await expect(days).toHaveValue('7');
	await days.fill('91');
	await page.getByRole('button', { name: 'Save schedule' }).click();
	await expect(page.getByRole('alert')).toBeFocused();
	await expect(days).toHaveAttribute('aria-invalid', 'true');
	await expect(days).toHaveAccessibleDescription(/A whole number from 0 \(off\) to 90\./);
	await expectNoAxeViolations(page, 'restore test days, error');
	await noHorizontalScroll(page);
	expect(sent).toHaveLength(0);
	await page.getByRole('alert').getByRole('link', { name: /Days between restore tests/ }).click();
	await expect(days).toBeFocused();
	await days.fill('0');
	await page.getByRole('button', { name: 'Save schedule' }).click();
	await expect.poll(() => sent.at(-1)?.restore_test_days).toBe(0);
});

// Plan 0067: only a backup that gave up on a locked table has the Guide link beside it.
test('a backup that waited for a locked table says which and links the guide; axe', async ({ page, server }) => {
	const failed = (id: number, error: string) => ({ id, kind: 'scheduled', state: 'failed', error, started_at: daysAgo(id), finished_at: daysAgo(id) });
	await list(page, {
		backups: [
			failed(2, 'the backup failed: the dump waited 30 minutes for a locked table and gave up. Table "orders" (schema "public") is locked, and 2 more.'),
			failed(3, 'the backup failed: the dump command failed (exit 1): connection lost')
		]
	});
	await page.goto(`${server.baseURL}/databases/shop/db`);
	const backups = page.getByRole('region', { name: 'Backups', exact: true });
	// The table and its phone form are both in the page; one of them shows.
	await expect(backups.getByText('Table "orders" (schema "public") is locked').filter({ visible: true })).toHaveCount(1);
	const link = backups.getByRole('link', { name: 'Guide to a backup that waits for a locked table (opens in a new tab)' }).filter({ visible: true });
	await expect(link).toHaveCount(1);
	await expect(link).toHaveAttribute('href', /guides\/databases\/#when-a-backup-waits-for-a-locked-table$/);
	await expectNoAxeViolations(page, 'a locked backup');
	await noHorizontalScroll(page);
});
