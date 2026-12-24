import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockActionError } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0042, E: the connection pooler on a Postgres database's page. The pooler itself needs Docker, so its actions are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const LONG = 'a-service-with-a-very-long-name-that-has-no-break';
const off = { service: 'shop/db', present: false, direct_url: 'postgres://app:<password>@db:5432/app', update_available: false, applied: false, direct_holders: [LONG], pooled_holders: [] };
const on = { ...off, present: true, pooler: 'shop/db-pool', mode: 'transaction', max_clients: 200, pool_size: 10, pooled_url: 'postgres://app:<password>@db-pool:5432/app', password_state: 'old', applied: true, direct_holders: [], pooled_holders: ['web', LONG] };
const runtime = (state: string) => ({ service: 'shop/db-pool', sampled_at: '2026-01-01T00:00:00Z', containers: [{ role: 'live', state }] });

async function open(page: Page, server: TestServer, admin: Admin) {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings`);
	await page.waitForLoadState('networkidle');
	await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
	await page.goto(`${server.baseURL}/databases/shop/db`);
}
const card = (page: Page) => page.getByTestId('pooler');
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(page.viewportSize()!.width);
}

test('off: it is added with its settings, and nothing is claimed before the deploy', async ({ page, server, admin }) => {
	await mockAction(page, 'databases.pooler_get', off);
	await open(page, server, admin);
	await expect(card(page)).toContainText('Off.');
	await expect(card(page)).toContainText(`Using the direct address: ${LONG}`);
	const sent: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith('/actions/databases.pooler_set') && sent.push(r.postDataJSON()));
	await page.getByLabel('Client connections').fill('5');
	await page.getByRole('button', { name: 'Add pooler' }).click();
	await expect(alert(page)).toContainText('The pooler was not changed.');
	await expect(alert(page)).toBeFocused();
	expect(sent).toHaveLength(0);
	await page.getByLabel('Client connections').fill('300');
	await page.getByLabel('Pool mode').selectOption('session');
	await mockAction(page, 'databases.pooler_set', { pooler: on, job: 7, notice: 'Saved, and the pooler’s deploy is queued.' });
	await page.getByRole('button', { name: 'Add pooler' }).click();
	await expect(status(page)).toContainText('deploy is queued. (job 7)');
	await expect(status(page)).toBeFocused();
	expect(sent[0]).toMatchObject({ service: 'shop/db', mode: 'session', max_clients: 300, pool_size: 10 });
	await sound(page, 'no pooler');
});

test('on: state from what runs, the old password, both addresses, and removing names who loses the connection', async ({ page, server, admin }) => {
	await mockAction(page, 'databases.pooler_get', on);
	await mockAction(page, 'services.runtime', runtime('restarting'));
	await open(page, server, admin);
	await expect(card(page)).toContainText('Not running (the container is restarting)');
	await expect(card(page)).toContainText('the old password still signs in through it');
	await expect(card(page)).toContainText('@db-pool:5432/app');
	await expect(card(page)).toContainText('@db:5432/app');
	await sound(page, 'a pooler with an old password');

	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 320, height: 800 });
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	expect(await page.evaluate(() => document.documentElement.scrollWidth), '320 px with 200 % text').toBeLessThanOrEqual(320);
	await page.getByRole('button', { name: 'Remove pooler' }).click();
	const dialog = page.getByRole('dialog', { name: 'Remove the pooler of shop/db?' });
	await expect(dialog).toContainText(`lose their database connection: web, ${LONG}`);
	expect(await dialog.evaluate((e) => e.scrollWidth - e.clientWidth), 'the dialog').toBeLessThanOrEqual(0);
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Nothing was removed.');
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await page.setViewportSize(size);

	await mockAction(page, 'databases.pooler_remove', { pooler: 'shop/db-pool', job: 9, pooled_holders: ['web'] });
	await page.getByRole('button', { name: 'Remove pooler' }).click();
	await dialog.getByRole('textbox').fill('shop/db');
	await dialog.getByRole('button', { name: 'Remove pooler' }).click();
	await expect(status(page)).toContainText('removal is queued (job 9)');
	await expect(status(page)).toContainText('These services still hold its address: web.');
	await expect(status(page)).toBeFocused();
});

test('an answer without the list of apps claims nothing about them', async ({ page, server, admin }) => {
	const { pooled_holders: _, ...unknown } = on;
	await mockAction(page, 'databases.pooler_get', unknown);
	await mockAction(page, 'services.runtime', runtime('running'));
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Remove pooler' }).click();
	const dialog = page.getByRole('dialog', { name: 'Remove the pooler of shop/db?' });
	await expect(dialog).toContainText('could not be checked');
	await expect(dialog).not.toContainText('No service of this project');
});

test('a refused update keeps what was typed', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockAction(page, 'databases.pooler_get', on);
	await mockAction(page, 'services.runtime', runtime('running'));
	await open(page, server, admin);
	await mockActionError(page, 'databases.pooler_set', 409, 'conflict', 'The database does not accept this password yet.');
	await page.getByLabel('Client connections').fill('500');
	await page.getByLabel('Pool mode').selectOption('session');
	await page.getByRole('button', { name: 'Update pooler' }).click();
	await expect(alert(page)).toContainText('does not accept this password yet');
	await expect(page.getByLabel('Client connections')).toHaveValue('500');
	await expect(page.getByLabel('Pool mode')).toHaveValue('session');
});

test('a refusal is shown whole; a pooler that cannot be read is unknown, never off', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockAction(page, 'databases.pooler_get', off);
	await open(page, server, admin);
	await mockActionError(page, 'databases.pooler_set', 409, 'conflict', 'The database does not accept this password yet.');
	await page.getByLabel('Client connections').fill('500');
	await page.getByLabel('Pool mode').selectOption('session');
	await page.getByRole('button', { name: 'Add pooler' }).click();
	await expect(alert(page)).toContainText('The database does not accept this password yet.');
	await page.unroute('**/api/v1/actions/databases.pooler_get');
	await mockActionError(page, 'databases.pooler_get', 503, 'unavailable', 'no answer');
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(card(page)).toContainText('Unknown');
	await expect(card(page)).not.toContainText('Off.');
});
