import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployGetFixture, mockAction, mockDeployGet, seedService } from './seed';

// Plan 0044 A5: serverdock.toml in the panel. The switch is saved against the real server;
// what a live version took from its file is faked, because without Docker nothing is built.
test.use({ storageState: { cookies: [], origins: [] } });

const liveValues = { 'app.port': '3000', 'app.memory': '128 MB' };
const live = { commit: '3f2a91c0000000000000000000000000000000aa', keys: ['app.port', 'app.memory'], lowered: [{ key: 'app.memory', file: 1024, used: 128 }] };

test('the switch is saved, and what the live file set is marked beside the saved values', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=source`);
	const card = page.getByRole('region', { name: 'Config file (serverdock.toml)' });
	const on = card.getByRole('switch', { name: /Read the file at each build/ });
	await expect(on).toBeChecked();
	await card.getByLabel('File path in the repository').fill('ops/app.toml');
	await card.getByRole('button', { name: 'Save config file' }).click();
	await expect(card.getByRole('status')).toContainText('Saved. It is used by the next build.');
	await expect(card).toContainText('The next build looks for ops/app.toml.');
	await card.getByLabel('File path in the repository').fill('../x');
	await card.getByRole('button', { name: 'Save config file' }).click();
	await expect(card.getByRole('alert')).toBeFocused();
	await on.uncheck();
	await card.getByLabel('File path in the repository').fill('');
	await card.getByRole('button', { name: 'Save config file' }).click();
	await expect(card.getByRole('status')).toContainText('Saved.');
	await page.reload();
	await expect(on).not.toBeChecked();

	await mockAction(page, 'services.config_file', { service: 'shop/web', git: true, enabled: true, path: '', read_at: 'serverdock.toml', live, live_values: liveValues, text: '[app]\nport = 3000\nmemory = "1GB"\n' });
	await page.goto(`${server.baseURL}/services/shop/web/settings`);
	await expect(page.getByLabel('Port your app listens on')).toHaveAccessibleDescription(/The live version uses 3000, from serverdock\.toml in 3f2a91c\. To change it, edit serverdock\.toml in the repository and build again\./);
	await expect(page.getByLabel('Memory limit (MB)')).toHaveAccessibleDescription(/uses 128 MB.*asks for more, so the saved value is used/);
	await expectNoAxeViolations(page, 'settings with serverdock.toml');
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=source`);
	await expect(card.getByTestId('config-live')).toContainText('Port (app.port): 3000');
	await expect(card.getByTestId('config-live')).toContainText('app.memory: the file asks for 1024 MB, lowered to 128 MB.');
	await card.getByText('Show the file').click();
	await expect(card.getByRole('region', { name: 'serverdock.toml of the live version' })).toContainText('port = 3000');
	await expectNoAxeViolations(page, 'settings with serverdock.toml');
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});

test('the deploy page says what came from the file and what was lowered', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 3, status: 'queued' }] });
	await signIn(page, server, admin);
	await mockDeployGet(page, () => ({ ...deployGetFixture(), config_file: { ...live, not_used: [{ key: 'deploy.before', reason: 'a rollback runs no command around a deploy' }] } }));
	await page.goto(`${server.baseURL}/services/shop/api/deploys/3`);
	const from = page.getByTestId('deploy-config-file');
	await expect(from.getByRole('listitem')).toHaveText(['app.port', 'app.memory']);
	await expect(from).toContainText('lowered to 128 MB');
	await expect(from).toContainText('(deploy.before): not used, a rollback runs no command around a deploy.');
	await expectNoAxeViolations(page, 'deploy with serverdock.toml');
});

