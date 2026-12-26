import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, target, test } from './fixtures';
import { deployFixture, mockAction, mockServiceDetail, seedService, serviceFixture } from './seed';
import type { TestServer } from './server';

// Plan 0037: Service > Jobs, the .env import, logins, redirects and the maintenance page, against the real server. It has no Docker,
// so nothing runs and the proxy serves no app: what is saved, said and refused is checked here; the runs are the Go tests'.
test.use({ storageState: { cookies: [], origins: [] } });

const REF = 'shop/api';
const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();
/** The row or card of a table (both are in the page; one is shown). */
const row = (page: Page, key: string) => page.locator(`[data-row="${key}"]:visible`);

function seed(server: TestServer) {
	return seedService(server, { project: 'shop', name: 'api', containerPort: 8080, publicPort: 9000, deploys: [{ number: 1, live: true, wasLive: true }] });
}
async function open(page: Page, server: TestServer, tab: string, heading: string) {
	await page.goto(`${server.baseURL}/services/${REF}/${tab}`);
	await expect(page.getByRole('heading', { name: heading, level: 2 })).toBeVisible();
}
/** No sideways scrolling, no axe violation, no control under the target size. */
async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const min = target(page);
	const small = await page.locator('main button:not(.gutter button):visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), min);
	expect(small, `small targets on ${what}`).toEqual([]);
}

test('Jobs: add, a refused form, edit, turn off, remove', async ({ page, server, admin }) => {
	seed(server);
	await signIn(page, server, admin);
	await open(page, server, 'jobs', 'Scheduled jobs');
	await expect(page.getByText('No jobs yet.')).toBeVisible();

	await page.getByRole('button', { name: 'Add job' }).click();
	const form = dialog(page, 'Add a scheduled job');
	await expect(form.getByRole('textbox', { name: 'Name' })).toBeFocused();
	await form.getByRole('button', { name: 'Add job' }).click();
	await expect(form.getByRole('textbox', { name: 'Name' })).toBeFocused();
	await expect(form.getByRole('textbox', { name: 'Name' })).toHaveAccessibleDescription(/Enter a name\./);
	await sound(page, 'the job form');
	await form.getByRole('textbox', { name: 'Name' }).fill('nightly');
	await form.getByRole('textbox', { name: 'Command' }).fill('rm -rf /tmp/cache && echo done');
	await form.getByLabel('Timezone').fill('Nowhere/Land');
	await form.getByRole('button', { name: 'Add job' }).click();
	await expect(form.getByRole('alert')).toContainText('Not saved');
	await form.getByLabel('Timezone').fill('Europe/Berlin');
	await form.getByRole('button', { name: 'Add job' }).click();
	await expect(form).toBeHidden();
	await expect(status(page)).toHaveText('nightly is saved.');
	await expect(row(page, 'nightly')).toContainText('Every day at 03:00');
	await expect(row(page, 'nightly')).toContainText('Europe/Berlin');
	await expect(row(page, 'nightly')).toContainText('Not run yet');
	expect(server.query('SELECT command_json FROM cron_jobs')).toEqual([{ command_json: '["/bin/sh","-c","rm -rf /tmp/cache \\u0026\\u0026 echo done"]' }]);
	await sound(page, 'the Jobs tab');

	await page.getByRole('button', { name: 'Edit nightly' }).click();
	const edit = dialog(page, 'Edit nightly');
	await expect(edit.getByRole('textbox', { name: 'Command' })).toHaveValue('rm -rf /tmp/cache && echo done');
	await edit.getByLabel('Runs').selectOption('custom');
	await edit.getByLabel('Schedule').fill('7 4 * * 1-5');
	await edit.getByRole('button', { name: 'Save job' }).click();
	await expect(row(page, 'nightly')).toContainText('7 4 * * 1-5');

	await page.getByRole('button', { name: 'Turn off nightly' }).click();
	await expect(row(page, 'nightly')).toContainText('Turned off');
	await page.getByRole('button', { name: 'Remove nightly' }).click();
	await dialog(page, 'Remove the job nightly?').getByRole('button', { name: 'Remove job' }).click();
	await expect(status(page)).toHaveText('nightly was removed.');
	await expect(page.getByText('No jobs yet.')).toBeVisible();
});

