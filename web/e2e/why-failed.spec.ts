import { request, type Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { PASSWORD, totp, type Admin, type TestServer } from './server';
import { deployFixture, deployGetFixture, mockAction, mockActionError, mockDeployLog, seedService, serviceFixture, stageRows } from './seed';

// Plan 0055, A12: the card "Why it failed" on a failed deploy and on a failed build, its fix and its question. A test
// server has no Docker, so the app, the deploy and the requests are answered here; why-failed.docker.spec.ts is real.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-11-20T14:02:00.000Z';
const SECRET = 'hunter2-SECRET';
type Over = Record<string, unknown>;
type App = { service: Over; deploy: Over; config?: Over; configFile?: Over; newer?: boolean; hostMB?: number; builds?: Over[]; changesData?: boolean; commands?: Over[] };

const failed = (code: string, deploy: Over = {}) => ({ number: 18, kind: 'deploy', status: 'failed', stage: 'health', reason_code: code, reason: `boom ${SECRET}`, app_safe: 'yes', finished_at: AT, image_ref: 'registry.example.com/shop/api:2.0', ...deploy });
const GIT = { repo_url: 'https://github.com/example/api', branch: 'main', auto_deploy: false, dockerfile: 'Dockerfile', kind: 'git', method: 'dockerfile' };
const COMMIT = 'c'.repeat(40);
const build = (over: Over = {}) => ({ number: 4, status: 'succeeded', trigger: 'user', triggered_by: 'user', ref: 'main', source: 'git', commit: COMMIT, deploy: 18, created_at: AT, ...over });
const NEWER = build({ number: 6, status: 'running', commit: 'd'.repeat(40), deploy: undefined });

/** Answers what the page reads, and records what it asks to change. */
async function fake(page: Page, app: App) {
	const sent: { name: string; body: Over }[] = [];
	const service = () => serviceFixture({ project: 'shop', name: 'api', image_ref: 'registry.example.com/shop/api:2.0', server: 'local', memory_mb: 512, cpus_milli: 500, no_new_privileges: true, active_deploy: 17, ...app.service });
	await page.route('**/api/v1/actions/services.get', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: service() }) }));
	await mockAction(page, 'deploys.list', { service: 'shop/api', deploys: [...(app.newer ? [deployFixture({ number: 19 })] : []), deployFixture({ number: 18, status: 'failed' }), deployFixture({ number: 17, active: true, was_live: true })] });
	const get = deployGetFixture({ deploy: app.deploy, stages: stageRows('blue_green', 3, 'failed') });
	await mockAction(page, 'deploys.get', { ...get, config: app.config ?? { memory_mb: 512 }, ...(app.configFile ? { config_file: app.configFile } : {}), ...(app.changesData ? { changes_data: true } : {}), ...(app.commands ? { commands: app.commands } : {}) });
	await page.route('**/api/v1/actions/builds.list', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { builds: app.builds ?? [] } }) }));
	await mockDeployLog(page, { text: 'log line\n' });
	await mockAction(page, 'system.docker', { available: true, mem_total_mb: app.hostMB ?? 4096, ncpu: 2 });
	await page.route(/\/api\/v1\/actions\/(services\.set_resources|services\.deploy|services\.redeploy|builds\.start)$/, (r) => {
		const name = new URL(r.request().url()).pathname.split('/').pop()!;
		sent.push({ name, body: r.request().postDataJSON() });
		if (name === 'services.set_resources') app.service = { ...app.service, memory_mb: (r.request().postDataJSON() as { memory_mb: number }).memory_mb };
		const data = name === 'services.set_resources' ? { service: service(), applied: true, notice: 'Saved. Deploy to apply.' } : name === 'builds.start' ? { service: 'shop/api', build: 5, status: 'queued' } : { service: 'shop/api', deploy: 19, job: 1, status: 'queued' };
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return sent;
}
async function open(page: Page, server: TestServer, admin: Admin) {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/deploys/18`);
}
const card = (page: Page) => page.getByTestId('why-failed');
const fix = (page: Page) => page.getByTestId('why-fix');
const dialog = (page: Page) => page.getByRole('dialog');
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('Raise the limit: the dialog says what happens, the other limits go back unchanged, and the page goes to the new deploy', async ({ page, server, admin }) => {
	const app: App = { service: {}, deploy: failed('oom') };
	const sent = await fake(page, app);
	await open(page, server, admin);
	await expect(fix(page)).toBeVisible();
	// Changed elsewhere after the page was opened: what is sent back is what is read on the click.
	app.service = { cpus_milli: 1500 };
	await expect(page.getByTestId('why-sentence')).toHaveText('The app stopped because it reached its 512 MB memory limit.');
	await expect(page.getByTestId('deploy-reason')).toContainText('Boom');
	// The kept log holds output: the one link goes there, and the focus with it (plan 0069).
	await expect(card(page).getByRole('link')).toHaveCount(1);
	await card(page).getByRole('link', { name: 'Go to its last output' }).press('Enter');
	await expect(page.locator('#log-title')).toBeFocused();
	await expect(page.locator('#main').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/why-a-deploy-failed\/$/);
	await expectNoAxeViolations(page, 'why it failed, oom');
	await noScroll(page);
	await fix(page).focus();
	await expect(fix(page)).toHaveText('Raise the limit to 1,024 MB');
	await page.keyboard.press('Enter');
	await expect(dialog(page)).toContainText('shop/api may use up to 1,024 MB of memory, and is deployed again.');
	await expect(dialog(page)).toContainText('the app keeps serving until the new version is healthy');
	await expect(dialog(page).getByRole('button', { name: 'Cancel' })).toBeFocused();
	await expectNoAxeViolations(page, 'the raise dialog');
	await page.keyboard.press('Escape');
	await expect(fix(page)).toBeFocused();
	expect(sent).toEqual([]);
	await fix(page).click();
	await dialog(page).getByRole('button', { name: 'Raise the limit to 1,024 MB' }).click();
	await expect(page).toHaveURL(/\/services\/shop\/api\/deploys\/19$/);
	expect(sent).toEqual([
		{ name: 'services.set_resources', body: { service: 'shop/api', memory_mb: 1024, cpus_milli: 1500, no_new_privileges: true } },
		{ name: 'services.deploy', body: { service: 'shop/api' } }
	]);
});

test('Two requests: a refused save changes nothing; a refused deploy puts the old limit back', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const sent = await fake(page, { service: {}, deploy: failed('oom') });
	let refused = false;
	await page.route('**/api/v1/actions/services.set_resources', (r) => {
		if (refused) return r.fallback();
		refused = true;
		return r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'Docker did not answer' } }) });
	});
	await mockActionError(page, 'services.deploy', 409, 'conflict', 'the app is being moved');
	await open(page, server, admin);
	const raise = async () => {
		await fix(page).click();
		await dialog(page).getByRole('button', { name: /Raise the limit/ }).click();
	};
	await raise();
	await expect(page.getByRole('alert')).toContainText('Nothing was saved: ');
	await raise();
	await expect(page.getByRole('alert')).toContainText('The deploy was not started: ');
	await expect(page.getByRole('alert')).toContainText('the app is being moved. The limit is back at 512 MB.');
	await expect(card(page)).not.toContainText('Fixed');
	await expect(fix(page)).toHaveText('Raise the limit to 1,024 MB');
	expect(sent.map((s) => s.body.memory_mb)).toEqual([1024, 512]);
});

test('A file that sets the limit after all: nothing is deployed, and the old limit is put back', async ({ page, server, admin }) => {
	const sent = await fake(page, { service: {}, deploy: failed('oom') });
	await page.route('**/api/v1/actions/services.set_resources', (r) => {
		sent.push({ name: 'services.set_resources', body: r.request().postDataJSON() });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { applied: true, notice: 'Saved, but serverdock.toml sets app.memory and wins.' } }) });
	});
	await open(page, server, admin);
	await fix(page).click();
	await dialog(page).getByRole('button', { name: /Raise the limit/ }).click();
	await expect(page.getByRole('alert')).toContainText('Nothing was started. Saved, but serverdock.toml');
	expect(sent.map((s) => [s.name, s.body.memory_mb])).toEqual([['services.set_resources', 1024], ['services.set_resources', 512]]);
});

const NOT_OFFERED: [string, Partial<App>, string | RegExp][] = [
	['a newer deploy', { newer: true }, 'Change the limit under Resources on the app’s page.'],
	['a rollback', { deploy: failed('oom', { kind: 'rollback' }) }, 'Change the limit under Resources on the app’s page.'],
	['an unknown kind', { deploy: failed('oom', { kind: 'later_kind' }) }, 'Change the limit under Resources on the app’s page.'],
	['the file sets the limit', { configFile: { keys: ['app.memory'] } }, 'The limit comes from serverdock.toml: change it there.'],
	['another server', { service: { server: 'eu-1' } }, /runs on another server/],
	['copies', { service: { replicas: 2 } }, /more than one container/],
	['a small server', { hostMB: 768 }, /cannot be raised to/],
	['a changed limit', { service: { memory_mb: 256 } }, /changed since this deploy/]
];
for (const [what, over, note] of NOT_OFFERED) {
	test(`Raise the limit is not offered: ${what}`, async ({ page, server, admin }) => {
		await fake(page, { service: {}, deploy: failed('oom'), ...over });
		await open(page, server, admin);
		await expect(page.getByTestId('why-note')).toHaveText(note);
		await expect(fix(page)).toHaveCount(0);
	});
}

test('A higher saved limit offers Deploy again; a pull failure runs the saved image and links the registries', async ({ page, server, admin }) => {
	const app: App = { service: { memory_mb: 2048 }, deploy: failed('oom') };
	const sent = await fake(page, app);
	await open(page, server, admin);
	await expect(page.getByTestId('why-note')).toHaveText('The saved limit is already higher: 2,048 MB.');
	await expect(fix(page)).toHaveText('Deploy again');
	await mockAction(page, 'deploys.get', deployGetFixture({ deploy: failed('pull_failed'), stages: stageRows('blue_green', 0, 'failed') }));
	await page.reload();
	await expect(card(page).getByRole('link', { name: 'Open Registries' })).toHaveAttribute('href', '/settings/registries');
	await fix(page).click();
	await expect(dialog(page)).toContainText('Deploys registry.example.com/shop/api:2.0 again.');
	await dialog(page).getByRole('button', { name: 'Deploy again' }).click();
	await expect(page).toHaveURL(/deploys\/19$/);
	expect(sent).toEqual([{ name: 'services.deploy', body: { service: 'shop/api' } }]);
});

test('Another image saved while the dialog is open: nothing is started', async ({ page, server, admin }) => {
	const app: App = { service: {}, deploy: failed('timeout') };
	const sent = await fake(page, app);
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).toBeVisible();
	app.service = { image_ref: 'registry.example.com/shop/api:3.0' };
	await dialog(page).getByRole('button', { name: 'Deploy again' }).click();
	await expect(page.getByRole('alert')).toContainText('The app has changed, so nothing was started.');
	await expect(fix(page)).toHaveCount(0);
	await expect(page.getByTestId('why-note')).toContainText("saved image is not the one");
	expect(sent).toEqual([]);
});

const NO_BUTTON: [string, Partial<App>, RegExp, string][] = [
	['a data deploy', { changesData: true, deploy: failed('timeout', { kind: 'redeploy' }) }, /changed the app's data/, '/services/shop/api'],
	['a preview', { service: { environment: 'pr-3' }, deploy: failed('oom') }, /This is a preview/, '/projects/shop/previews'],
	['another saved image', { service: { image_ref: 'registry.example.com/shop/api:3.0' }, deploy: failed('timeout') }, /saved image is not the one/, '/services/shop/api'],
	['a changed branch', { service: { git: GIT }, builds: [build({ ref: 'experiment' })], deploy: failed('timeout') }, /branch experiment.*builds main/, '/services/shop/api/builds'],
	['an unknown commit', { service: { git: GIT }, builds: [], deploy: failed('oom') }, /which commit/, '/services/shop/api/builds']
];
for (const [what, over, note, href] of NO_BUTTON) {
	test(`No button: ${what}; the page says where to go`, async ({ page, server, admin }) => {
		await fake(page, { service: {}, deploy: failed('timeout'), ...over });
		await open(page, server, admin);
		await expect(page.getByTestId('why-note')).toHaveText(note);
		await expect(fix(page)).toHaveCount(0);
		await expect(card(page).getByRole('link').filter({ hasNotText: 'Go to its last output' })).toHaveAttribute('href', href);
	});
}

test('A newer build: the dialog says it would be cancelled and which commit goes live', async ({ page, server, admin }) => {
	const sent = await fake(page, { service: { git: GIT }, builds: [NEWER, build()], deploy: failed('oom') });
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).toContainText('Build #6 is waiting or running. This cancels it: commit ccccccc goes live, not a newer one.');
	await dialog(page).getByRole('button', { name: 'Cancel', exact: true }).click();
	expect(sent).toEqual([]);
});

test('Two newer builds: the warning names both', async ({ page, server, admin }) => {
	await fake(page, { service: { git: GIT }, builds: [build({ number: 7, status: 'queued', deploy: undefined }), NEWER, build()], deploy: failed('oom') });
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page).locator('.warn')).toContainText('Builds #7 and #6 are waiting or running. This cancels them');
});

test('The app cannot be read on the click: nothing was started, and it is said so', async ({ page, server, admin }) => {
	const sent = await fake(page, { service: {}, deploy: failed('timeout') });
	await open(page, server, admin);
	await expect(fix(page)).toBeVisible();
	await page.route('**/api/v1/actions/services.get', (r) => r.abort());
	await fix(page).click();
	await expect(page.getByRole('alert')).toContainText('Could not check the app, so nothing was started. Try again.');
	await expect(dialog(page)).toHaveCount(0);
	expect(sent).toEqual([]);
});

test('A newer build that appears while the dialog is open: nothing is saved or started', async ({ page, server, admin }) => {
	const app: App = { service: { git: GIT }, builds: [build()], deploy: failed('oom') };
	const sent = await fake(page, app);
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).not.toContainText('cancels');
	app.builds = [NEWER, build()];
	await dialog(page).getByRole('button', { name: /Raise the limit/ }).click();
	await expect(page.getByRole('alert')).toContainText('The app has changed, so nothing was started.');
	expect(sent).toEqual([]);
});

test('A failed redeploy redeploys the live version it names', async ({ page, server, admin }) => {
	const sent = await fake(page, { service: {}, deploy: failed('timeout', { kind: 'redeploy' }) });
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).toContainText('deploy #17');
	await dialog(page).getByRole('button', { name: 'Deploy again' }).click();
	await expect.poll(() => sent).toEqual([{ name: 'services.redeploy', body: { service: 'shop/api', deploy: 17 } }]);
});

test('A Git app: an administrator builds the commit that failed, and the Builds page says the build is queued', async ({ page, server, admin }) => {
	const sent = await fake(page, { service: { git: GIT }, builds: [build()], deploy: failed('oom') });
	await mockAction(page, 'builds.get', { service: 'shop/api', cancellable: true, build: build({ number: 5, status: 'queued', deploy: undefined }) });
	await mockAction(page, 'builds.log', { service: 'shop/api', number: 5, offset: 0, lines: [], status: 'queued' });
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).toContainText('is built and deployed again');
	await expect(dialog(page)).toContainText('Builds commit ccccccc, the one that failed');
	await dialog(page).getByRole('button', { name: /Raise the limit/ }).click();
	await expect(page).toHaveURL(/\/services\/shop\/api\/builds$/);
	await expect(page.getByRole('status').filter({ hasText: 'Build #5 is queued; it deploys when it succeeds.' })).toBeVisible();
	expect(sent.map((s) => s.name)).toEqual(['services.set_resources', 'builds.start']);
	expect(sent[1].body).toEqual({ service: 'shop/api', commit: COMMIT });
});

/** Invites bob and signs the page in as that member. */
async function becomeMember(page: Page, server: TestServer, admin: Admin) {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	const token = (await callAction<{ link: string }>(page, server, 'members.invite', { username: 'bob' })).link.split('#')[1];
	const ctx = await request.newContext({ baseURL: server.baseURL, ignoreHTTPSErrors: true, extraHTTPHeaders: { Origin: server.baseURL } });
	const { enrollment_id, secret } = await (await ctx.post('/api/v1/join/begin', { data: { token } })).json();
	expect((await ctx.post('/api/v1/join/complete', { data: { token, enrollment_id, password: PASSWORD, code: totp(secret) } })).status()).toBe(200);
	const state = await ctx.storageState();
	await ctx.dispose();
	await page.goto('about:blank');
	await page.context().clearCookies();
	await page.context().addCookies(state.cookies);
}

test('A member: no button on a Git app, and a newer build is named; an image can be deployed again; no link to an administrator page', async ({ page, server, admin }) => {
	await becomeMember(page, server, admin);
	const app: App = { service: { git: GIT }, builds: [NEWER, build()], deploy: failed('timeout') };
	const sent = await fake(page, app);
	const go = () => page.goto(`${server.baseURL}/services/shop/api/deploys/18`);
	await go();
	await expect(page.getByTestId('why-note')).toContainText('A member cannot choose the commit');
	await expect(page.getByTestId('why-note')).toContainText('Build #6 is waiting or running');
	await expect(card(page).getByRole('link', { name: 'Open Builds' })).toHaveAttribute('href', '/services/shop/api/builds');
	await expect(fix(page)).toHaveCount(0);
	app.service = {};
	await go();
	await fix(page).click();
	await dialog(page).getByRole('button', { name: 'Deploy again' }).click();
	await expect.poll(() => sent).toEqual([{ name: 'services.deploy', body: { service: 'shop/api' } }]);
	await mockAction(page, 'deploys.get', { ...deployGetFixture({ deploy: failed('oom') }), config: { memory_mb: 512 } });
	await go();
	await expect(page.getByTestId('why-note')).toHaveText('An administrator can raise the limit.');
	await expect(fix(page)).toHaveCount(0);
	await expect(card(page).getByRole('link').filter({ hasNotText: 'Go to its last output' })).toHaveCount(0);
});

test('Ask your AI copies the question by keyboard, says so, and shows it; it holds no reason and no image', async ({ page, server, admin }) => {
	await page.addInitScript(() => {
		Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: (t: string) => ((window as unknown as { copied: string }).copied = t, Promise.resolve()) } });
	});
	await fake(page, { service: {}, deploy: failed('health_timeout') });
	await open(page, server, admin);
	await expect(card(page).getByRole('link', { name: 'Open the health check' })).toHaveAttribute('href', '/services/shop/api#h-fields');
	await page.getByTestId('ask-ai').focus();
	await page.keyboard.press('Enter');
	await expect(card(page).getByRole('status').filter({ hasText: 'Copied. Paste it into your AI.' })).toBeVisible();
	const q = await page.evaluate(() => (window as unknown as { copied: string }).copied);
	expect(q).toContain('My app shop/api failed to deploy on ServerDock. Deploy 18 stopped at "Health check"');
	expect(q).not.toContain(SECRET);
	expect(q).not.toContain('registry.example.com');
	await expect(page.getByTestId('why-question')).toHaveValue(q);
	await expectNoAxeViolations(page, 'the question');
	await noScroll(page);
});

test('A refused clipboard: the page says to select the text; an unknown code shows the stored reason and no button', async ({ page, server, admin }) => {
	await page.addInitScript(() => {
		Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: () => Promise.reject(new Error('no')) } });
	});
	await fake(page, { service: {}, deploy: failed('a_later_code') });
	await open(page, server, admin);
	await expect(page.getByTestId('deploy-reason')).toHaveText(`Boom ${SECRET}.`);
	await expect(page.getByTestId('why-sentence')).toHaveCount(0);
	await expect(fix(page)).toHaveCount(0);
	await page.getByTestId('ask-ai').click();
	await expect(card(page).getByRole('status').filter({ hasText: 'select the text below' })).toBeVisible();
	await expect(page.getByTestId('why-question')).toHaveValue(/for a reason ServerDock did not recognise/);
	await page.getByTestId('why-question').focus();
	expect(await page.getByTestId('why-question').evaluate((e: HTMLTextAreaElement) => e.selectionEnd - e.selectionStart)).toBeGreaterThan(0);
});

test("A failed command: the link moves the focus to the commands", async ({ page, server, admin }) => {
	await fake(page, { service: {}, deploy: failed('command_failed'), commands: [{ id: 1, kind: 'release', status: 'failed', has_output: false, created_at: AT }] });
	await open(page, server, admin);
	await card(page).getByRole('link', { name: "Go to the command's output" }).press('Enter');
	await expect(page.getByRole('heading', { name: 'Commands' })).toBeFocused();
});

test('A failed build has the same card: links, no button, and the question', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
	const [{ id }] = server.query<{ id: number }>("SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop' AND s.name = 'web'");
	for (const [n, code, reason] of [[1, 'build_oom', `killed ${SECRET}`], [2, 'build_failed', 'the Dockerfile has no FROM line']] as const) {
		server.sql(`INSERT INTO builds (service_id, number, status, stage, reason_code, reason, trigger, ref, actor_kind, actor_id, created_at, started_at, finished_at) VALUES (?, ?, 'failed', 'build', ?, ?, 'user', 'main', 'user', '1', ?, ?, ?)`, id, n, code, reason, AT, AT, AT);
	}
	await page.goto(`${server.baseURL}/services/shop/web/builds`);
	const rows = page.getByTestId('card-builds').locator('[data-row]:visible');
	await rows.getByRole('button', { name: /Build #1/ }).click();
	await expect(page.getByTestId('why-sentence')).toHaveText("The build ran out of memory under the builds' limit.");
	await expect(page.getByTestId('build-reason')).toContainText('killed');
	await expect(card(page).getByRole('link', { name: 'Open the build settings' })).toHaveAttribute('href', '/settings/builds');
	await expect(card(page).getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /why-a-deploy-failed\/$/);
	await page.getByTestId('ask-ai').click();
	await expect(page.getByTestId('why-question')).toHaveValue(/Build 1 stopped at "building": the build ran out of memory\./);
	expect(await page.getByTestId('why-question').inputValue()).not.toContain(SECRET);
	await expectNoAxeViolations(page, 'why a build failed');
	await noScroll(page);
	await rows.getByRole('button', { name: /Build #2/ }).click();
	await expect(page.getByTestId('why-sentence')).toHaveText('The build command failed. The log below usually says why.');
	await expect(page.getByTestId('why-question')).toHaveCount(0);
	await expect(fix(page)).toHaveCount(0);
});

// Plan 0052: the card's buttons deploy, and a deploy by a person starts a stopped app.
test('A stopped app: the dialog says that this also starts it', async ({ page, server, admin }) => {
	const app: App = { service: { state: 'stopped', stop: { at: AT } }, deploy: failed('timeout') };
	const sent = await fake(page, app);
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).toContainText('It is stopped: this also starts it.');
	await dialog(page).getByRole('button', { name: 'Deploy again' }).click();
	await expect.poll(() => sent).toEqual([{ name: 'services.deploy', body: { service: 'shop/api' } }]);
});

test('An administrator stopped the app: a member is offered no button, and is told why', async ({ page, server, admin }) => {
	await becomeMember(page, server, admin);
	const app: App = { service: { state: 'stopped', stop: { at: AT, by_admin: true } }, deploy: failed('timeout') };
	await fake(page, app);
	await page.goto(`${server.baseURL}/services/shop/api/deploys/18`);
	await expect(page.getByTestId('why-note')).toContainText('An administrator stopped this service; ask one to start it.');
	await expect(fix(page)).toHaveCount(0);
});

test('A Stop that failed leaves the app running: the dialog speaks of the running app', async ({ page, server, admin }) => {
	const app: App = { service: { state: 'stop_failed', stop: { at: AT, reason: 'no answer' } }, deploy: failed('timeout') };
	await fake(page, app);
	await open(page, server, admin);
	await fix(page).click();
	await expect(dialog(page)).toContainText('the app keeps serving until the new version is healthy');
	await expect(dialog(page)).not.toContainText('It is stopped');
});
