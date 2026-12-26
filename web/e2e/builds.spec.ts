import type { Page } from '@playwright/test';
import { callAction, countApiRequests, expect, expectNoAxeViolations, expectSettingsCrumb, expireStepUp, isPhone, letTheAccountAge, nextCode, signIn, test } from './fixtures';
import { mockActionError, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0007 step 8: the Builds tab of a service (git source, builds with their log, the webhook) and Settings >
// Builds (limits, GitHub App, git tokens). A server with no Docker is enough: a build fails at the builder stage,
// and the failed build, its honest reason and its log are what the screen shows.
test.use({ storageState: { cookies: [], origins: [] } });

const REF = 'shop/web';
const REPO = 'https://github.com/example/app';
const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });

/** A git service made through the API, without deploying. */
async function createGit(page: Page, server: TestServer, over: object = {}) {
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: REPO, branch: 'main' }, deploy: false, ...over });
}
/** A build row (and its stored log) written straight to the database: without Docker no build ever runs here. */
function seedBuild(server: TestServer, number: number, o: { status: string; stage?: string; reasonCode?: string; reason?: string; commit?: string; trigger?: string; log?: string }) {
	const [{ id }] = server.query<{ id: number }>("SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop' AND s.name = 'web'");
	const at = `2026-11-20T14:0${number}:00.000Z`;
	const done = o.status !== 'running' && o.status !== 'queued';
	server.sql(
		`INSERT INTO builds (service_id, number, status, stage, reason_code, reason, trigger, ref, commit_sha, actor_kind, actor_id, created_at, started_at, finished_at) VALUES (?, ?, ?, ?, ?, ?, ?, 'main', ?, 'user', '1', ?, ?, ?)`,
		id, number, o.status, o.stage ?? null, o.reasonCode ?? null, o.reason ?? null, o.trigger ?? 'user', o.commit ?? null, at, at, done ? at : null
	);
	if (o.log !== undefined) server.sql(`INSERT INTO build_logs (build_id, log, truncated) SELECT id, ?, 0 FROM builds WHERE service_id = ? AND number = ?`, o.log, id, number);
}
/** Answers the step-up dialog with a fresh code (one save per test: a code works once). */
async function stepUpWith(page: Page, admin: Admin, why: string) {
	const step = dialog(page, 'Confirm it is you');
	await expect(step).toContainText(why);
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Save source' }).click();
}
async function openBuilds(page: Page, server: TestServer, ref = REF) {
	await page.goto(`${server.baseURL}/services/${ref}/builds`);
	await expect(page.getByRole('heading', { name: 'Source', level: 2 })).toBeVisible();
}
const noHScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
/** Every button and link a user presses is at least 44 px high (the shell's own skip links excepted). */
async function expectTargets(page: Page, scope: ReturnType<Page['locator']>) {
	const small = await scope.locator('button:visible, a.primary:visible, select:visible, input:visible:not([type=checkbox]):not([type=radio])').evaluateAll((els) =>
		els.map((e) => ({ t: (e.textContent || e.id).trim().slice(0, 30), h: e.getBoundingClientRect().height })).filter((x) => x.h < parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--target')) * 16 - 0.5)
	);
	expect(small, 'targets under 44 px').toEqual([]);
}

test.describe('Builds tab: an image service', () => {
	test('empty state with a hint and a docs link; the form validates, then switches the service to git', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27' });
		await signIn(page, server, admin);
		await openBuilds(page, server);
		const empty = page.getByTestId('source-empty');
		await expect(empty).toContainText('This service deploys the image nginx:1.27.');
		await expect(empty.getByRole('link', { name: /Read about git builds/ })).toHaveAttribute('href', /^https:\/\//);
		await expect(page.getByTestId('card-builds')).toHaveCount(0);
		await expect(page.getByTestId('card-webhook')).toHaveCount(0);
		await expectNoAxeViolations(page, 'builds tab, image service');
		await noHScroll(page);

		await empty.getByRole('button', { name: 'Build from a git repository' }).click();
		await expect(page.getByLabel('Branch')).toHaveValue('main');
		await expect(page.getByLabel('Repository address')).toHaveAccessibleDescription(/Only https/);
		await expectTargets(page, page.getByTestId('card-source'));
		await page.getByLabel('Repository address').fill('http://github.com/example/app');
		await page.getByRole('button', { name: 'Save and build from git' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '1 problem. Nothing was saved.' })).toBeFocused();
		await expect(page.getByLabel('Repository address')).toHaveAttribute('aria-invalid', 'true');
		// GitHub App is not connected: its radio is disabled and says why; no token is stored: the choice says so.
		await expect(page.getByRole('radio', { name: 'The GitHub App' })).toBeDisabled();
		await expect(page.getByRole('radio', { name: 'The GitHub App' })).toHaveAccessibleDescription(/not connected/);
		await page.getByRole('radio', { name: 'A stored git token' }).check();
		await page.getByRole('button', { name: 'Save and build from git' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '2 problems. Nothing was saved.' })).toBeVisible();
		await expectNoAxeViolations(page, 'builds tab, git form with errors');

		await page.getByRole('radio', { name: 'Public repository, no sign-in' }).check();
		await page.getByLabel('Repository address').fill(REPO);
		await page.getByLabel('Context folder (optional)').fill('app');
		await expireStepUp(server);
		await page.getByRole('button', { name: 'Save and build from git' }).click();
		await stepUpWith(page, admin, 'to change the git source of shop/web');
		await expect(page.getByRole('status').filter({ hasText: 'Git source saved.' })).toBeVisible();
		await expect(page.getByTestId('git-repo')).toHaveText(REPO);
		await expect(page.getByTestId('git-auto')).toContainText('On');
		await expect(page.getByTestId('card-source')).toContainText('app');
		await expect(page.getByTestId('builds-empty')).toContainText('No build has run yet.');
		await expect(page.getByTestId('card-webhook')).toBeVisible();
		await expectNoAxeViolations(page, 'builds tab, git service without builds');
	});
});

