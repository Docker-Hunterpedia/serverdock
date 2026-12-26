import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test, isPhone } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockActivity, mockServiceDetail, mockServices, seedService, serviceFixture } from './seed';
import type { TestServer } from './server';

// Plan 0043 track F: the screens for copies and workers. The containers are faked (no Docker here); what is saved
// (services.set_processes) goes to the real server.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-11-20T14:02:00.000Z';
const at = (name: string, state: string, visitors?: string) => ({ name, process: name.split('.')[0], number: Number(name.split('.')[1]), state, ...(visitors ? { visitors } : {}) });
const worker = { name: 'worker', command: ['/bin/sh', '-c', 'run jobs'], replicas: 1, health: { kind: 'running', timeout_s: 60, passes: 3 } };
const live = [deployFixture({ number: 1, active: true, was_live: true })];

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

const runtime = (page: Page, rows: { instance: string; state: string; last_exit_code?: number }[]) =>
	mockAction(page, 'services.runtime', {
		service: 'shop/api',
		sampled_at: AT,
		containers: rows.map((r, i) => ({ name: `sd-shop-api-d1-a1${i ? `-i${i + 1}` : ''}`, role: 'live', restart_count: i, started_at: AT, ...r }))
	});

const several = (instances: ReturnType<typeof at>[], over: Record<string, unknown> = {}) => {
	const running = instances.filter((i) => i.state === 'running').length;
	const state = running === instances.length ? 'running' : instances.some((i) => i.state === 'exited') ? 'exited' : 'missing';
	return serviceFixture({ project: 'shop', name: 'api', state, replicas: 2, processes: [worker], instances, containers_wanted: instances.length, containers_running: running, restart_estimate_s: 40, ...over });
};

const open = async (page: Page, server: TestServer, path = '') => page.goto(`${server.baseURL}/services/shop/api${path}`);

test('A service with one container looks as before: no list, no count, the usual restart text', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api' }), live);
	await mockAction(page, 'services.runtime', { service: 'shop/api', sampled_at: AT, containers: [{ name: 'sd-shop-api-d1-a1', role: 'live', state: 'running', restart_count: 0 }] });
	await open(page, server);
	await expect(page.getByTestId('card-runtime')).toContainText('sd-shop-api-d1-a1');
	await expect(page.getByTestId('card-runtime').getByRole('heading', { name: 'Container', exact: true })).toBeVisible();
	await expect(page.getByTestId('running-count')).toHaveCount(0);
	await expect(page.getByTestId('instances')).toHaveCount(0);
	await expect(page.getByTestId('shape-saved')).toHaveCount(0);
	await page.getByRole('button', { name: 'Restart', exact: true }).click();
	await expect(page.getByRole('dialog')).toContainText('The app is down while its container restarts');
});

test('Several containers: one row each, what is missing with Redeploy, and who gets visitors', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, several([at('web.1', 'running', 'yes'), at('web.2', 'exited', 'no'), at('worker.1', 'missing')]), live);
	await runtime(page, [
		{ instance: 'web.1', state: 'running' },
		{ instance: 'web.2', state: 'exited', last_exit_code: 137 }
	]);
	await open(page, server);
	await expect(page.locator('h1')).toContainText('1 of 3 running');
	await expect(page.getByTestId('running-count')).toHaveText('1 of 3 running');
	const rows = page.getByTestId('instances').getByRole('listitem');
	await expect(rows).toHaveCount(3);
	await expect(rows.nth(0)).toContainText('Gets visitors');
	await expect(rows.nth(1)).toContainText('last exit code 137');
	await expect(rows.nth(1)).toContainText('Gets no visitors: it does not run');
	await expect(rows.nth(2)).toContainText('Missing');
	await expect(page.getByTestId('state-partly')).toContainText('Not running: web.2 and worker.1. Visitors are still served.');
	await expect(page.getByTestId('shape-saved')).toContainText('Set up: web × 2, worker × 1.');
	await expect(page.getByRole('button', { name: 'Copy container name of web.2' })).toBeVisible();
	await sound(page, 'the overview with several containers');
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await sound(page, 'the overview with several containers at 200% text');

	await page.getByRole('button', { name: 'Redeploy to create it again' }).click();
	await expect(page.getByRole('dialog', { name: 'Redeploy shop/api?' })).toBeVisible();
});