// Accessibility of 9d530395: a mark wherever the file decides, with what runs and how to change it.
test('the marks on the health check, a worker, the commands around a deploy, the Dockerfile and the variables', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
	await callAction(page, server, 'services.set_processes', { service: 'shop/web', replicas: 1, processes: [{ name: 'worker', command: ['work'], replicas: 1, health: { kind: 'running', timeout_s: 60, passes: 3 } }] });
	const keys = ['health.path', 'processes.worker.command', 'deploy.before', 'build.dockerfile', 'env.LOG_LEVEL'];
	const not_used = [{ key: 'deploy.after', reason: 'a rollback runs no command around a deploy' }];
	const file = { service: 'shop/web', git: true, enabled: true, path: '', read_at: 'ops/app.toml', live: { commit: live.commit, keys, not_used }, live_values: { 'health.path': '/up' }, text: '' };
	await mockAction(page, 'services.config_file', file);

	await page.goto(`${server.baseURL}/services/shop/web/settings`);
	const health = page.getByRole('group', { name: 'Health check' });
	await expect(health.getByRole('radio', { name: /TCP/ })).toBeChecked();
	await expect(health).toHaveAccessibleDescription(/The config file sets an HTTP check\. The live version uses \/up, from serverdock\.toml in 3f2a91c\. To change it, edit ops\/app\.toml/);
	await expectNoAxeViolations(page, 'settings with every mark');
	await page.goto(`${server.baseURL}/services/shop/web/settings?part=resources`);
	await expect(page.getByRole('group', { name: /Worker 1/ }).getByLabel('Command', { exact: true })).toHaveAccessibleDescription(/takes this from serverdock\.toml/);
	await expectNoAxeViolations(page, 'settings with every mark');

	await page.goto(`${server.baseURL}/services/shop/web/jobs`);
	await expect(page.getByLabel('Before the new version starts (migrations)', { exact: true })).toHaveAccessibleDescription(/takes this from serverdock\.toml in 3f2a91c\. To change it, edit ops\/app\.toml in the repository and build again\./);
	await expect(page.getByLabel('After the new version is live', { exact: true })).toHaveAccessibleDescription(/in 3f2a91c names this, and the live version does not use it: a rollback runs no command around a deploy\./);

	await page.goto(`${server.baseURL}/services/shop/web/builds`);
	await expect(page.getByTestId('card-source')).toContainText('takes this from serverdock.toml in 3f2a91c');

	await page.goto(`${server.baseURL}/services/shop/web/environment`);
	await expect(page.getByTestId('env-from-file')).toContainText('LOG_LEVEL');

	// Switched off, a mark says that the next build uses the value here.
	await mockAction(page, 'services.config_file', { ...file, enabled: false });
	await page.goto(`${server.baseURL}/services/shop/web/jobs`);
	await expect(page.getByLabel('Before the new version starts (migrations)', { exact: true })).toHaveAccessibleDescription(/The switch is off: the next build uses the value here\./);
});

test('a long key in a build reason does not widen the page, at 320 px and twice the text', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
	const [{ id }] = server.query<{ id: number }>('SELECT id FROM services');
	const reason = `serverdock.toml line 3: build.args.NEXT_PUBLIC_API_BASE_URL_${'X'.repeat(40)}: the value is too long`;
	server.sql(`INSERT INTO builds (service_id, number, status, stage, reason_code, reason, trigger, ref, actor_kind, actor_id, created_at, started_at, finished_at) VALUES (?, 1, 'failed', 'config', 'config', ?, 'user', 'main', 'user', '1', '2026-11-20T14:00:00.000Z', '2026-11-20T14:00:00.000Z', '2026-11-20T14:00:01.000Z')`, id, reason);
	await page.setViewportSize({ width: 320, height: 800 });
	await page.goto(`${server.baseURL}/services/shop/web/builds`);
	await page.getByTestId('card-builds').locator('[data-row]:visible').getByRole('button', { name: /Build #1/ }).click();
	await expect(page.getByTestId('build-reason')).toContainText('NEXT_PUBLIC_API_BASE_URL');
	const over = () => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
	expect(await over(), 'the page').toBeLessThanOrEqual(0);
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	const wide = () => page.evaluate(() => [...document.querySelectorAll('main *')].filter((e) => { if (e.getBoundingClientRect().right <= document.documentElement.clientWidth + 0.5) return false; for (let p = e.parentElement; p && p !== document.body; p = p.parentElement) if (getComputedStyle(p).overflowX !== 'visible') return false; return true; }).map((e) => `${e.tagName}.${e.className} ${Math.round(e.getBoundingClientRect().right)} ${(e.textContent ?? '').slice(0, 30)}`).slice(0, 12));
	expect(await over(), `the page at twice the text: ${JSON.stringify(await wide())}`).toBeLessThanOrEqual(0);
});

test('a static site marks the folder and the single-page choice that the file sets', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'services.create', { project: 'shop', name: 'docs', image_ref: '', git: { repo_url: 'https://github.com/example/docs', branch: 'main' }, static: { dir: 'dist' }, deploy: false });
	await mockAction(page, 'services.config_file', { service: 'shop/docs', git: true, enabled: true, path: '', read_at: 'serverdock.toml', live: { commit: live.commit, keys: ['static.dir', 'static.spa'] }, live_values: { 'static.dir': 'public', 'static.spa': 'index.html for an unknown address' }, text: '' });
	await page.goto(`${server.baseURL}/services/shop/docs/settings`);
	await expect(page.getByLabel('Folder with the files')).toHaveAccessibleDescription(/The live version uses public, from serverdock\.toml in 3f2a91c\. To change it, edit serverdock\.toml/);
	await expect(page.getByRole('checkbox', { name: /Single-page app/ })).toHaveAccessibleDescription(/uses index\.html for an unknown address, from serverdock\.toml/);
	await expectNoAxeViolations(page, 'static site with serverdock.toml');
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});