test('Jobs: commands around a deploy are saved and read back; recent runs show their output as text', async ({ page, server, admin }) => {
	const id = seed(server);
	await signIn(page, server, admin);
	await callAction(page, server, 'cron.create', { service: REF, name: 'report', schedule: '0 * * * *', command: ['node', 'report.js'] });
	const [job] = server.query<{ id: number }>('SELECT id FROM cron_jobs');
	server.sql(
		`INSERT INTO task_runs(service_id, kind, cron_id, state, exit_code, reason, started_at, finished_at, output) VALUES (?, 'cron', ?, 'failed', 3, 'The command ended with exit code 3.', 1796083200, 1796083265, ?)`,
		id, job.id, '<img src=x onerror=alert(1)>\nlast line'
	);
	await open(page, server, 'jobs', 'Scheduled jobs');
	await expect(row(page, 'report')).toContainText('Failed');
	await page.getByRole('button', { name: /^Show output of report/ }).click();
	const out = dialog(page, 'Output of report');
	await expect(out.getByTestId('run-output')).toHaveText('<img src=x onerror=alert(1)>\nlast line');
	await expect(out).toContainText('exit code 3');
	await sound(page, 'the output of a run');
	await out.getByRole('button', { name: 'Close' }).click();

	await page.getByRole('textbox', { name: 'Before the new version starts (migrations)' }).fill('npm run migrate');
	await page.getByRole('button', { name: 'Save commands' }).click();
	await expect(status(page)).toHaveText('Saved. The next deploy uses these commands.');
	await page.reload();
	await expect(page.getByRole('textbox', { name: 'Before the new version starts (migrations)' })).toHaveValue('npm run migrate');
	await expect(page.getByRole('textbox', { name: 'After the new version is live' })).toHaveValue('');
});

test('Run a command once: a refused form, the running one with Stop, its end and its output', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const id = seed(server);
	await signIn(page, server, admin);
	await open(page, server, 'jobs', 'Run a command once');
	const line = page.getByRole('textbox', { name: 'Command to run' });
	const go = page.getByRole('button', { name: 'Run command' });
	await go.click();
	await expect(line).toBeFocused();
	await expect(line).toHaveAccessibleDescription(/Enter the command to run\./);
	// This server has no Docker: the refusal is said, and nothing is claimed to run.
	await line.fill('npm run migrate && echo ok');
	await go.click();
	await expect(alert(page)).not.toBeEmpty();
	expect(server.query("SELECT id FROM task_runs WHERE state <> 'failed'")).toEqual([]);

	server.sql('DELETE FROM task_runs');
	server.sql(`INSERT INTO task_runs(id, service_id, kind, state, version, command_json, started_at) VALUES (77, ?, 'run', 'running', 1, '["/bin/sh","-c","sleep 60"]', 1796083200)`, id);
	await page.reload();
	await expect(row(page, '77')).toContainText('Running');
	await expect(page.getByRole('button', { name: 'Stop sleep 60' })).toBeVisible();
	await sound(page, 'a command that runs');
	server.sql(`UPDATE task_runs SET state = 'failed', exit_code = 2, reason = 'The command ended with exit code 2.', finished_at = 1796083205, output = '<b>no</b>' WHERE id = 77`);
	await page.getByRole('button', { name: 'Stop sleep 60' }).focus();
	await expect(row(page, '77')).toContainText('Failed'); // it is asked again while one runs
	await expect(status(page)).toHaveText('sleep 60: Failed.');
	await expect(page.locator('#once-title')).toBeFocused();
	await page.getByRole('button', { name: /^Show output of sleep 60/ }).click();
	await expect(dialog(page, 'Output of sleep 60').getByTestId('run-output')).toHaveText('<b>no</b>');
	await sound(page, "a command's output");
});

test('An app that uses a folder of the server asks for a fresh code before it takes a command', async ({ page, server, admin }) => {
	const id = seed(server);
	server.sql(`INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES (?, 'bind', '/srv/data', '/data', 'x')`, id);
	await signIn(page, server, admin);
	await open(page, server, 'jobs', 'Scheduled jobs');
	expireStepUp(server);
	await page.getByRole('button', { name: 'Add job' }).click();
	const form = dialog(page, 'Add a scheduled job');
	await form.getByRole('textbox', { name: 'Name' }).fill('nightly');
	await form.getByRole('textbox', { name: 'Command' }).fill('ls /data');
	await form.getByRole('button', { name: 'Add job' }).click();
	const step = dialog(page, 'Confirm it is you');
	await expect(step).toContainText('an app that uses folders of the server');
	await sound(page, 'the code for a command');
	await step.getByRole('button', { name: 'Cancel' }).click();
	await expect(form.getByRole('textbox', { name: 'Command' })).toHaveValue('ls /data'); // nothing typed is lost
	expect(server.query('SELECT name FROM cron_jobs')).toEqual([]);
	await form.getByRole('button', { name: 'Add job' }).click();
	await step.getByRole('textbox').fill(nextCode(admin));
	const go = step.getByRole('button', { name: 'Confirm' });
	if (await go.isVisible()) await go.click();
	await expect(status(page)).toHaveText('nightly is saved.');
	expect(server.query('SELECT name FROM cron_jobs')).toEqual([{ name: 'nightly' }]);
	// Without Docker this server refuses a run before it looks at the code, so its answer is made here.
	await page.route('**/api/v1/actions/services.run_command', (r) => r.fulfill({ status: 403, contentType: 'application/json', body: '{"error":{"code":"mfa_required","message":"x"}}' }));
	await page.getByRole('textbox', { name: 'Command to run' }).fill('ls /data');
	await page.getByRole('button', { name: 'Run command' }).click();
	await expect(step).toBeVisible();
	await step.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toHaveText('Cancelled. Nothing was changed.');
});