test('Web down while a worker runs is said as that, in the page and in the list', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const svc = several([at('web.1', 'exited', 'no'), at('worker.1', 'running')], { replicas: undefined });
	await mockServiceDetail(page, svc, live);
	await mockServices(page, [svc]);
	await runtime(page, [{ instance: 'web.1', state: 'exited', last_exit_code: 1 }]);
	await open(page, server);
	await expect(page.locator('h1')).toContainText('Web is down, worker running');
	await expect(page.getByTestId('state-partly')).toContainText('No copy of web runs, so visitors are not served.');
	await page.goto(`${server.baseURL}/services`);
	await expect(page.locator('main')).toContainText('Web is down, worker running');
	await expect(page.locator('main')).toContainText('1 partly running');
});

test('A restart of several containers: the estimate, the progress on Refresh, and how it ended', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const all = [at('web.1', 'running', 'yes'), at('web.2', 'running', 'yes'), at('worker.1', 'running')];
	await mockServiceDetail(page, several(all), live);
	await runtime(page, []);
	await open(page, server);
	await page.getByRole('button', { name: 'Restart', exact: true }).click();
	const ask = page.getByRole('dialog', { name: 'Restart shop/api?' });
	await expect(ask).toContainText('Restarts one container at a time, about 40 seconds.');
	await expect(ask).toContainText('served by the other copies');
	await ask.getByRole('button', { name: 'Cancel' }).click();

	const status = page.locator('main .alerts [role="status"]').first();
	await mockAction(page, 'services.get', several(all, { restart: { container: 2, of: 3 } }));
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(status).toHaveText('Updated. Restart: container 2 of 3.');
	await expect(page.getByTestId('restart-progress')).toContainText('container 2 of 3');
	await mockAction(page, 'services.get', several([all[0], all[1], at('worker.1', 'exited')]));
	await page.getByRole('button', { name: 'Refresh' }).click();
	// Nothing is recorded about how it ended: running containers must not read as success.
	await expect(status).toHaveText('Updated. The restart is no longer running. 2 of 3 containers run. Not running: worker.1. This page does not know whether every one was restarted; see Recent activity.');
	await expect(page.getByTestId('restart-progress')).toHaveCount(0);

	for (const [last, said] of [
		[{ state: 'failed', reason: 'the app was restarted but is not healthy: HTTP 500 (container 2 of 3; the ones after it were not restarted)' }, 'Updated. The restart failed: the app was restarted but is not healthy: HTTP 500 (container 2 of 3; the ones after it were not restarted). 3 of 3 containers run.'],
		[{ state: 'succeeded' }, 'Updated. The restart is over and succeeded. 3 of 3 containers run.']
	] as const) {
		await mockAction(page, 'services.get', several(all, { restart: { container: 2, of: 3 } }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(status).toHaveText('Updated. Restart: container 2 of 3.');
		await mockAction(page, 'services.get', several(all, { last_restart: last }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(status).toHaveText(said);
	}
});

test('A previous version that came back in part is a warning that names what is down', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, several([at('web.1', 'running', 'yes'), at('web.2', 'exited', 'no'), at('worker.1', 'running')], { needs_attention: 'previous_version_down' }), live);
	await runtime(page, []);
	await open(page, server);
	await expect(page.getByTestId('needs-attention')).toContainText('did not come back completely');
	await expect(page.getByTestId('needs-attention')).toContainText('Not running: web.2. Visitors are still served.');
});

test('Logs: a picker when there are several containers, for the live output and the search', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, several([at('web.1', 'running', 'yes'), at('web.2', 'running', 'yes'), at('worker.1', 'exited')]), live);
	await runtime(page, []);
	await mockAction(page, 'logs.search', { matches: [], services: [{ service: 'shop/api' }], truncated: false });
	await open(page, server, '/logs');
	const picker = page.getByLabel('Container to read');
	await expect(picker.getByRole('option')).toHaveText(['ServerDock picks one (web.1, or one that runs)', 'web.1', 'web.2', 'worker.1 (exited)']);
	let asked = '';
	await page.routeWebSocket(/logs\/live/, (ws) => {
		asked = ws.url();
		ws.send('a line of worker.1\n');
	});
	// Left to ServerDock, the page does not claim to know which container it reads.
	await page.getByTestId('live-toggle').click();
	await expect(page.getByTestId('live-status')).toContainText('from web.1 or another container that runs; which one is not reported');
	await page.getByTestId('live-toggle').click();
	await picker.selectOption('worker.1');
	await page.getByTestId('live-toggle').click();
	await expect(page.getByTestId('live-status')).toContainText('container worker.1');
	expect(asked).toContain('instance=worker.1');

	await page.getByLabel('Container to search').selectOption('web.2');
	await page.getByLabel('Look for').fill('error');
	const sent = page.waitForRequest('**/api/v1/actions/logs.search');
	await page.getByRole('button', { name: 'Search', exact: true }).click();
	expect((await sent).postDataJSON()).toMatchObject({ instance: 'web.2', services: ['shop/api'] });
	await sound(page, 'the logs page with a picker');
	await page.getByLabel('Search every service').check();
	await expect(page.getByLabel('Container to search')).toHaveCount(0);
});