test.describe('Builds tab: an app built from an uploaded folder', () => {
	test('its builds, reason and log show without a git source, and Deploy offers no image to change', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'web', image: 'serverdock.invalid/pending:none' });
		seedBuild(server, 1, { status: 'failed', reason: 'there is no such file', log: 'step 1\n' });
		server.sql("UPDATE builds SET source = 'upload', ref = 'upload'");
		await signIn(page, server, admin);
		await openBuilds(page, server);
		await expect(page.getByTestId('source-empty')).toContainText('built here from a folder sent with serverdock up');
		const card = page.getByTestId('card-builds');
		await expect(card).toContainText('Uploaded folder');
		await expect(card).not.toContainText('Not fetched');
		await expect(card.getByRole('button', { name: 'Build now' })).toHaveCount(0);
		await card.getByRole('button', { name: /Build #1/ }).click();
		const detail = page.getByTestId('build-detail');
		await expect(detail.getByTestId('build-reason')).toContainText('there is no such file');
		await expect(detail).toContainText('Run serverdock up again');
		await expect(detail).toContainText('step 1');
		await expect(page.getByTestId('card-webhook')).toHaveCount(0);
		await expectNoAxeViolations(page, 'builds tab, uploaded app');
		await noHScroll(page);

		// before the first build nothing can be deployed, and no placeholder shows as an image
		await page.getByRole('button', { name: 'Deploy', exact: true }).first().click();
		await expect(page.getByRole('status').filter({ hasText: 'Nothing to deploy: no upload has built yet.' })).toBeVisible();
		await page.goto(`${server.baseURL}/services/${REF}`);
		await expect(page.getByText('No upload has built yet. Run serverdock up in')).toBeVisible();
		await expect(page.getByText('Built from an upload')).toBeVisible();
		await page.goto(`${server.baseURL}/services/${REF}/settings`);
		await expect(page.getByLabel('Image', { exact: true })).toHaveValue('');
		await page.goto(`${server.baseURL}/services`);
		await expect(page.getByText('Uploaded folder').locator('visible=true').first()).toBeVisible();
		await expect(page.getByText('serverdock.invalid')).toHaveCount(0);

		server.sql("UPDATE services SET image_ref = 'serverdock.invalid/shop/web:b2' WHERE name = 'web'");
		await page.goto(`${server.baseURL}/services/${REF}`);
		await page.getByRole('button', { name: 'Deploy', exact: true }).first().click();
		const ask = dialog(page, `Deploy ${REF}?`);
		await expect(ask).toContainText('Nothing is pulled');
		await expect(ask.getByRole('textbox')).toHaveCount(0);
	});
});

