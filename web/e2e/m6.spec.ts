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
		await expect(page.getByLabel('Project', { exact: true })).toHaveAttribute('aria-invalid', 'true');
		await expectNoAxeViolations(page, 'databases, errors');

		await page.getByLabel('Project', { exact: true }).fill('shop');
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
		await expect(page.getByText('No backup target is saved, so backups cannot run.')).toBeVisible();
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
		await expect(backups.getByText('Gone from the target').filter({ visible: true }).first()).toBeVisible();
		await expect(backups.getByText('Verified').filter({ visible: true }).first()).toBeVisible();
		await expect(backups.getByText('unknown').filter({ visible: true }).first()).toBeVisible(); // the failed one has no size: never 0
		await expect(backups.getByText('2.4 MB').filter({ visible: true }).first()).toBeVisible();
		await expect(page.getByText('Next scheduled backup: ')).toBeVisible();
		await expectNoAxeViolations(page, 'database detail, backups');

		await backups.getByRole('button', { name: 'Restore backup 1' }).filter({ visible: true }).click();
		const dlg = page.getByRole('dialog', { name: 'Restore shop/db from backup 1?' });
		await expect(dlg).toContainText('Restore only backups you trust.'); // Postgres: loaded with all rights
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

	test('what is changed while a save finishes stays: the reload after it does not put the old value back', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
		await mock(page, null);
		await page.route('**/api/v1/actions/backups.schedule_set', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { schedule: '', next_run: null } }) }));
		await page.goto(`${server.baseURL}/databases/shop/db`);
		await expect(page.getByRole('radio', { name: 'Off' })).toBeChecked();
		// the lists after the save wait until something else was chosen
		let go = () => {};
		const held = new Promise<void>((r) => (go = r));
		let asked = 0;
		await page.route('**/api/v1/actions/databases.list', async (route) => {
			asked++;
			await held;
			await route.fallback();
		});
		await page.getByRole('button', { name: 'Save schedule' }).click();
		await expect.poll(() => asked).toBe(1);
		await page.getByRole('radio', { name: 'Custom (cron)' }).check();
		await page.getByLabel('Custom schedule (cron)').fill('30 3 * * *');
		const lists = page.waitForResponse('**/api/v1/actions/databases.list');
		go();
		await lists;
		await expect(page.getByText('Saved. Scheduled backups are off.')).toBeVisible();
		await expect(page.getByRole('status').filter({ hasText: 'What you changed while it was saving is not saved yet.' })).toBeVisible();
		await expect(page.getByLabel('Custom schedule (cron)')).toHaveValue('30 3 * * *');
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
	test('Storage is a page of Backups; the targets are in storage.spec; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/backups/storage`);
		await expect(page.getByRole('navigation', { name: 'Backups pages' }).getByRole('link', { name: /Storage/ })).toHaveAttribute('aria-current', 'page');
		await expect(page.getByRole('heading', { level: 1 })).toContainText('Storage');
		await expectNoAxeViolations(page, 'settings backups, empty');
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

	test('a second apply shows every change and asks about conflicts before it does anything; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const file = 'services:\n  web:\n    image: nginx:1.27\n    command: [nginx]\n    ports: ["8091:80", "9443:443", "53:53/udp"]\n    environment: {MODE: a}\n    labels: {a: b}\n';
		await callAction(page, server, 'compose.deploy', { project: 'shop', file });
		await callAction(page, server, 'services.set_command', { service: 'shop/web', command: ['panel'] });
		await page.goto(`${server.baseURL}/compose`);
		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill(file.replace('[nginx]', '[nginx, -g]').replace('MODE: a', 'MODE: b'));
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expect(page.getByRole('status')).toContainText('1 choice to make');
		await expect(page.getByText(/variable MODE/)).toBeVisible();
		await expect(page.getByRole('heading', { name: 'Ports that are not opened' })).toBeVisible();
		await expect(page.getByText('services.web.labels')).toBeVisible();
		await expect(page.getByLabel('Web port of shop/web')).toHaveValue('80');
		// What the file changes, before compose.deploy.
		await page.getByText('What changes in the Compose file', { exact: true }).click();
		await expect(page.getByTestId('compose-diff')).toContainText('web: changed.');
		await expect(page.getByTestId('compose-diff')).toContainText('Command');
		await expect(page.getByTestId('compose-diff')).toContainText('Variable MODE');
		await expectNoAxeViolations(page, 'compose, changes and a conflict');
		await noHorizontalScroll(page);

		// Without an answer nothing is sent.
		await page.getByRole('button', { name: 'Deploy the stack' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'Choose what to keep for web' })).toBeVisible();
		await expect(page.getByRole('radio', { name: "Keep the app's" })).toBeFocused();

		await page.getByRole('radio', { name: "Use the file's" }).check();
		await page.getByRole('checkbox', { name: /Queue a deploy/ }).uncheck();
		await page.getByRole('button', { name: 'Deploy the stack' }).click();
		await expect(page).toHaveURL(/\/services$/);
		const got = await callAction<{ command: string[] }>(page, server, 'services.get', { service: 'shop/web' });
		expect(got.command).toEqual(['nginx', '-g']);
	});

	test('a variable left out keeps the value and says so; a chosen web port does not stick to another file', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const file = 'services:\n  app:\n    image: nginx:1.27\n    ports: ["8092:80", "9444:443"]\n    environment: [MODE]\n';
		await callAction(page, server, 'compose.deploy', { project: 'shop', file, variables: [{ name: 'MODE', value: 'fast', secret: false }] });
		await page.goto(`${server.baseURL}/compose`);
		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill(file);
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('radio', { name: "Keep the app's" })).toBeChecked();
		await expect(page.getByRole('radio', { name: 'Leave it empty' })).not.toBeChecked();
		await expect(page.getByText('no value was given; the app keeps its own')).toBeVisible();
		await expectNoAxeViolations(page, 'compose, a variable left out');
		await noHorizontalScroll(page);
		await page.getByLabel('Web port of shop/app').selectOption('443');
		await expect(page.getByLabel('Web port of shop/app')).toHaveValue('443');
		// Choosing checks nothing by itself; the result says that it is stale.
		await expect(page.getByText('changed since this check').first()).toBeVisible();
		await page.getByLabel('Compose file').fill(file.replace('  app:', '  site:').replace('8092', '8093').replace('9444', '9445'));
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expect(page.getByLabel('Web port of shop/site')).toHaveValue('80');
	});

	test('an env file is pasted, never read: the page asks for its lines and keeps them out of the audit; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const file = 'services:\n  web:\n    image: nginx:1.27\n    env_file: .env\n';
		await page.goto(`${server.baseURL}/compose`);
		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill(file);
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Refused' })).toBeFocused();
		await expect(page.getByText(/paste its lines: web reads/)).toBeVisible();
		const lines = page.getByLabel('Paste the lines of .env (used by web)');
		await lines.fill('MODE=fast\nnot a line');
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'cannot be read' })).toBeVisible();
		await lines.fill('MODE=fast\nAPI_TOKEN=pasted-secret-value');
		await expect(page.getByRole('checkbox', { name: 'API_TOKEN is secret' })).toBeChecked();
		await expect(page.getByRole('checkbox', { name: 'MODE is secret' })).not.toBeChecked();
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expect(page.getByText('API_TOKEN (secret)')).toBeVisible();
		await expectNoAxeViolations(page, 'compose, an env file pasted');
		await noHorizontalScroll(page);
		await page.getByRole('checkbox', { name: /Queue a deploy/ }).uncheck();
		await page.getByRole('button', { name: 'Deploy the stack' }).click();
		await expect(page).toHaveURL(/\/services$/);
		const got = await callAction<{ vars: { name: string; secret: boolean; value?: string }[] }>(page, server, 'services.env_get', { service: 'shop/web' });
		expect(got.vars.map((v) => [v.name, v.secret])).toEqual([['API_TOKEN', true], ['MODE', false]]);
	});

	test('an answer stays across a check only while it is about the same values', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const file = (command: string) => `services:\n  web:\n    image: nginx:1.27\n    command: [${command}]\n`;
		await callAction(page, server, 'compose.deploy', { project: 'shop', file: file('nginx') });
		await callAction(page, server, 'services.set_command', { service: 'shop/web', command: ['panel'] });
		await page.goto(`${server.baseURL}/compose`);
		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill(file('one'));
		await page.getByRole('button', { name: 'Check the file' }).click();
		const theirs = page.getByRole('radio', { name: "Use the file's" });
		await theirs.check();
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expect(theirs).toBeChecked();
		await page.getByLabel('Compose file').fill(file('two'));
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByText('in the file: ["two"]')).toBeVisible();
		await expect(theirs).not.toBeChecked();
	});

	test('pasted env files follow what the check lists: a path from a variable, a renamed line, a commented-out one', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const web = (line: string) => `services:\n  web:\n    image: nginx:1.27\n${line}`;
		const heading = (name: string) => page.getByRole('heading', { name });
		const checkFile = () => page.getByRole('button', { name: 'Check the file' }).click();
		await page.goto(`${server.baseURL}/compose`);
		await page.getByLabel('Stack name (project)').fill('shop');

		// The path comes from a variable and is cleaned: the file never holds the name the server gives it.
		await page.getByLabel('Compose file').fill(web('    env_file: ${F}\n'));
		await page.getByRole('button', { name: 'Add variable' }).click();
		await page.getByLabel('Name', { exact: true }).fill('F');
		await page.getByLabel('Value').fill('./conf/../prod.env');
		await checkFile();
		await page.getByLabel('Paste the lines of prod.env (used by web)').fill('MODE=fast');
		await checkFile();
		await expect(heading('Ready to deploy')).toBeFocused();
		await expect(page.getByText(/variables MODE/)).toBeVisible();

		// A renamed line: what was pasted for the old name is not sent and does not stand in the way.
		await page.getByLabel('Compose file').fill(web('    env_file: .env\n'));
		await checkFile();
		await page.getByLabel('Paste the lines of .env (used by web)').fill('OLD=1');
		await page.getByLabel('Compose file').fill(web('    env_file: .env.production\n'));
		await checkFile();
		await expect(page.getByText(/leave it out/)).toHaveCount(0);
		await page.getByLabel('Paste the lines of .env.production (used by web)').fill('NEW=2');
		await checkFile();
		await expect(heading('Ready to deploy')).toBeFocused();
		await expect(page.getByText(/variables NEW/)).toBeVisible();

		// A line commented out: the file's name is still in the text.
		await page.getByLabel('Compose file').fill(web('    # env_file: .env.production\n'));
		await checkFile();
		await expect(heading('Ready to deploy')).toBeFocused();
		await expect(page.getByLabel(/Paste the lines of/)).toHaveCount(0);
		await expect(page.getByText(/variables (MODE|OLD|NEW)/)).toHaveCount(0);
	});

	test('long names stay readable and fit; a stale result is said at the button; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/compose`);
		const service = 'a-rather-long-service-name-30c';
		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill(`services:\n  ${service}:\n    image: nginx:1.27\n    privileged: true\n`);
		await page.getByRole('button', { name: 'Check the file' }).click();
		const path = page.locator('code', { hasText: `services.${service}.privileged` });
		await expect(path).toBeVisible();
		// One letter per line was what a path looked like in a grid's first column.
		expect((await path.boundingBox())!.width).toBeGreaterThan(100);
		await noHorizontalScroll(page);

		const long = 'A_VERY_LONG_VARIABLE_NAME_THAT_HAS_NO_PLACE_TO_BREAK_ANYWHERE';
		await page.getByLabel('Compose file').fill(`services:\n  ${service}:\n    image: nginx:1.27\n    environment: {${long}: a}\n`);
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expectNoAxeViolations(page, 'compose, long names');
		await noHorizontalScroll(page);

		await page.getByLabel('Stack name (project)').fill('shop2');
		// The button says it is disabled, and a person can still press it: then it says why.
		await page.getByRole('button', { name: 'Deploy the stack' }).press('Enter');
		await expect(page.getByRole('alert').filter({ hasText: 'changed since this check' })).toBeVisible();
	});

	test('a folder of the project becomes a volume only after the person says it holds only data; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/compose`);
		await page.getByLabel('Stack name (project)').fill('shop');
		await page.getByLabel('Compose file').fill('services:\n  web:\n    image: nginx:1.27\n    volumes: ["./data:/data"]\n');
		await page.getByRole('button', { name: 'Check the file' }).click();
		await expect(page.getByRole('heading', { name: 'Ready to deploy' })).toBeFocused();
		await expect(page.getByText('with nothing from your folder')).toBeVisible();
		await expect(page.getByRole('link', { name: /copy your folder's data/ })).toHaveAttribute('href', /\/docs\/guides\/first-deploy\/#put-your-folders-data-into-the-new-volume$/);
		const only = page.getByRole('checkbox', { name: 'It holds only data: use a volume' });
		await expect(only).not.toBeChecked();
		await expectNoAxeViolations(page, 'compose, a folder of the project');
		await noHorizontalScroll(page);
		await page.getByRole('checkbox', { name: /Queue a deploy/ }).uncheck();

		// Without the answer nothing is sent.
		await page.getByRole('button', { name: 'Deploy the stack' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'holds only data' })).toBeVisible();
		await expect(only).toBeFocused();

		await only.check();
		await page.getByRole('button', { name: 'Deploy the stack' }).click();
		await expect(page).toHaveURL(/\/services$/);
		const got = await callAction<{ volumes: { name: string; target: string }[] }>(page, server, 'services.get', { service: 'shop/web' });
		expect(got.volumes.map((v) => [v.name, v.target])).toEqual([['web-data', '/data']]);
	});
});