/** A service with a live deploy, on the real server. */
function seeded(server: TestServer, project: string, number = 1) {
	const id = seedService(server, { project, name: 'api', containerPort: 80 });
	// The whole record a real deploy keeps: without it nothing can be compared with what is saved.
	const snapshot = JSON.stringify({ v: 1, image_ref: 'nginx:1.27', container_port: 80, health: { kind: 'tcp', timeout_s: 60, passes: 3 }, strategy: 'blue_green', drain_s: 10, stop_grace_s: 10 });
	for (let n = 1; n <= number; n++) server.sql(`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, committed_at, actor_kind, actor_id, created_at, finished_at) VALUES (?, ?, 'deploy', ?, ?, 'succeeded', 'x', 'user', '1', ?, ?)`, id, n, snapshot, `sha256:${'a'.repeat(64)}`, AT, AT);
	server.sql('UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ? AND number = ?) WHERE id = ?', id, number, id);
	return id;
}

test('Settings: copies and a worker are saved for the next deploy, with the errors at their fields', async ({ page, server, admin }) => {
	seeded(server, 'shop');
	await signIn(page, server, admin);
	await open(page, server, '/settings?part=resources');
	const card = page.getByRole('region', { name: 'Copies and workers' });
	await expect(card).toContainText('A copy is one more container running the same app');
	await expect(card).toContainText('A worker is a second program');

	await card.getByRole('button', { name: 'Add a worker' }).click();
	await expect(card.getByLabel('Name', { exact: true })).toBeFocused();
	await card.getByLabel('Copies of the app (web)').fill('11');
	await card.getByRole('button', { name: 'Save copies and workers' }).click();
	await expect(card.getByRole('alert')).toContainText('3 problems. Nothing was saved.');
	await expect(card.getByLabel('Copies of the app (web)')).toHaveAttribute('aria-invalid', 'true');
	await sound(page, 'the form with errors');

	await card.getByLabel('Copies of the app (web)').fill('3');
	await card.getByLabel('Name', { exact: true }).fill('worker');
	await card.getByLabel('Command', { exact: true }).fill('run jobs');
	await card.getByRole('button', { name: 'Save copies and workers' }).click();
	await expect(card.getByRole('status')).toContainText('Saved. Redeploy to use it. Saved for the next deploy: web × 3, worker × 1.');
	await expect(card.getByTestId('processes-now')).toContainText('The running version does not use this yet.');
	await expect(card.getByRole('button', { name: 'Redeploy now' })).toBeVisible();
	// The result is at the top of the section and Save at its foot: the keyboard goes to the result.
	await expect(card.getByRole('status')).toBeFocused();
	expect(server.query('SELECT replicas, processes_json FROM services')).toEqual([{ replicas: 3, processes_json: expect.stringContaining('"run jobs"') }]);
	await expect(page.getByTestId('pending-changes')).toContainText('copies and workers');
	await sound(page, 'the saved form');
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await sound(page, 'the saved form at 200% text');
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));

	await card.getByRole('button', { name: 'Remove worker worker' }).click();
	await expect(card.getByRole('button', { name: 'Add a worker' })).toBeFocused();
	await card.getByRole('button', { name: 'Save copies and workers' }).click();
	await expect(card.getByRole('status')).toContainText('web × 3.');
	expect(server.query<{ processes_json: string | null }>('SELECT processes_json FROM services')[0].processes_json ?? '[]').not.toContain('worker');
});

