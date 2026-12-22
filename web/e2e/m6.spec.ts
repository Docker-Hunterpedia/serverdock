import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction } from './seed';

// Plan 0008 (M6): Databases, one database's backups and restore, Settings › Backups and the Compose stack page.
// A server with no Docker is enough: creating a database and saving a target need none, and what the agent does
// with a backup is covered by the Go tests.
test.use({ storageState: { cookies: [], origins: [] } });

const noHorizontalScroll = async (page: Page) => {
	const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
	expect(over).toBeLessThanOrEqual(0);
};

test.describe('Databases', () => {
	test('empty state, field errors focus the alert, then a database is created; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/databases`);
		await expect(page.getByRole('heading', { name: 'Databases', level: 1 })).toBeVisible();
		await expect(page.getByText('No databases yet.')).toBeVisible();
		await expect(page.getByRole('link', { name: 'Read how databases and backups work (opens GitHub)' })).toBeVisible();
		await expectNoAxeViolations(page, 'databases, empty');
		await noHorizontalScroll(page);
		await expect(page.getByRole('button', { name: 'Create database' })).toHaveCount(0); // the form lives on /databases/new
		await page.getByRole('link', { name: 'New database' }).click();
		await expect(page).toHaveURL(/\/databases\/new$/);
		await expect(page.getByRole('heading', { name: 'New database', level: 1 })).toBeFocused();
		await expectNoAxeViolations(page, 'databases, new');

		await page.getByRole('button', { name: 'Create database' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '2 problems. Nothing was created.' })).toBeFocused();
		await expect(page.getByLabel('Project')).toHaveAttribute('aria-invalid', 'true');
		await expectNoAxeViolations(page, 'databases, errors');

		await page.getByLabel('Project').fill('shop');
		await page.getByLabel('Name', { exact: true }).fill('db');
		await page.getByRole('radio', { name: 'PostgreSQL' }).check();
		await page.getByRole('checkbox', { name: /Start it now/ }).uncheck();
		await page.getByRole('button', { name: 'Create database' }).click();
		await expect(page).toHaveURL(/\/databases\/shop\/db$/);
		await expect(page.getByRole('heading', { name: 'shop/db', level: 1 })).toBeVisible();
		await expect(page.getByRole('status')).toContainText('shop/db created.');
		await page.getByRole('link', { name: 'Databases', exact: true }).first().click();
		await expect(page.getByRole('link', { name: 'shop/db' }).filter({ visible: true }).first()).toBeVisible();
		await expectNoAxeViolations(page, 'databases, one');
		await page.getByRole('link', { name: 'shop/db' }).filter({ visible: true }).first().click();
		await expect(page.getByRole('heading', { name: 'shop/db', level: 1 })).toBeVisible();
		await expect(page.getByRole('status')).not.toContainText('created'); // shown once
		await expect(page.getByText('postgres://app:<password>@db:5432/app')).toBeVisible();
		await expect(page.getByText('No S3 target is saved, so backups cannot run.')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Back up now' })).toHaveAttribute('aria-disabled', 'true');
		await expectNoAxeViolations(page, 'database detail, no target');
		await noHorizontalScroll(page);
	});

	test('backups list with states as words, unknown sizes, and a restore that needs the typed name; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
		await mockAction(page, 'backups.list', {
			service: 'shop/db', engine: 'postgres', schedule: '30 3 * * *', timezone: 'UTC', keep: 7, next_run: '2026-12-11T03:30:00.000Z', target: true,
			backups: [
				{ id: 2, kind: 'scheduled', state: 'failed', error: 'the backup failed: the dump command failed (exit 1): connection refused', started_at: '2026-12-10T03:30:00.000Z' },
				{ id: 3, kind: 'manual', state: 'missing', dump_bytes: 1200, stored_bytes: 2_500_000, started_at: '2026-12-08T10:00:00.000Z' },
				{ id: 1, kind: 'manual', state: 'verified', dump_bytes: 1200, stored_bytes: 2_500_000, sha256: 'ab'.repeat(32), started_at: '2026-12-09T10:00:00.000Z', finished_at: '2026-12-09T10:00:05.000Z' }
			],
			restores: [],
			attention: 'restore_interrupted'
		});
		await page.goto(`${server.baseURL}/databases/shop/db`);
		await expect(page.getByText('A restore did not finish')).toBeVisible();
		const backups = page.getByRole('region', { name: 'Backups' });
		await expect(backups.getByText('Failed').filter({ visible: true }).first()).toBeVisible();
		await expect(backups.getByText('Gone from the bucket').filter({ visible: true }).first()).toBeVisible();
		await expect(backups.getByText('Verified').filter({ visible: true }).first()).toBeVisible();
		await expect(backups.getByText('unknown').filter({ visible: true }).first()).toBeVisible(); // the failed one has no size: never 0
		await expect(backups.getByText('2.4 MB').filter({ visible: true }).first()).toBeVisible();
		await expect(page.getByText('Next scheduled backup: ')).toBeVisible();
		await expectNoAxeViolations(page, 'database detail, backups');

		await backups.getByRole('button', { name: 'Restore backup 1' }).filter({ visible: true }).click();
		const dlg = page.getByRole('dialog', { name: 'Restore shop/db from backup 1?' });
		await expect(dlg).toBeVisible();
		const confirm = dlg.getByRole('button', { name: 'Restore shop/db' });
		await expect(confirm).toHaveAttribute('aria-disabled', 'true');
		await expectNoAxeViolations(page, 'restore dialog');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('status')).toContainText('Cancelled. Nothing was restored.');
	});
});