test('.env import: a preview first, then the list, and only Save variables saves', async ({ page, server, admin }) => {
	seed(server);
	await signIn(page, server, admin);
	await callAction(page, server, 'services.env_set', { service: REF, base_version: 0, vars: [{ name: 'KEEP', secret: false, value: 'kept' }, { name: 'LOG_LEVEL', secret: false, value: 'info' }, { name: 'API_TOKEN', secret: true, value: 'old-secret-value' }] });
	await open(page, server, 'environment', 'Environment variables');
	await page.getByRole('button', { name: 'Import .env' }).click();
	const imp = dialog(page, 'Import a .env file');
	await imp.getByLabel('Or choose a file').setInputFiles({ name: '.env', mimeType: 'text/plain', buffer: Buffer.from('LOG_LEVEL=debug\nAPI_TOKEN=new-secret-value\nPEM_KEY="line one\nline two"\nSD_ENV=x\n') });
	await expect(imp.getByRole('status')).toHaveText('1 new, 2 changed, 0 the same, 1 left out');
	await expect(imp.getByTestId('import-preview')).not.toContainText('new-secret-value');
	await sound(page, 'the import');
	await imp.getByRole('button', { name: 'Add to the text' }).click();
	await expect(status(page)).toContainText('1 added and 2 changed. Not saved yet');
	expect(server.query('SELECT max(version) AS v FROM service_env_versions')).toEqual([{ v: 1 }]);
	await page.getByRole('button', { name: 'Save variables' }).click();
	await expect(status(page)).toContainText('Saved as version 2');
	const got = await callAction<{ vars: { name: string; secret: boolean; value?: string }[] }>(page, server, 'services.env_get', { service: REF });
	expect(got.vars.map((v) => [v.name, v.secret, v.value]).sort()).toEqual([['API_TOKEN', true, undefined], ['KEEP', false, 'kept'], ['LOG_LEVEL', false, 'debug'], ['PEM_KEY', true, undefined]]);
	await page.reload();
	expect(await page.content()).not.toContain('new-secret-value');
});

type Site = { service: string; maintenance: boolean; message?: string; logins: { username: string; updated_at: string }[]; plain_http: boolean; redirects: { from: string; to: string; permanent?: boolean }[] };
/** The site actions with canned answers that remember: without Docker the real ones wait 10 s for the container list each time. */
async function mockSite(page: Page): Promise<{ sent: { name: string; input: Record<string, unknown> }[] }> {
	const site: Site = { service: REF, maintenance: false, logins: [], plain_http: true, redirects: [] };
	const sent: { name: string; input: Record<string, unknown> }[] = [];
	const on = (name: string, change: (i: Record<string, never>) => void) =>
		page.route(`**/api/v1/actions/${name}`, async (route) => {
			const input = route.request().postDataJSON();
			if (name !== 'services.site') sent.push({ name, input });
			change(input);
			await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'committed', data: name === 'services.site' ? site : { site, applied: true } }) });
		});
	await on('services.site', () => {});
	await on('services.set_login', (i) => void site.logins.push({ username: i.username, updated_at: '2026-12-01T10:00:00Z' }));
	await on('services.remove_login', (i) => void (site.logins = site.logins.filter((l) => l.username !== i.username)));
	await on('services.set_redirects', (i) => void (site.redirects = i.redirects));
	await on('services.set_maintenance', (i) => void Object.assign(site, { maintenance: i.on, message: i.message }));
	return { sent };
}