test("Rollback says today's set runs the old image, and Promote says the difference", async ({ page, server, admin }) => {
	test.setTimeout(90_000);
	seeded(server, 'shop', 2);
	seeded(server, 'staging');
	await signIn(page, server, admin);
	await callAction(page, server, 'services.set_processes', { service: 'staging/api', replicas: 3 });
	await callAction(page, server, 'services.set_processes', { service: 'shop/api', processes: [worker] });
	await open(page, server, '/deploys');
	await page.getByRole('button', { name: /Roll back.*#1/ }).click();
	await expect(page.getByRole('dialog')).toContainText("the copies and workers saved now, not the ones that version had: web × 1, worker × 1.");
	await page.getByRole('dialog').getByRole('button', { name: 'Cancel' }).click();

	const card = page.getByRole('region', { name: 'Promote this version' });
	await card.getByLabel('Promote to').selectOption('staging/api');
	await card.getByRole('button', { name: 'Promote…' }).click();
	await expect(page.getByRole('dialog', { name: 'Promote to staging/api?' })).toContainText('staging/api keeps its own copies and workers (web × 3), which differ from those of shop/api (web × 1, worker × 1).');
});

test('Recent activity names a change of copies and workers', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockActivity(page, [{ kind: 'processes_changed', at: AT, subject: 'shop/api' }]);
	await page.goto(`${server.baseURL}/infrastructure`);
	await expect(page.locator('main')).toContainText('processes changed');
});

test('A command that needs a fresh code: asked with the reason, what was typed stays, and it is sent again', async ({ page, server, admin }) => {
	const id = seeded(server, 'shop');
	// A folder of the server: a new or changed command there needs a fresh code.
	server.sql("INSERT INTO service_volumes(service_id, kind, host_path, target, created_at) VALUES (?, 'bind', '/srv/data', '/data', 'x')", id);
	await signIn(page, server, admin);
	await open(page, server, '/settings?part=resources');
	const card = page.getByRole('region', { name: 'Copies and workers' });
	await card.getByRole('button', { name: 'Add a worker' }).click();
	await card.getByLabel('Name', { exact: true }).fill('worker');
	await card.getByLabel('Command', { exact: true }).fill('run jobs');
	expireStepUp(server);
	const save = card.getByRole('button', { name: 'Save copies and workers' });
	await save.click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText("to change a worker's command: shop/api uses a folder of the server");
	await step.getByRole('button', { name: 'Cancel' }).click();
	await expect(card.getByRole('status')).toHaveText('Cancelled. Nothing was saved.');
	await expect(card.getByLabel('Command', { exact: true })).toHaveValue('run jobs');
	expect(server.query('SELECT processes_json FROM services')).toEqual([{ processes_json: null }]);
	await save.click();
	await step.getByRole('textbox').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Confirm' }).click();
	await expect(card.getByRole('status')).toContainText('Saved.');
	expect(server.query('SELECT processes_json FROM services')).toEqual([{ processes_json: expect.stringContaining('"run jobs"') }]);
	// Only the copies change: no code is asked, although the last one has expired.
	expireStepUp(server);
	await card.getByLabel('Copies of the app (web)').fill('1');
	await card.locator('fieldset').getByLabel('Copies').fill('1');
	await save.click();
	await expect(card.getByRole('status')).toContainText('Saved.');
	await expect(step).toHaveCount(0);
});

test('A member sees the containers and the saved set, and is offered no change', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	server.sql("UPDATE users SET scope = 'write'");
	await mockServiceDetail(page, several([at('web.1', 'running', 'yes'), at('web.2', 'running', 'yes'), at('worker.1', 'running')], { pending_changes: ['copies'] }), live);
	await runtime(page, []);
	await open(page, server);
	await expect(page.getByTestId('running-count')).toHaveText('3 of 3 running');
	await expect(page.getByTestId('shape-saved')).toHaveText('Set up: web × 2, worker × 1. Saved, runs from the next deploy.');
	await expect(page.getByRole('link', { name: 'Settings', exact: true })).toHaveCount(0);
	await expect(page.getByRole('link', { name: 'Change copies and workers' })).toHaveCount(0);
});