test.describe('Backup schedule presets, plan 0020 D5', () => {
	const mock = (page: Page, schedule: string | null) =>
		mockAction(page, 'backups.list', { service: 'shop/db', target: true, schedule, timezone: 'UTC', keep: 7, next_run: '2026-12-11T03:00:00.000Z', backups: [], restores: [] });

	test('a saved exact cron selects its preset; @daily selects Custom and shows the expression', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
		await mock(page, '0 3 * * *');
		await page.goto(`${server.baseURL}/databases/shop/db`);
		await expect(page.getByRole('radio', { name: 'Daily at 03:00' })).toBeChecked();
		await expect(page.getByLabel('Custom schedule (cron)')).toHaveCount(0);
		await expectNoAxeViolations(page, 'schedule presets');
		await page.unroute('**/api/v1/actions/backups.list');
		await mock(page, '@daily');
		await page.goto(`${server.baseURL}/databases/shop/db`);
		await expect(page.getByRole('radio', { name: 'Custom (cron)' })).toBeChecked();
		await expect(page.getByLabel('Custom schedule (cron)')).toHaveValue('@daily');
	});

	test('each preset saves its exact cron; a bad Custom shows a linked error', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
		await mock(page, null);
		const sent: { schedule: string }[] = [];
		await page.route('**/api/v1/actions/backups.schedule_set', async (route) => {
			sent.push(route.request().postDataJSON());
			await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { schedule: sent.at(-1)!.schedule, next_run: '2026-12-11T03:00:00.000Z' } }) });
		});
		await page.goto(`${server.baseURL}/databases/shop/db`);
		await expect(page.getByRole('radio', { name: 'Off' })).toBeChecked();
		for (const [label, cron] of [['Daily at 03:00', '0 3 * * *'], ['Every 6 hours', '0 */6 * * *'], ['Weekly on Sunday at 03:00', '0 3 * * 0'], ['Off', '']]) {
			await page.getByRole('radio', { name: label }).check();
			await page.getByRole('button', { name: 'Save schedule' }).click();
			await expect.poll(() => sent.at(-1)?.schedule).toBe(cron);
		}
		await page.getByRole('radio', { name: 'Custom (cron)' }).check();
		await page.getByLabel('Custom schedule (cron)').fill('nope');
		await page.getByRole('button', { name: 'Save schedule' }).click();
		await expect(page.getByRole('alert')).toBeFocused();
		await page.getByRole('alert').getByRole('link', { name: /Custom schedule/ }).click();
		await expect(page.getByLabel('Custom schedule (cron)')).toBeFocused();
		await expectNoAxeViolations(page, 'schedule presets, error');
	});
});

test.describe('Settings › Backups', () => {
	test('a target is saved, its secret is never shown again, and errors are listed; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/backups/storage`);
		await expect(page.getByRole('navigation', { name: 'Backups pages' }).getByRole('link', { name: /Storage/ })).toHaveAttribute('aria-current', 'page');
		await expect(page.getByRole('heading', { level: 1 })).toContainText('Storage');
		await expectNoAxeViolations(page, 'settings backups, empty');
		await page.getByLabel('Endpoint').fill('http://minio.lan:9000');
		await page.getByRole('button', { name: 'Save' }).click();
		await expect(page.getByRole('alert').filter({ hasText: /problems?\. Nothing was saved\./ })).toBeFocused();
		await expect(page.getByLabel('Endpoint')).toHaveAccessibleDescription(/Use https, or tick Allow plain http/);
		await expectNoAxeViolations(page, 'settings backups, errors');

		await page.getByLabel('Endpoint').fill('https://s3.eu-central-1.amazonaws.com');
		await page.getByLabel('Region').fill('eu-central-1');
		await page.getByLabel('Bucket').fill('backups-web1');
		await page.getByLabel('Access key').fill('AKIDEXAMPLE');
		await page.getByLabel('Secret key').fill('e2e-secret-key-sentinel');
		await page.getByRole('button', { name: 'Save' }).click();
		await expect(page.getByRole('status')).toContainText('Saved.');
		await page.reload();
		await expect(page.getByLabel('Secret key')).toHaveValue('');
		await expect(page.getByLabel('Secret key')).toHaveAccessibleDescription(/A secret key is saved and never shown/);
		expect(await page.content()).not.toContain('e2e-secret-key-sentinel');
		await noHorizontalScroll(page);
	});
});

test.describe('Compose stack', () => {
	test('a refused file lists every problem; a good one shows the plan; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await page.getByRole('link', { name: 'New service' }).first().click();
		await page.getByRole('navigation', { name: 'What to add' }).getByRole('link', { name: 'Docker Compose' }).click();
		await expect(page.getByRole('heading', { name: 'Deploy a Compose stack', level: 1 })).toBeVisible();
		await expectNoAxeViolations(page, 'compose, empty');

		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill('services:\n  web:\n    image: nginx:1.27\n    privileged: true\n    network_mode: host\n');
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Refused' })).toBeFocused();
		await expect(page.getByText('privileged containers can take over the host')).toBeVisible();
		await expect(page.getByText(/cannot use the host's network/)).toBeVisible();
		await expectNoAxeViolations(page, 'compose, refused');

		await page.getByLabel('Compose file').fill('services:\n  web:\n    image: nginx:1.27\n    ports: ["8090:80"]\n    environment: {TOKEN: "${TOKEN}"}\n');
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name', { exact: true }).fill('TOKEN');
		await page.getByLabel('Value').fill('a-secret-value-123');
		await page.getByRole('checkbox', { name: 'Secret' }).check();
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expect(page.getByText('TOKEN (secret)')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Deploy the stack' })).toBeVisible();
		await expectNoAxeViolations(page, 'compose, ready');
		await noHorizontalScroll(page);
	});
});