test('Domains tab: logins, redirects and the maintenance page', async ({ page, server, admin }) => {
	seed(server);
	await signIn(page, server, admin);
	const { sent } = await mockSite(page);
	await open(page, server, 'domains', 'Password protection');
	await expect(page.getByText('Off: anyone can open the app.')).toBeVisible();

	await page.getByRole('button', { name: 'Add login' }).click();
	const login = dialog(page, 'Add a login');
	await login.getByLabel('Username').fill('sara');
	await login.getByLabel('Password', { exact: true }).fill('short');
	await login.getByRole('button', { name: 'Add login' }).click();
	await expect(login.getByRole('alert')).toContainText('at least 8 characters');
	await sound(page, 'the login form');
	await login.getByLabel('Password', { exact: true }).fill('a long enough one');
	await login.getByRole('button', { name: 'Add login' }).click();
	await expect(login).toBeHidden();
	await expect(page.getByText('Only these people can open the app.')).toBeVisible();
	await expect(page.getByText('The app also has a public port, which has no encryption')).toBeVisible();
	expect(await page.content()).not.toContain('a long enough one');

	await page.getByRole('button', { name: 'Add redirect' }).click();
	const redirect = dialog(page, 'Add a redirect');
	await redirect.getByLabel('Old path').fill('/old');
	await redirect.getByLabel('Send visitors to').fill('javascript:alert(1)');
	await redirect.getByRole('button', { name: 'Add redirect' }).click();
	await expect(redirect.getByRole('alert')).toContainText('starts with / or https://');
	await redirect.getByLabel('Send visitors to').fill('/new');
	await redirect.getByRole('button', { name: 'Add redirect' }).click();
	await expect(redirect).toBeHidden();
	await expect(page.getByRole('button', { name: 'Remove the redirect from /old' })).toBeVisible();

	await page.getByLabel('Message (optional)').fill('Back at noon');
	await page.getByRole('button', { name: 'Turn on…' }).click();
	await dialog(page, /Show the maintenance page/).getByRole('button', { name: 'Show the page' }).click();
	await expect(page.getByTestId('maintenance-on')).toContainText('The maintenance page is on');
	await sound(page, 'the Domains tab');
	await page.getByRole('button', { name: 'Turn off' }).click();
	await expect(page.getByTestId('maintenance-on')).toHaveCount(0);

	await page.getByRole('button', { name: 'Remove sara' }).click();
	await dialog(page, `Open ${REF} to everyone?`).getByRole('button', { name: 'Remove it and open the app' }).click();
	await expect(page.getByText('Off: anyone can open the app.')).toBeVisible();
	await expect(alert(page)).toBeEmpty();
	expect(sent).toEqual([
		{ name: 'services.set_login', input: { service: REF, username: 'sara', password: 'a long enough one' } },
		{ name: 'services.set_redirects', input: { service: REF, redirects: [{ from: '/old', to: '/new', permanent: false }] } },
		{ name: 'services.set_maintenance', input: { service: REF, on: true, message: 'Back at noon' } },
		{ name: 'services.set_maintenance', input: { service: REF, on: false, message: 'Back at noon' } },
		{ name: 'services.remove_login', input: { service: REF, username: 'sara', open_site: true } }
	]);
});

test('a rollback past a release step warns that the database keeps its newer schema', async ({ page, server, admin }) => {
	const old = deployFixture({ number: 1, was_live: true, rollback: 'ready', schema_ahead: 2 });
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', active_deploy: 3 }), [deployFixture({ number: 3, active: true, was_live: true }), old]);
	await mockAction(page, 'deploys.get', { service: 'shop/api', deploy: { ...old, strategy: 'blue_green' }, stages: [] });
	// While the database is open from outside, a rollback asks for a fresh code.
	let code = true;
	await page.route('**/api/v1/actions/services.rollback', (route) => {
		const ask = code;
		code = false;
		const body = ask ? { error: { code: 'mfa_required', message: 'fresh two-factor confirmation required' } } : { audit: 'recorded', data: { service: 'shop/api', deploy: 4, status: 'queued', warning: '2 releases after #1 ran a command that may have changed the database.' } };
		return route.fulfill({ status: ask ? 403 : 200, contentType: 'application/json', body: JSON.stringify(body) });
	});
	await signIn(page, server, admin);
	expireStepUp(server);
	await page.goto(`${server.baseURL}/services/shop/api/deploys`);
	await page.locator('[data-row="1"]:visible').getByRole('button', { name: 'Roll back to #1' }).click();
	const ask = page.getByRole('dialog', { name: 'Roll back shop/api to #1?' });
	await expect(ask).toHaveAccessibleDescription(/2 releases after #1 ran a command that may have changed the database\. A rollback doesn't undo that\./);
	await expect(ask.getByRole('heading')).toBeInViewport();
	await sound(page, 'the roll back dialog with a schema warning');
	await ask.getByRole('button', { name: 'Roll back to #1' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to roll back shop/api');
	await step.getByRole('textbox').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Roll back' }).click();
	await expect(status(page)).toContainText('2 releases after #1 ran a command');
});