test.describe('Builds tab: a git service', () => {
	test('Build now queues a build; without Docker it waits, says so by its word, and Cancel stops it', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await letTheAccountAge();
		await createGit(page, server);
		await openBuilds(page, server);
		await expect(page.getByTestId('git-repo')).toHaveText(REPO);
		await expect(page.getByTestId('card-source')).toContainText('Public repository, no sign-in');
		await expect(page.getByTestId('builds-empty')).toBeVisible();
		await expect(page.getByTestId('builds-empty').getByRole('link', { name: /Read about git builds/ })).toHaveAttribute('href', /^https:\/\//);
		await expectNoAxeViolations(page, 'builds tab, git service');

		await page.getByRole('button', { name: 'Build now' }).click();
		await expect(page.getByRole('status').filter({ hasText: /Build #1 queued/ })).toBeVisible();
		const detail = page.getByTestId('build-detail');
		await expect(detail).toContainText('○ Queued');
		await expect(detail).toContainText('Not started');
		await expect(detail).toContainText('Not fetched');
		await expect(page.getByTestId('build-log-live')).toBeVisible();
		await expectNoAxeViolations(page, 'builds tab, queued build');
		await expectTargets(page, page.getByTestId('card-builds'));
		await noHScroll(page);

		await detail.getByRole('button', { name: 'Cancel build #1' }).click();
		const d = dialog(page, 'Cancel build #1?');
		await d.getByRole('button', { name: 'Cancel', exact: true }).click(); // default focus: Cancel keeps the build
		await expect(detail).toContainText('○ Queued');
		await detail.getByRole('button', { name: 'Cancel build #1' }).click();
		await d.getByRole('button', { name: 'Cancel build' }).click();
		await expect(page.getByRole('status').filter({ hasText: /Build #1 (cancelled|is stopping)/ })).toBeVisible();
		await expect(page.getByTestId('card-builds').locator('[data-row="1"]:visible')).toContainText('Cancelled');
		await expect(detail.getByRole('button', { name: /Cancel build/ })).toHaveCount(0);
	});

	test('a failed build: state word, honest reason, commit and log; nothing polls once it is over', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await createGit(page, server);
		seedBuild(server, 1, { status: 'failed', stage: 'build', reasonCode: 'build_failed', reason: 'the Dockerfile has no FROM line', log: 'step 1/3: COPY . .\nerror: no FROM line\n' });
		seedBuild(server, 2, { status: 'succeeded', stage: 'deploy', commit: 'a'.repeat(40), trigger: 'webhook' });
		await openBuilds(page, server);
		const rows = page.getByTestId('card-builds').locator('[data-row]:visible');
		await expect(rows).toHaveCount(2);
		await expect(rows.nth(0)).toContainText('Succeeded');
		await expect(rows.nth(0)).toContainText('aaaaaaa');
		await expect(rows.nth(0)).toContainText('Webhook');
		await expect(rows.nth(1)).toContainText('Failed');
		await expect(rows.nth(1)).toContainText('Not fetched');
		await rows.nth(1).getByRole('button', { name: /Build #1/ }).click();
		const reason = page.getByTestId('build-reason');
		await expect(reason).toContainText('the Dockerfile has no FROM line');
		await expect(page.getByTestId('built-with')).toHaveText('Dockerfile');
		const log = page.getByTestId('build-log');
		await expect(log).toContainText('error: no FROM line');
		await expect(log).toHaveAttribute('tabindex', '0');
		await expect(log).toHaveAccessibleName('Build #1');
		await expect(page.getByTestId('build-log-live')).toHaveCount(0);
		// The selected row says it in words; follow is a toggle with one name; a skip link passes the log.
		await expect(rows.nth(1).getByRole('button', { name: /Build #1/ })).toContainText('(open)');
		const follow = page.getByTestId('build-log-follow');
		await expect(follow).toHaveAccessibleName('Follow the log');
		await expect(follow).toHaveAttribute('aria-pressed', 'true');
		await follow.click();
		await expect(follow).toHaveAttribute('aria-pressed', 'false');
		await expect(follow).toBeFocused();
		const skip = page.getByTestId('build-log-skip');
		await skip.focus();
		await expect(skip).toBeVisible();
		await page.keyboard.press('Enter');
		await expect(page.getByTestId('build-log-after')).toBeFocused();
		await expectNoAxeViolations(page, 'builds tab, failed build');
		await noHScroll(page);
		await expectTargets(page, page.getByTestId('card-builds'));
		const reqs = countApiRequests(page);
		await page.waitForTimeout(2500);
		expect(reqs.seen, 'no requests while idle').toEqual([]);
	});

	test('a running build: its log is asked for every second only while live; the end is said once', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await createGit(page, server);
		seedBuild(server, 1, { status: 'running', stage: 'build' }); // no stored log yet: the server says live
		await openBuilds(page, server);
		const reqs = countApiRequests(page);
		await page.getByTestId('card-builds').locator('[data-row="1"]:visible').getByRole('button', { name: /Build #1/ }).click();
		await expect(page.getByTestId('build-log')).toContainText('(no output yet)');
		await expect(page.getByTestId('build-detail')).toContainText('building');
		await expect.poll(() => reqs.seen.filter((u) => u.endsWith('/builds.log')).length, { timeout: 8000 }).toBeGreaterThanOrEqual(3);
		await expectNoAxeViolations(page, 'builds tab, running build');
		// The build ends: the polling stops and the page says so, once.
		server.sql("INSERT INTO build_logs (build_id, log, truncated) SELECT id, 'step 1/3: FROM node' || char(10) || 'error: stopped', 0 FROM builds WHERE number = 1");
		server.sql("UPDATE builds SET status = 'failed', reason = 'the build was stopped by the test', finished_at = '2026-11-20T14:09:00.000Z' WHERE number = 1");
		await expect(page.getByRole('status').filter({ hasText: 'Build #1 failed. the build was stopped by the test' })).toBeVisible({ timeout: 8000 });
		await expect(page.getByTestId('card-builds').locator('[data-row="1"]:visible')).toContainText('Failed');
		await expect(page.getByTestId('build-log-live')).toHaveCount(0);
		await expect(page.getByTestId('build-log')).toContainText('error: stopped');
		reqs.reset();
		await page.waitForTimeout(2500);
		expect(reqs.seen.filter((u) => u.endsWith('/builds.log'))).toEqual([]);
	});

	test('the page-level Deploy builds a git service instead of pulling an image', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await letTheAccountAge();
		await createGit(page, server);
		await openBuilds(page, server);
		const sent: string[] = [];
		page.on('request', (r) => {
			if (r.url().includes('/api/v1/actions/')) sent.push(new URL(r.url()).pathname.split('/').pop()!);
		});
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const d = dialog(page, 'Build and deploy shop/web?');
		await expect(d).toContainText('Builds the newest commit of main');
		await d.getByRole('button', { name: 'Build and deploy' }).click();
		await expect(page.getByRole('status').filter({ hasText: /Build #1 queued/ })).toBeVisible();
		expect(sent).toContain('builds.start');
		expect(sent).not.toContain('services.deploy');
	});

	test('edit the source with a stored token; switch back to an image', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await callAction(page, server, 'git_tokens.set', { name: 'gh-read', host: 'github.com', username: 'x-access-token', token: 'tok-12345678' });
		await createGit(page, server);
		await openBuilds(page, server);
		await page.getByRole('button', { name: 'Edit source' }).click();
		await expect(page.getByLabel('Repository address')).toBeFocused();
		await page.getByRole('button', { name: 'Cancel' }).click();
		await expect(page.getByRole('button', { name: 'Edit source' })).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(page.getByLabel('Repository address')).toBeFocused();
		await expect(page.getByLabel('Repository address')).toHaveValue(REPO);
		await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
		await noHScroll(page);
		await page.evaluate(() => (document.documentElement.style.fontSize = ''));
		await page.getByRole('radio', { name: 'A stored git token' }).check();
		await page.getByLabel('Git token', { exact: true }).selectOption('gh-read');
		await page.getByLabel('Build automatically').uncheck();
		await page.getByRole('radio', { name: 'Railpack (no Dockerfile needed)' }).check();
		await expect(page.getByLabel('Dockerfile (optional)')).toHaveCount(0);
		await expectNoAxeViolations(page, 'builds tab, edit source');
		await expect(page.getByTestId('token-warning')).toContainText('read-only token');
		await expireStepUp(server);
		await page.getByRole('button', { name: 'Save source' }).click();
		await stepUpWith(page, admin, 'to change the git source of shop/web');
		await expect(page.getByRole('status').filter({ hasText: 'Git source saved. It applies to the next build.' })).toBeVisible();
		await expect(page.getByTestId('card-source')).toContainText('Git token gh-read');
		await expect(page.getByTestId('git-auto')).toContainText('Off');
		await expect(page.getByTestId('git-method')).toHaveText('Railpack (no Dockerfile needed)');
		await expect(page.getByTestId('builds-run-on')).toContainText('This server');
		await page.getByRole('button', { name: 'Build in GitHub Actions' }).click();
		await expect(page.getByTestId('ci-needs-dockerfile')).toContainText('needs a Dockerfile');
		await expect(page.getByTestId('card-source').getByText('tok-12345678')).toHaveCount(0);

		await page.getByRole('button', { name: 'Switch to an image' }).click();
		const d = dialog(page, 'Switch shop/web to an image');
		await d.getByLabel('Image').fill('nginx:1.27');
		await d.getByRole('button', { name: 'Switch to this image' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'now deploys nginx:1.27' })).toBeVisible();
		await expect(page.getByTestId('source-empty')).toBeVisible();
	});
});

test.describe('Builds tab: the webhook', () => {
	test('create needs a fresh code, shows the secret once, replace and delete', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await createGit(page, server);
		await openBuilds(page, server);
		const card = page.getByTestId('card-webhook');
		await expect(card).toContainText('No webhook yet.');
		await expectNoAxeViolations(page, 'webhook card, none');

		await expireStepUp(server);
		await card.getByRole('button', { name: 'Create webhook' }).click();
		const step = dialog(page, 'Confirm it is you');
		await expect(step).toContainText('to create the webhook of shop/web');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Create webhook' }).click();
		const secret = page.getByTestId('webhook-secret');
		await expect(secret).toBeVisible();
		await expect(secret).toContainText('You will not see this again');
		const text = (await secret.locator('code').innerText()).trim();
		expect(text.length).toBeGreaterThanOrEqual(20);
		const url = await page.getByTestId('webhook-url').innerText();
		expect(url).toBe(`${server.baseURL}${new URL(url).pathname}`);
		await expect(card).toContainText('X-ServerDock-Signature');
		await expect(card).toContainText('Never used');
		await expectNoAxeViolations(page, 'webhook card, secret shown');
		await noHScroll(page);
		await secret.getByRole('button', { name: 'I have saved it, hide it' }).click();
		await expect(secret).toHaveCount(0);
		await page.reload();
		await expect(page.getByTestId('webhook-url')).toHaveText(url);
		await expect(page.getByText(text)).toHaveCount(0);

		// Replace: confirms first (the code just given is still fresh, so no second code), and the new secret differs.
		await card.getByRole('button', { name: 'Replace webhook' }).click();
		await dialog(page, 'Replace the webhook of shop/web?').getByRole('button', { name: 'Replace webhook' }).click();
		await expect(page.getByTestId('webhook-secret').locator('code')).not.toHaveText(text);

		await card.getByRole('button', { name: 'Delete webhook' }).click();
		await dialog(page, 'Delete the webhook of shop/web?').getByRole('button', { name: 'Delete webhook' }).click();
		await expect(card).toContainText('No webhook yet.');
		await expect(page.getByTestId('webhook-secret')).toHaveCount(0);
	});
});

test.describe('Builds tab: other git hosts', () => {
	test('commit statuses with their own token, and a webhook for one provider', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await callAction(page, server, 'git_tokens.set', { name: 'gitea-write', host: 'git.example.com', username: 'bot', token: 'tok-12345678' });
		await createGit(page, server, { git: { repo_url: 'https://git.example.com/acme/app', branch: 'main' } });
		await openBuilds(page, server);
		await page.getByRole('button', { name: 'Edit source' }).click();
		await page.getByLabel('Commit statuses').selectOption('bitbucket');
		await expect(page.getByLabel('Commit statuses')).toHaveAccessibleDescription(/only when the panel has its own domain/);
		await page.getByLabel('Commit statuses').selectOption('gitea');
		await expect(page.getByLabel('Status token')).toHaveAccessibleDescription(/different token from the one that fetches/);
		// The token that fetches is not offered for the statuses.
		await page.getByRole('radio', { name: 'A stored git token' }).check();
		await page.getByLabel('Git token', { exact: true }).selectOption('gitea-write');
		await expect(page.getByLabel('Status token').getByRole('option', { name: /gitea-write/ })).toHaveCount(0);
		await page.getByRole('radio', { name: 'Public repository, no sign-in' }).check();
		await page.getByRole('button', { name: 'Save source' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '1 problem. Nothing was saved.' })).toBeFocused();
		await expect(page.getByLabel('Status token')).toHaveAttribute('aria-invalid', 'true');
		await expectNoAxeViolations(page, 'builds tab, status token missing');
		await noHScroll(page);
		await expectTargets(page, page.getByTestId('card-source'));
		await page.getByLabel('Status token').selectOption('gitea-write');
		await expireStepUp(server);
		await page.getByRole('button', { name: 'Save source' }).click();
		await stepUpWith(page, admin, 'to change the git source of shop/web');
		await expect(page.getByTestId('git-statuses')).toHaveText('Gitea or Forgejo, with token gitea-write');

		const card = page.getByTestId('card-webhook');
		await card.getByLabel('Who calls it').selectOption('gitlab');
		await card.getByRole('button', { name: 'Create webhook' }).click();
		await expect(page.getByTestId('webhook-secret')).toBeVisible(); // the code above is still fresh
		await expect(card.getByTestId('webhook-provider')).toHaveText('GitLab');
		await expect(card).toContainText('Secret token');
		await expect(card).not.toContainText('X-ServerDock-Signature');
		await expectNoAxeViolations(page, 'webhook card, GitLab');
		await noHScroll(page);
		await expectTargets(page, card);
	});
});

test.describe('Settings > Builds', () => {
	test('limits: read-only builder image, validation, and a saved round trip', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/builds`);
		await expect(page.getByRole('heading', { name: 'Builds', level: 1 })).toBeVisible();
		await expectSettingsCrumb(page, 'Builds');
		await expect(page.getByTestId('builder-image')).toContainText('buildkit');
		await expect(page.getByLabel('Memory (MB)')).toHaveValue('1024');
		await expect(page.getByLabel('CPU (CPUs)')).toHaveValue('1');
		await expect(page.getByLabel('Build cache cap (MB)')).toHaveValue('5120');
		// Builds at once is fixed at 1: shown with its reason, not a field.
		await expect(page.getByTestId('build-concurrency')).toContainText('1 One running slot is shared by builds, backups, restores and housekeeping, so a worker always stays free for deploys.');
		await expect(page.getByLabel('Builds at once')).toHaveCount(0);
		await expect(page.getByLabel('Longest build (seconds)')).toHaveValue('1800');
		await expectNoAxeViolations(page, 'settings builds');
		await noHScroll(page);
		await expectTargets(page, page.getByTestId('card-limits'));

		await page.getByLabel('Memory (MB)').fill('100');
		await page.getByLabel('Longest build (seconds)').fill('10');
		await page.getByRole('button', { name: 'Save limits' }).click();
		await expect(page.getByRole('alert').filter({ hasText: '2 problems. Nothing was saved.' })).toBeFocused();
		await expect(page.getByLabel('Memory (MB)')).toHaveAttribute('aria-invalid', 'true');
		await expectNoAxeViolations(page, 'settings builds, errors');

		await page.getByLabel('Memory (MB)').fill('2048');
		await page.getByLabel('CPU (CPUs)').fill('0.5');
		await page.getByLabel('Longest build (seconds)').fill('900');
		await page.getByRole('button', { name: 'Save limits' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. The limits apply to the next build.' })).toBeVisible();
		await page.reload();
		await expect(page.getByLabel('Memory (MB)')).toHaveValue('2048');
		await expect(page.getByLabel('CPU (CPUs)')).toHaveValue('0.5');
		await expect(page.getByLabel('Longest build (seconds)')).toHaveValue('900');
	});

	test('builder servers: none yet, then a choice by keyboard that the server refuses honestly, at 320 px', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/builds`);
		const card = page.getByTestId('card-builders');
		await expect(card.getByTestId('builders-empty')).toContainText('No other servers yet: builds run on this server.');
		await expect(card).toContainText('A folder you send is built on this server.');
		await expect(card).toContainText('controls every image it builds');
		await expect(card.locator('code')).toHaveText('serverdock-agent builder on');

		// An enrolled server that is not connected: it can be chosen, and the save says why not.
		server.sql(`INSERT INTO servers (name, state, cert_serial, cert_sha256, created_at, updated_at, info_json)
			VALUES ('box', 'enrolled', '1', 'x', '2026-11-20T14:00:00Z', '2026-11-20T14:00:00Z', '{"arch":"arm64","caps":["deploy/1","image/1","build/1"],"builder":{"memory_mb":4096,"cpus_milli":2000,"cache_mb":10240}}')`);
		await page.reload();
		const pick = card.getByLabel('Builder for arm64');
		await expect(pick).toHaveValue('');
		await expect(pick.locator('option')).toHaveText(['None chosen', 'box (arm64, builder on, not connected)']);
		await expectNoAxeViolations(page, 'settings builds, builder servers');
		await expectTargets(page, card);
		await page.setViewportSize({ width: 320, height: 800 });
		await noHScroll(page);
		await pick.focus();
		await page.keyboard.press('ArrowDown');
		await expect(pick).toHaveValue('box');
		await expect(card.getByText('Chosen: box (arm64, builder on, not connected).')).toBeVisible();
		await card.getByRole('button', { name: 'Save builders' }).press('Enter');
		await expect(page.getByRole('alert').filter({ hasText: 'box cannot be the builder now' })).toBeFocused();
		await expect(page.getByRole('link', { name: 'Builder for arm64: box' })).toBeVisible();
		await expect(pick).toHaveAttribute('aria-invalid', 'true');
		await page.reload();
		await expect(card.getByLabel('Builder for arm64')).toHaveValue('');

		await page.goto(`${server.baseURL}/servers/box`);
		await expect(page.getByTestId('server-builder')).toHaveText('On when last read. It is not connected, so a build for it fails.');
		await noHScroll(page);
		await expectNoAxeViolations(page, 'server page, a builder');
	});

	test('a second try keeps what was changed and not saved', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		server.sql(`INSERT INTO servers (name, state, cert_serial, cert_sha256, created_at, updated_at, info_json)
			VALUES ('box', 'enrolled', '1', 'x', '2026-11-20T14:00:00Z', '2026-11-20T14:00:00Z', '{"arch":"arm64","caps":["build/1"]}')`);
		let asked = 0;
		await page.route('**/api/v1/actions/github.status', (r) => (asked++ ? r.continue() : r.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'internal', message: 'GitHub could not be asked' } }) })));
		await page.goto(`${server.baseURL}/settings/builds`);
		const pick = page.getByLabel('Builder for arm64');
		await expect(page.getByTestId('builds-load-error')).toBeVisible();
		await expect(page.getByLabel('Memory (MB)')).toHaveValue('1024');
		await page.getByLabel('Memory (MB)').fill('2048');
		await pick.selectOption('box');
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByTestId('builds-load-error')).toHaveCount(0);
		await expect(page.getByLabel('Memory (MB)')).toHaveValue('2048');
		await expect(pick).toHaveValue('box');
		await expect(page.getByLabel('CPU (CPUs)')).toHaveValue('1');
	});

	test('git tokens: empty state, add, replace without showing it, delete; the token is never shown', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/builds`);
		const card = page.getByTestId('card-tokens');
		await expect(card.getByTestId('tokens-empty')).toContainText('No git tokens yet.');
		await expect(card.getByRole('link', { name: /Read about git tokens/ })).toHaveAttribute('href', /^https:\/\//);
		await card.getByRole('button', { name: 'Add token' }).click();
		const token = page.getByLabel('Token', { exact: true });
		await expect(token).toHaveAttribute('type', 'password');
		await page.getByRole('button', { name: 'Add token' }).last().click();
		await expect(page.getByRole('alert').filter({ hasText: /problems?\. Nothing was saved\./ })).toBeFocused();
		await expectNoAxeViolations(page, 'git token form with errors');
		await page.getByLabel('Name', { exact: true }).fill('gh-read');
		await page.getByLabel('Git host').fill('github.com');
		await page.getByLabel('User name').fill('x-access-token');
		await token.fill('secret-token-1');
		await page.getByRole('button', { name: 'Add token' }).last().click();
		await expect(page.getByRole('status').filter({ hasText: 'Added the token gh-read. It is sent only to github.com.' })).toBeVisible();
		const row = card.locator('[data-row="gh-read"]:visible');
		await expect(row).toContainText('github.com');
		await expect(row).toContainText('Saved');
		await expect(row).toContainText('0 services');
		await expect(page.getByText('secret-token-1')).toHaveCount(0);
		await expectNoAxeViolations(page, 'git tokens table');
		await noHScroll(page);
		await expectTargets(page, card);

		await row.getByRole('button', { name: /Edit/ }).click();
		await expect(page.getByLabel('Name', { exact: true })).toHaveAttribute('readonly', '');
		await expect(page.getByLabel('Token', { exact: true })).toHaveCount(0); // kept unless replaced
		await page.getByLabel('User name').fill('oauth2');
		await page.getByRole('button', { name: 'Save changes' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved the token gh-read.' })).toBeVisible();
		await expect(card.locator('[data-row="gh-read"]:visible')).toContainText('oauth2');

		await card.locator('[data-row="gh-read"]:visible').getByRole('button', { name: /Delete/ }).click();
		await dialog(page, 'Delete the token gh-read?').getByRole('button', { name: 'Delete gh-read' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Deleted the token gh-read.' })).toBeVisible();
		await expect(card.getByTestId('tokens-empty')).toBeVisible();
	});

	test('GitHub App: not connected; Connect posts the manifest to GitHub; the server refusal is shown honestly', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		// GitHub itself is never reached: its address is answered here, and the posted form is read.
		let posted = '';
		await page.route('https://github.com/**', (r) => {
			posted = r.request().postData() ?? '';
			return r.fulfill({ status: 200, contentType: 'text/html', body: '<!doctype html><title>GitHub stub</title><p>stub</p>' });
		});
		await page.goto(`${server.baseURL}/settings/builds`);
		const card = page.getByTestId('card-github');
		await expect(card.getByTestId('github-empty')).toContainText('Not connected.');
		await expect(card.getByRole('link', { name: /Read about git builds/ })).toHaveAttribute('href', /^https:\/\//);
		await expectNoAxeViolations(page, 'github app, not connected');
		await card.getByLabel('GitHub organization (optional)').fill('not valid!');
		await card.getByRole('button', { name: 'Connect GitHub' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'The organization is not a GitHub name.' })).toBeFocused();
		await card.getByLabel('GitHub organization (optional)').fill('');
		// The suite reaches the panel by IP address, which github.manifest refuses (GitHub
		// must reach the panel by its domain name): the refusal is shown and nothing is posted.
		await card.getByRole('button', { name: 'Connect GitHub' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'open the panel on its domain name' })).toBeFocused();
		expect(posted).toBe('');
		// With the panel on a domain the action answers a manifest; the page posts it to GitHub.
		const manifest = JSON.stringify({ name: 'ServerDock', url: 'https://panel.example.com', redirect_url: 'https://panel.example.com/settings/builds' });
		await page.route('**/api/v1/actions/github.manifest', (r) =>
			r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { post_url: 'https://github.com/settings/apps/new?state=s', manifest } }) })
		);
		await card.getByRole('button', { name: 'Connect GitHub' }).click();
		await expect.poll(() => posted, { timeout: 10_000 }).toContain('manifest=');
		expect(decodeURIComponent(posted.replace(/\+/g, ' '))).toContain('"redirect_url"');
	});

	test('GitHub App: a refusal of github.manifest is shown as the server worded it', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await mockActionError(page, 'github.manifest', 400, 'invalid_input', 'open the panel on its domain name (https) first: GitHub needs an address it can send you back to');
		await page.goto(`${server.baseURL}/settings/builds`);
		await page.getByTestId('card-github').getByRole('button', { name: 'Connect GitHub' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'Could not start:' });
		await expect(alert).toBeFocused();
		await expect(alert).toContainText('open the panel on its domain name');
		await expectNoAxeViolations(page, 'github app, refusal');
	});

	test('GitHub App: a return with a code is finished once and the address is cleaned', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const calls: string[] = [];
		await page.route('**/api/v1/actions/github.complete', (r) => {
			calls.push(r.request().postData() ?? '');
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { connected: true, app_id: 7, slug: 'serverdock-test', html_url: 'https://github.com/apps/serverdock-test', install_url: 'https://github.com/apps/serverdock-test/installations/new', created_at: '2026-11-20T14:02:00.000Z' } }) });
		});
		await page.goto(`${server.baseURL}/settings/builds?code=abc&state=xyz`);
		await expect(page.getByRole('status').filter({ hasText: 'GitHub App serverdock-test connected.' })).toBeVisible();
		expect(new URL(page.url()).search).toBe('');
		expect(calls).toHaveLength(1);
		expect(JSON.parse(calls[0])).toEqual({ code: 'abc', state: 'xyz' });
		const card = page.getByTestId('card-github');
		await expect(card.getByTestId('github-connected')).toContainText('Connected');
		await expect(card.getByRole('link', { name: /serverdock-test on GitHub/ })).toHaveAttribute('href', 'https://github.com/apps/serverdock-test');
		await expect(card.getByRole('link', { name: /Install the app/ })).toBeVisible();
		await expectNoAxeViolations(page, 'github app, connected');
		await page.reload();
		await expect(page.getByTestId('github-empty')).toBeVisible(); // github.status is the real one: the mocked connection was not stored
		expect(calls).toHaveLength(1); // the address was cleaned: a reload does not finish it again
	});

	test('GitHub App: a refused return says so and the address is cleaned', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/builds?code=abc&state=xyz`);
		await expect(page.getByRole('alert').filter({ hasText: 'The GitHub App was not connected:' })).toBeVisible();
		expect(new URL(page.url()).search).toBe('');
		await expectNoAxeViolations(page, 'github app, refused return');
	});

	test('at 390 px the tables become cards and nothing scrolls sideways', async ({ page, server, admin }) => {
		test.skip(!isPhone(page), 'phone layout only');
		await signIn(page, server, admin);
		await callAction(page, server, 'git_tokens.set', { name: 'gh-read', host: 'github.com', username: 'x-access-token', token: 'tok-12345678' });
		await page.goto(`${server.baseURL}/settings/builds`);
		await expect(page.getByTestId('card-tokens').locator('li[data-row="gh-read"]')).toBeVisible();
		await noHScroll(page);
		await expectNoAxeViolations(page, 'settings builds, phone');
	});
});