test("A refusal that names a worker is at that worker's field, in the form's words", async ({ page, server, admin }) => {
	seeded(server, 'shop');
	await signIn(page, server, admin);
	await open(page, server, '/settings?part=resources');
	const card = page.getByRole('region', { name: 'Copies and workers' });
	await card.getByRole('button', { name: 'Add a worker' }).click();
	await card.getByLabel('Name', { exact: true }).fill('worker');
	await card.getByLabel('Command', { exact: true }).fill('run jobs');
	await mockActionError(page, 'services.set_processes', 400, 'invalid_input', 'process worker: memory_mb is too large');
	await card.getByRole('button', { name: 'Save copies and workers' }).click();
	const field = card.getByLabel('Memory limit (MB)');
	await expect(field).toHaveAttribute('aria-invalid', 'true');
	await expect(field).toHaveAccessibleDescription(/the memory limit is too large/);
	await expect(card.getByRole('link', { name: 'Worker worker, memory limit: the memory limit is too large' })).toBeVisible();
	await expect(card).not.toContainText('memory_mb');
});

test('Long names: the phone bar keeps the app name readable, and nothing overflows at 200% text', async ({ page, server, admin }) => {
	const long = 'storefront-checkout-api';
	const workers = ['scheduler-of-mail', 'queue-of-invoices', 'thumbnail-builder'];
	await signIn(page, server, admin);
	const list = [at('web.1', 'exited', 'no'), ...workers.map((w) => at(`${w}.1`, 'running'))];
	await mockServiceDetail(page, several(list, { service: `shop/${long}`, name: long, replicas: undefined, processes: workers.map((name) => ({ ...worker, name })) }), live);
	await runtime(page, list.map((i) => ({ instance: i.name, state: i.state })));
	await page.goto(`${server.baseURL}/services/shop/${long}`);
	await expect(page.locator('h1')).toContainText('Web is down');
	const bar = page.locator('header.bar');
	// Only the phone's top bar names the service: the wide one is there for search and the account.
	if (isPhone(page)) {
		await expect(bar).toContainText('Web down');
		await expect(bar).not.toContainText('Web is down');
		const title = (await bar.locator('.bar-title').boundingBox())!;
		expect(title.width, 'room for the name in the bar').toBeGreaterThanOrEqual(100);
	}
	await sound(page, 'the overview with long names');
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await sound(page, 'the overview with long names at 200% text');
});

test('A restart that failed stays said on the overview, and one queued here is told on the next Refresh', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const all = [at('web.1', 'running', 'yes'), at('web.2', 'running', 'yes')];
	await mockServiceDetail(page, several(all), live);
	await runtime(page, []);
	await open(page, server);
	await expect(page.getByTestId('restart-failed')).toHaveCount(0);
	await mockAction(page, 'services.restart', { status: 'queued' });
	await mockAction(page, 'services.get', several(all, { last_restart: { state: 'failed', reason: 'the app is not healthy' } }));
	await page.getByRole('button', { name: 'Restart', exact: true }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Restart now' }).click();
	await expect(page.getByTestId('restart-failed')).toContainText('The last restart failed: the app is not healthy.');
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.locator('main .alerts [role="status"]').first()).toHaveText('Updated. The restart failed: the app is not healthy. 2 of 2 containers run.');
	await sound(page, 'a failed restart');
});
