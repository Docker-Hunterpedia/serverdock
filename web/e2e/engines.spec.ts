import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockActionError } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0042, C5: MongoDB and ClickHouse in the form for a new database. What the server can
// run is mocked: it depends on the machine's CPU, kernel and memory.
test.use({ storageState: { cookies: [], origins: [] } });

const LICENCE = 'SSPL v1. Free for your own apps. Conditions apply only if you offer MongoDB itself to others as a service: https://www.mongodb.com/legal/licensing/server-side-public-license/faq';
const engines = [
	{ engine: 'mongodb', image: 'mongo:8.0.40', licence: LICENCE, memory_mb: 768, refused: 'MongoDB 8 does not start on Linux 7.0.5.' },
	{ engine: 'mongodb', version: '7.0', image: 'mongo:7.0.50', licence: LICENCE, memory_mb: 768, warnings: ['Supported until 31 August 2027.'] },
	{ engine: 'clickhouse', image: 'clickhouse/clickhouse-server:26.8.73-alpine', licence: 'Apache-2.0', memory_mb: 1024, warnings: ['Restore tests will probably not run here.'] }
];

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(page.viewportSize()!.width);
}
async function open(page: Page, server: TestServer, admin: Admin, path: string) {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}${path}`);
}
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();

test('what each engine needs is said; one that cannot run here is shown with why; the version is sent', async ({ page, server, admin }) => {
	await mockAction(page, 'databases.list', { databases: [], engines });
	await open(page, server, admin, '/databases/new');
	await expect(page.getByRole('radio', { name: 'MongoDB 8.0 (cannot run here)' })).toBeVisible();
	await expect(page.locator('main')).toContainText('MongoDB 8.0 cannot run here: MongoDB 8 does not start on Linux 7.0.5.');
	const sent: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith('/actions/databases.create') && sent.push(r.postDataJSON()));
	await page.getByLabel('Project', { exact: true }).fill('shop');
	await page.getByLabel('Name', { exact: true }).fill('db');

	// each radio says its own facts before it is chosen; a refused one says why, not what it would get
	const refused = page.getByRole('radio', { name: 'MongoDB 8.0 (cannot run here)' });
	await expect(refused).toHaveAccessibleDescription(/does not start on Linux 7\.0\.5/);
	await expect(refused).not.toHaveAccessibleDescription(/memory limit/);
	await expect(page.getByRole('radio', { name: 'MongoDB 7.0' })).toHaveAccessibleDescription(/memory limit of 768 MB.*Supported until 31 August 2027/);
	await expect(page.getByRole('radio', { name: 'ClickHouse 26.8' })).toHaveAccessibleDescription(/memory limit of 1024 MB.*Restore tests will probably not run here/);
	await expect(page.getByText('memory limit of 1024 MB')).toBeHidden();

	await page.getByRole('radio', { name: 'MongoDB 8.0 (cannot run here)' }).check();
	await page.getByRole('button', { name: 'Create database' }).click();
	await expect(alert(page)).toContainText('Nothing was created. MongoDB 8.0 cannot run here');
	await expect(alert(page)).toBeFocused();
	expect(sent).toHaveLength(0);

	const mongo7 = page.getByRole('radio', { name: 'MongoDB 7.0' });
	await mongo7.check();
	await expect(mongo7).toHaveAccessibleDescription(/memory limit of 768 MB.*Supported until 31 August 2027/);
	await expect(page.getByRole('link', { name: /licence questions/ })).toHaveAttribute('href', /mongodb\.com/);
	await expect(page.getByLabel('Database name (optional)')).toBeVisible();
	await sound(page, 'MongoDB chosen');

	await page.getByRole('radio', { name: 'ClickHouse 26.8' }).check();
	await expect(page.getByLabel('Database name (optional)')).toHaveCount(0);
	await expect(page.locator('main')).toContainText('named app');
	await expect(page.locator('main')).toContainText('Restore tests will probably not run here.');

	await mongo7.check();
	await mockActionError(page, 'databases.create', 409, 'conflict', 'there is not enough memory left on this server');
	await page.getByRole('button', { name: 'Create database' }).click();
	await expect(alert(page)).toContainText('not enough memory');
	expect(sent[0]).toMatchObject({ engine: 'mongodb', version: '7.0' });
});

test('the form fits 320 px with 200 % text', async ({ page, server, admin }) => {
	await mockAction(page, 'databases.list', { databases: [], engines });
	await open(page, server, admin, '/databases/new');
	await expect(page.getByRole('radio', { name: 'ClickHouse 26.8' })).toBeVisible();
	await page.setViewportSize({ width: 320, height: 800 });
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	for (const name of ['MongoDB 7.0', 'ClickHouse 26.8']) {
		await page.getByRole('radio', { name }).check();
		expect(await page.evaluate(() => document.documentElement.scrollWidth), name).toBeLessThanOrEqual(320);
	}
});

test('a server that cannot be asked offers the three it always has, and says so', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockActionError(page, 'databases.list', 503, 'unavailable', 'no answer');
	await open(page, server, admin, '/databases/new');
	await expect(page.locator('main')).toContainText('could not be asked');
	await expect(page.getByRole('group', { name: 'Engine' }).getByRole('radio')).toHaveCount(3);
});

test('the list and the page of a database say why it cannot start, and ClickHouse has two ports', async ({ page, server, admin }) => {
	const db = { service: 'shop/db', engine: 'clickhouse', image: 'x', host: 'db', port: 9000, db_name: 'app', user: 'app', password_variable: 'CLICKHOUSE_PASSWORD', url: 'clickhouse://app:<password>@db:9000/app', keep: 7, created_at: '2026-01-01T00:00:00Z' };
	await mockAction(page, 'databases.list', { databases: [{ ...db, problem: 'It does not start on this kernel.' }], engines: [] });
	await mockAction(page, 'backups.list', { service: 'shop/db', target: false, keep: 7, backups: [], restores: [] });
	await open(page, server, admin, '/databases');
	await expect(page.locator('main')).toContainText('It does not start on this kernel.');
	await sound(page, 'the list with a problem');
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await expect(page.getByRole('note').filter({ hasText: 'does not start' })).toBeVisible();
	await expect(page.locator('main')).toContainText('the HTTP interface is on port 8123');
	await expect(page.locator('main')).toContainText('clickhouse://app:<password>@db:9000/app');
	await sound(page, 'a ClickHouse database');
});
