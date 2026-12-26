import AxeBuilder from '@axe-core/playwright';
import type { Page } from '@playwright/test';
import { AXE_TAGS, callAction, expect, expectNoAxeViolations, expireStepUp, letTheAccountAge, nextCode, signIn, target, test, expectDialogStart } from './fixtures';
import { mockAction, mockActionError, seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0039, D: environments and promotion in the panel. Without Docker a queued deploy or delete does not finish; what
// is checked here is what the person reads, where focus goes and what was saved.
test.use({ storageState: { cookies: [], origins: [] } });

// `within`: an open list covers part of the page on purpose, so axe reads the list only; the page under it is read closed.
async function sound(page: Page, what: string, within?: string) {
	if (within) expect((await new AxeBuilder({ page }).include(within).withTags(AXE_TAGS).analyze()).violations, `axe violations on ${what}`).toEqual([]);
	else await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
	const small = await page.locator('main button:visible, main select:visible, main input:not([type=radio]):not([type=checkbox]):visible, main .actions a:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}

const slow = { timeout: 20_000 };
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]');
const live = [{ number: 1, live: true, wasLive: true }];

/** Makes a seeded project the environment `name` of `of`. */
const environment = (server: TestServer, project: string, name: string, of: string) => server.sql('UPDATE projects SET environment = ?, environment_of = ? WHERE name = ?', name, of, project);

/** Gives the live deploy what a real one recorded: the whole snapshot and the image id. */
function real(server: TestServer, service: number, image: string) {
	server.sql(
		`INSERT INTO deploys(service_id, number, kind, snapshot_json, image_id, status, committed_at, actor_kind, actor_id, created_at, finished_at) VALUES (?, 5, 'deploy', ?, ?, 'succeeded', 'x', 'user', '1', '2026-12-01T09:00:00.000Z', '2026-12-01T09:00:05.000Z')`,
		service,
		JSON.stringify({ v: 1, image_ref: image, container_port: 8080, health: { kind: 'tcp', timeout_s: 60, passes: 3 }, strategy: 'blue_green', drain_s: 10, stop_grace_s: 10 }),
		`sha256:${'a'.repeat(64)}`
	);
	server.sql('UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ? AND number = 5) WHERE id = ?', service, service);
}

/** shop (web, cache) and shop-staging (web with a newer image, cache), staging being an environment of shop. */
function shop(server: TestServer) {
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, deploys: live });
	seedService(server, { project: 'shop', name: 'cache', image: 'redis:7', deploys: live });
	real(server, seedService(server, { project: 'shop-staging', name: 'web', image: 'nginx:1.28', containerPort: 8080 }), 'nginx:1.28');
	real(server, seedService(server, { project: 'shop-staging', name: 'cache', image: 'nginx:1.28', containerPort: 8080 }), 'nginx:1.28');
	environment(server, 'shop-staging', 'staging', 'shop');
}

async function open(page: Page, server: TestServer, admin: Admin, path = '/services/environments?project=shop') {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}${path}`);
}

const table = (page: Page) => page.getByTestId('envs');
/** The visible rendering of the table: a table, or cards when it does not fit. */
const promoteButton = (page: Page, ref: string) => table(page).getByRole('button', { name: `Promote to production… ${ref}` });

test('Services lists the environments after their project, and links to them', async ({ page, server, admin }) => {
	shop(server);
	seedService(server, { project: 'shop-api', name: 'api' });
	await open(page, server, admin, '/services');
	await expect.poll(() => page.locator('details.proj').evaluateAll((els) => els.map((e) => e.getAttribute('data-project')))).toEqual(['shop', 'shop-staging', 'shop-api']);
	const staging = page.locator('details[data-project="shop-staging"]');
	await expect(staging.locator('summary')).toContainText('staging of shop');
	await expect(page.getByRole('link', { name: /Clone project/ })).toHaveCount(0);
	await sound(page, 'the services list with environments');
	await staging.getByRole('link', { name: 'Environments of shop, from shop-staging' }).click();
	await expect(page).toHaveURL(/\/services\/environments\?project=shop$/);
	await expect(page.getByRole('heading', { level: 1, name: 'Environments of shop' })).toBeFocused();
});

test('The table shows what runs where, and a database is never offered for promotion', async ({ page, server, admin }) => {
	shop(server);
	const db = seedService(server, { project: 'shop', name: 'db', image: 'postgres:17', deploys: live });
	const dbs = seedService(server, { project: 'shop-staging', name: 'db', image: 'postgres:17', deploys: live });
	for (const id of [db, dbs]) server.sql("INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', 'app', 'app', 'x')", id);
	seedService(server, { project: 'shop-staging', name: 'mailer', image: 'alpine:3' });
	await open(page, server, admin);
	await expect(table(page)).toContainText('production (shop)');
	await expect(table(page)).toContainText('staging (shop-staging)');
	await expect(table(page)).toContainText('Database: not promoted');
	await expect(table(page)).toContainText('Not in production');
	await expect(promoteButton(page, 'shop-staging/web')).toBeVisible();
	await expect(promoteButton(page, 'shop-staging/db')).toHaveCount(0);
	// Not live, and no production service of that name.
	await expect(promoteButton(page, 'shop-staging/mailer')).toHaveCount(0);
	await sound(page, 'the environments page');
});

test('Add an environment: the name is checked, the new project is named, and the result says what was not copied', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, publicPort: 9000, deploys: live });
	await open(page, server, admin);
	await expect(table(page)).toContainText('shop has only production.');
	await expect(page.getByRole('heading', { name: 'Delete an environment' })).toHaveCount(0);
	await sound(page, 'a project with production only');
	await page.getByRole('link', { name: 'Add an environment…' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Add an environment to shop' })).toBeFocused();
	const name = page.getByLabel('Name of the environment');
	await name.fill('preview');
	await page.getByRole('button', { name: 'Add environment…' }).click();
	await expect(name).toHaveAttribute('aria-invalid', 'true');
	await expect(alert(page)).toContainText('preview is a reserved name.');
	await expect(alert(page)).toBeFocused();
	await sound(page, 'the environment form with an error');

	await name.fill('staging');
	await expect(page.getByTestId('resulting-name')).toHaveText('The new project is called shop-staging.');
	expireStepUp(server);
	await page.getByRole('button', { name: 'Add environment…' }).click();
	const code = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(code).toContainText('to add the staging environment of shop');
	await code.getByRole('textbox').fill(nextCode(admin));
	const go = code.getByRole('button', { name: 'Add' });
	if (await go.isVisible()) await go.click();
	await expect(page.getByRole('heading', { name: 'shop-staging was created' })).toBeFocused();
	await expect(page.locator('main')).toContainText('It is the staging environment of shop.');
	await expect(page.locator('main')).toContainText('public port 9000');
	await sound(page, 'the result of adding an environment');
	expect(server.query("SELECT environment, environment_of FROM projects WHERE name = 'shop-staging'")).toEqual([{ environment: 'staging', environment_of: 'shop' }]);
	await page.getByRole('link', { name: 'See the environments' }).click();
	await expect(table(page)).toContainText('staging (shop-staging)');
});

test('A long project name asks for the new project’s name', async ({ page, server, admin }) => {
	seedService(server, { project: 'customer-facing-shop', name: 'web' });
	await open(page, server, admin, '/services/clone?project=customer-facing-shop&as=environment');
	await page.getByLabel('Name of the environment').fill('integration');
	await expect(page.getByLabel('Name of the new project')).toHaveAccessibleDescription('customer-facing-shop-integration is over 30 characters: give a shorter name.');
	await page.getByRole('button', { name: 'Add environment…' }).click();
	await expect(page.getByLabel('Name of the new project')).toHaveAttribute('aria-invalid', 'true');
	await sound(page, 'the form asking for a project name');
	await page.getByLabel('Name of the new project').fill('shop-int');
	await page.getByRole('button', { name: 'Add environment…' }).click();
	await expect(page.getByRole('heading', { name: 'shop-int was created' })).toBeFocused();
});

test('Use an existing project as an environment', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web' });
	seedService(server, { project: 'shop-copy', name: 'web' });
	seedService(server, { project: 'blog', name: 'web' });
	seedService(server, { project: 'blog-dev', name: 'web' });
	environment(server, 'blog-dev', 'dev', 'blog');
	await open(page, server, admin);
	const project = page.getByLabel('Project', { exact: true });
	// blog has environments and blog-dev is one: neither can be adopted.
	await expect(project.getByRole('option')).toHaveText(['Choose a project', 'shop-copy']);
	const submit = page.getByRole('button', { name: 'Use as environment…' });
	await submit.click();
	await expect(project).toHaveAttribute('aria-invalid', 'true');
	await expect(alert(page)).toContainText('Choose the project.');
	await sound(page, 'the adopt form with errors');

	await project.selectOption('shop-copy');
	await page.getByLabel('Name of the environment').fill('staging');
	await submit.click();
	const ask = page.getByRole('dialog', { name: 'Make shop-copy the staging environment of shop?' });
	await expect(ask).toContainText('Running containers keep the old value until then');
	await expectDialogStart(ask);
	await sound(page, 'the adopt dialog');
	await page.keyboard.press('Escape');
	await expect(submit).toBeFocused();
	await submit.click();
	await ask.getByRole('button', { name: 'Make it an environment' }).click();
	await expect(status(page)).toHaveText('shop-copy is now the staging environment of shop.');
	await expect(status(page)).toBeFocused();
	await expect(page.getByTestId('adopted')).toContainText('redeploy the apps');
	await expect(page.getByTestId('adopted').getByRole('link', { name: 'shop-copy/web' })).toBeVisible();
	await expect(table(page)).toContainText('staging (shop-copy)');
	await sound(page, 'after adopting a project');
});

test('An older agent: the server’s reason is shown, and nothing changes', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web' });
	seedService(server, { project: 'shop-copy', name: 'web' });
	const reason = 'the agent on vps2 is older than this feature: upgrade it on the Servers page, then try again';
	await mockActionError(page, 'environments.set', 409, 'server_agent_old', reason);
	await mockActionError(page, 'environments.create', 409, 'server_agent_old', reason);
	await open(page, server, admin);
	await page.getByLabel('Project', { exact: true }).selectOption('shop-copy');
	await page.getByLabel('Name of the environment').fill('staging');
	await page.getByRole('button', { name: 'Use as environment…' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Make it an environment' }).click();
	await expect(alert(page)).toContainText(reason);
	await expect(alert(page)).toBeFocused();
	await sound(page, 'an old agent');
	await page.goto(`${server.baseURL}/services/clone?project=shop&as=environment`);
	await page.getByLabel('Name of the environment').fill('staging');
	await page.getByRole('button', { name: 'Add environment…' }).click();
	await expect(alert(page)).toContainText(reason);
});

test('Compare names what only one environment has, and no value', async ({ page, server, admin }) => {
	shop(server);
	await letTheAccountAge();
	await signIn(page, server, admin);
	await callAction(page, server, 'services.env_set', { service: 'shop-staging/web', base_version: 0, vars: [{ name: 'MAIL_KEY', value: 'sentinel-value-1234', secret: false }, { name: 'SHARED', value: 'x', secret: false }] });
	await callAction(page, server, 'services.env_set', { service: 'shop/web', base_version: 0, vars: [{ name: 'SHARED', value: 'y', secret: false }] });
	await page.goto(`${server.baseURL}/services/environments?project=shop`);
	await page.getByRole('button', { name: 'Compare' }).click();
	const diff = page.getByTestId('diff');
	await expect(diff).toContainText('Variables only in staging: MAIL_KEY');
	await expect(diff).not.toContainText('SHARED');
	await expect(page.locator('body')).not.toContainText('sentinel-value-1234');
	await expect(status(page)).toContainText('Compared staging with production');
	await sound(page, 'the comparison');
	await page.getByLabel('with').selectOption('shop-staging');
	await expect(diff).toHaveCount(0);
	await page.getByRole('button', { name: 'Compare' }).click();
	await expect(alert(page)).toContainText('Choose two different environments to compare.');
	await expect(page.getByLabel('with')).toHaveAttribute('aria-invalid', 'true');
	await expect(page.getByLabel('with')).toHaveAccessibleDescription('Choose another environment than the first one.');
});

test('Promote from the table: the missing variable is named first, and the same program needs no second question', async ({ page, server, admin }) => {
	test.setTimeout(90_000);
	shop(server);
	await letTheAccountAge();
	await signIn(page, server, admin);
	await callAction(page, server, 'services.env_set', { service: 'shop-staging/web', base_version: 0, vars: [{ name: 'MAIL_KEY', value: 'v', secret: false }] });
	await page.goto(`${server.baseURL}/services/environments?project=shop`);
	const button = promoteButton(page, 'shop-staging/web');
	await button.click();
	const ask = page.getByRole('dialog', { name: 'Promote to shop/web?' });
	await expect(ask).toContainText('production has no variable MAIL_KEY.');
	await expect(ask).toContainText('nginx:1.28 (deploy #5)');
	await expectDialogStart(ask);
	await sound(page, 'the promote dialog with a missing variable');
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(button).toBeFocused();
	await expect(status(page)).toHaveText('Cancelled. Nothing was promoted.');
	await button.click();
	await ask.getByRole('button', { name: 'Promote' }).click();
	await expect(page.getByRole('link', { name: 'Follow deploy #2 of shop/web' })).toBeVisible(slow);
	await expect(status(page)).toContainText('It is not live yet.');
	await expect(page.getByRole('dialog')).toHaveCount(0);
	// The button that was pressed can be far below: focus and the view go to what was just said.
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport();
	await sound(page, 'after a promote');
	expect(server.query("SELECT s.image_ref FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop' AND s.name = 'web'")).toEqual([{ image_ref: 'nginx:1.28' }]);
});

test('Promote another program: the server’s reason, then the acknowledgement', async ({ page, server, admin }) => {
	test.setTimeout(90_000);
	shop(server);
	await open(page, server, admin);
	const cache = "SELECT s.image_ref, (SELECT COUNT(*) FROM deploys d WHERE d.service_id = s.id) AS deploys FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop' AND s.name = 'cache'";
	const ask = async () => {
		await promoteButton(page, 'shop-staging/cache').click();
		await page.getByRole('dialog', { name: 'Promote to shop/cache?' }).getByRole('button', { name: 'Promote' }).click();
		return page.getByRole('dialog', { name: 'Replace the program of shop/cache?' });
	};
	let second = await ask();
	await expect(second).toContainText('is from another image repository than shop/cache: promoting it may replace the program.');
	await expect(second).not.toContainText('ack_other_image');
	await sound(page, 'the second dialog');
	await second.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toHaveText('Cancelled. Nothing was promoted.');
	expect(server.query(cache)).toEqual([{ image_ref: 'redis:7', deploys: 1 }]);
	second = await ask();
	await second.getByRole('button', { name: 'Replace and deploy' }).click();
	await expect(page.getByRole('link', { name: 'Follow deploy #2 of shop/cache' })).toBeVisible(slow);
	expect(server.query(cache)).toEqual([{ image_ref: 'nginx:1.28', deploys: 2 }]);
});

test('A comparison that fails is said in the promote dialog, not taken as nothing missing', async ({ page, server, admin }) => {
	shop(server);
	await mockActionError(page, 'environments.diff', 409, 'conflict', 'the stored names cannot be read');
	await open(page, server, admin);
	await promoteButton(page, 'shop-staging/web').click();
	await expect(page.getByRole('dialog', { name: 'Promote to shop/web?' })).toContainText('could not compare the variable and file names of the two (the stored names cannot be read).');
});

test('The service page: production chosen already, the breadcrumb and SD_ENV name the environment', async ({ page, server, admin }) => {
	shop(server);
	await open(page, server, admin, '/services/shop-staging/web/deploys');
	const card = page.getByRole('region', { name: 'Promote this version' });
	await expect(card.getByLabel('Promote to')).toHaveValue('shop/web');
	await expect(page.getByRole('navigation', { name: 'Breadcrumb' })).toContainText('shop-staging (staging of shop)');
	await sound(page, 'the promote card in staging');
	await page.goto(`${server.baseURL}/services/shop-staging/web/environment`);
	const context = page.locator('main').getByText('Running containers keep the old value until their next deploy.').locator('visible=true');
	await expect(context).toHaveCount(1);
	await expect(context.locator('xpath=..').locator('code')).toHaveText('staging');
	await sound(page, 'SD_ENV on a staging service');
	await page.goto(`${server.baseURL}/services/shop/web/environment`);
	await expect(page.locator('main').getByText('Running containers keep the old value').locator('visible=true').locator('xpath=..').locator('code')).toHaveText('production');
	await page.goto(`${server.baseURL}/services/shop/web/deploys`);
	await expect(page.getByRole('region', { name: 'Promote this version' }).getByLabel('Promote to')).toHaveValue('');
});

test('Delete an environment: the channels are named, the name is typed, and pressing again is safe', async ({ page, server, admin }) => {
	shop(server);
	server.sql("INSERT INTO service_volumes(service_id, kind, name, target, created_at) SELECT s.id, 'volume', 'data', '/data', 'x' FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop-staging' AND s.name = 'web'");
	await mockAction(page, 'notify.list', { channels: [{ name: 'team', projects: ['shop-staging'] }, { name: 'ops', projects: ['shop', 'shop-staging'] }, { name: 'web', apps: ['shop-staging/web'] }, { name: 'all', projects: [] }] });
	await letTheAccountAge();
	await open(page, server, admin);
	const button = page.getByRole('button', { name: 'Delete this environment… staging, shop-staging' });
	await button.click();
	const ask = page.getByRole('dialog', { name: 'Delete the staging environment?' });
	await expect(ask).toContainText('every service of shop-staging: cache, web.');
	await expect(ask).toContainText('web: data, at /data');
	await expect(ask).toContainText('The alert channel team lists only shop-staging: after the delete it gets only the alerts about the server.');
	await expect(ask).toContainText('The alert channel web lists only shop-staging');
	await expect(ask).not.toContainText('every alert');
	await expect(ask).not.toContainText('channel ops');
	await expectDialogStart(ask);
	await sound(page, 'the delete dialog');
	// Ticked, the title changes: the dialog is then found by its role.
	const box = page.getByRole('checkbox', { name: 'Also delete their volumes and data' });
	await box.check();
	await expect(page.getByRole('dialog')).toContainText('The data in the volumes of these services is deleted and cannot be recovered.');
	await box.uncheck();
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await expect(button).toBeFocused();
	await expect(status(page)).toHaveText('Cancelled. Nothing was deleted.');

	await button.click();
	const confirm = ask.getByRole('button', { name: 'Delete shop-staging', exact: true });
	await expect(confirm).toHaveAttribute('aria-disabled', 'true');
	await ask.getByLabel('Type shop-staging to confirm').fill('shop');
	await confirm.click({ force: true });
	await expect(ask).toContainText('Type shop-staging exactly as shown');
	await ask.getByLabel('Type shop-staging to confirm').fill('shop-staging');
	expireStepUp(server);
	await confirm.click();
	const code = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(code).toContainText('to delete shop-staging');
	await code.getByRole('textbox').fill(nextCode(admin));
	const go = code.getByRole('button', { name: 'Delete' });
	if (await go.isVisible()) await go.click();
	await expect(status(page)).toContainText('Delete queued for shop-staging/', slow);
	await expect(status(page)).toBeFocused();
	expect(server.query("SELECT COUNT(*) AS n FROM jobs WHERE kind LIKE '%delete%'")).toEqual([{ n: 2 }]);
	await sound(page, 'after a queued delete');
});

test("An environment's delete sends the volumes listed, the detached ones too, and asks again when there are others", async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	shop(server);
	const volume = (name: string, detached: string | null) =>
		server.sql(
			"INSERT INTO service_volumes(service_id, kind, name, target, read_only, detached_at, created_at) SELECT s.id, 'volume', ?, '/' || ?, 0, ?, 'x' FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'shop-staging' AND s.name = 'web'",
			name,
			name,
			detached
		);
	volume('data', null);
	volume('old', '2026-12-10T08:00:00Z');
	const sent: Record<string, unknown>[] = [];
	await page.route('**/api/v1/actions/environments.delete', (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length > 1) return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { project: 'shop-staging', queued: [] } }) });
		volume('extra', null); // somebody adds one meanwhile
		return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'volumes_changed', message: "The service's volumes are not the ones you were shown" } }) });
	});
	await open(page, server, admin);
	await page.getByRole('button', { name: /^Delete this environment…/ }).click();
	const ask = page.getByRole('dialog');
	const fill = async () => {
		await page.getByRole('checkbox', { name: 'Also delete their volumes and data' }).check();
		await ask.getByLabel('Type shop-staging to confirm').fill('shop-staging');
		await ask.getByRole('button', { name: 'Delete shop-staging and its volumes' }).click();
	};
	await expect(ask).toContainText('web: old, removed from the service earlier');
	await expect(ask).not.toContainText('web: extra');
	await fill();
	await expect(ask).toContainText("The service's volumes are not the ones you were shown");
	await expect(ask).toContainText('web: extra');
	await fill();
	await expect.poll(() => sent.length).toBe(2);
	expect(sent[0]).toMatchObject({ delete_volumes: true, volumes: ['web/data', 'web/old'] });
	expect((sent[1].volumes as string[]).toSorted()).toEqual(['web/data', 'web/extra', 'web/old']);
});

test('A delete that stopped halfway says what was queued and shows what is left', async ({ page, server, admin }) => {
	shop(server);
	const reason = 'queued for delete: shop-staging/web. Delete again for the rest; it stopped because: the server is busy';
	await mockActionError(page, 'environments.delete', 409, 'conflict', reason, 1);
	await open(page, server, admin);
	const button = page.getByRole('button', { name: /^Delete this environment…/ });
	const press = async () => {
		await button.click();
		const ask = page.getByRole('dialog', { name: 'Delete the staging environment?' });
		await ask.getByLabel('Type shop-staging to confirm').fill('shop-staging');
		await ask.getByRole('button', { name: 'Delete shop-staging', exact: true }).click();
	};
	await press();
	await expect(alert(page)).toContainText(reason);
	await expect(alert(page)).toBeFocused();
	await expect(table(page)).toContainText('staging (shop-staging)');
	await expect(button).toBeVisible();
	await sound(page, 'a partial delete');
	// Pressing again after it is gone: done, not an error.
	await mockActionError(page, 'environments.delete', 404, 'not_found', 'no project shop-staging');
	await press();
	await expect(status(page)).toHaveText('shop-staging is already deleted.');
	await expect(alert(page)).toBeEmpty();
});

test('Production deleted: the two ways back, and no promotion', async ({ page, server, admin }) => {
	real(server, seedService(server, { project: 'shop-staging', name: 'web', image: 'nginx:1.28', containerPort: 8080 }), 'nginx:1.28');
	environment(server, 'shop-staging', 'staging', 'shop');
	await open(page, server, admin);
	await expect(page.getByTestId('production-missing')).toContainText('The project shop was deleted: staging is left.');
	await expect(page.getByRole('button', { name: /Promote/ })).toHaveCount(0);
	await expect(page.getByRole('heading', { name: 'Add an environment' })).toHaveCount(0);
	await sound(page, 'production missing');
	await page.getByRole('link', { name: 'Copy shop-staging to the name shop' }).click();
	await expect(page.getByLabel('Name of the new project')).toHaveValue('shop');
});

test('Empty and error states', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/environments`);
	await expect(page.locator('main')).toContainText('Choose the project first');
	await sound(page, 'no project chosen');
	await page.goto(`${server.baseURL}/services/environments?project=nope`);
	await expect(page.locator('main')).toContainText('There is no project called nope.');
	await sound(page, 'an unknown project');
	seedService(server, { project: 'shop', name: 'web' });
	await mockActionError(page, 'environments.get', 409, 'conflict', 'the database is busy', 1);
	await page.goto(`${server.baseURL}/services/environments?project=shop`);
	await expect(alert(page)).toContainText('the database is busy');
	await expect(page.locator('main')).toContainText('Status unknown: could not load the environments.');
	await sound(page, 'a failed load');
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(table(page)).toContainText('production (shop)');
});

test('While a delete is queued nothing of it is promoted, and Refresh says when it did not finish', async ({ page, server, admin }) => {
	shop(server);
	// The queue is faked: the job that would fail is then not there, only what it leaves behind.
	await mockAction(page, 'environments.delete', { project: 'shop-staging', queued: [{ service: 'shop-staging/web' }, { service: 'shop-staging/cache' }] });
	await open(page, server, admin);
	await page.getByRole('button', { name: 'Compare' }).click();
	await expect(page.getByTestId('diff')).toBeVisible();
	await page.getByRole('button', { name: /^Delete this environment…/ }).click();
	const ask = page.getByRole('dialog', { name: 'Delete the staging environment?' });
	await ask.getByLabel('Type shop-staging to confirm').fill('shop-staging');
	await ask.getByRole('button', { name: 'Delete shop-staging', exact: true }).click();
	await expect(status(page)).toContainText('Delete queued for shop-staging/web, shop-staging/cache.');
	await expect(table(page)).toContainText('Delete queued');
	await expect(page.getByRole('button', { name: /Promote to production/ })).toHaveCount(0);
	server.sql("UPDATE services SET needs_attention = 'delete_interrupted' WHERE project_id = (SELECT id FROM projects WHERE name = 'shop-staging')");
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(status(page)).toHaveText('Updated.');
	await expect(table(page)).toContainText('A delete did not finish. Delete again.');
	await expect(table(page)).not.toContainText('Delete queued');
	// An old comparison is not left under "Updated.".
	await expect(page.getByTestId('diff')).toHaveCount(0);
});

test('Names of 30 characters do not make a narrow page scroll sideways', async ({ page, server, admin }) => {
	// No hyphen: nothing offers a place to break.
	const long = `a${'w'.repeat(29)}`;
	const other = `b${'w'.repeat(29)}`;
	seedService(server, { project: long, name: long, image: 'nginx:1.27' });
	seedService(server, { project: other, name: long });
	environment(server, other, 'w'.repeat(20), long);
	await open(page, server, admin, `/services/environments?project=${long}`);
	await expect(table(page)).toBeVisible();
	await sound(page, 'the environments page with long names');
	for (const query of [`project=${long}`, `project=${long}&as=environment`]) {
		await page.goto(`${server.baseURL}/services/clone?${query}`);
		await expect(page.getByRole('heading', { level: 1 })).toContainText(long);
		await sound(page, `the clone form with long names (${query.includes('as=') ? 'environment' : 'clone'})`);
	}
});

test('A reload that fails is not reported as success', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web' });
	seedService(server, { project: 'shop-copy', name: 'web' });
	await open(page, server, admin);
	await page.getByLabel('Project', { exact: true }).selectOption('shop-copy');
	await page.getByLabel('Name of the environment').fill('staging');
	await mockActionError(page, 'environments.get', 409, 'conflict', 'the database is busy');
	await page.getByRole('button', { name: 'Use as environment…' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Make it an environment' }).click();
	await expect(alert(page)).toContainText('shop-copy is now the staging environment of shop. The page could not be loaded again: the database is busy');
	await expect(status(page)).toBeEmpty();
});

test('After a promote, a reload that fails still says that the deploy is queued', async ({ page, server, admin }) => {
	shop(server);
	await mockAction(page, 'services.promote', { service: 'shop/web', deploy: 6 });
	await open(page, server, admin);
	await promoteButton(page, 'shop-staging/web').click();
	const ask = page.getByRole('dialog', { name: 'Promote to shop/web?' });
	await expect(ask).toBeVisible();
	await mockActionError(page, 'environments.get', 409, 'conflict', 'the database is busy');
	await ask.getByRole('button', { name: 'Promote' }).click();
	await expect(alert(page)).toContainText('Deploy #6 of shop/web is queued. It is not live yet. The page could not be loaded again: the database is busy');
	await expect(alert(page)).toBeFocused();
	await expect(status(page)).toBeEmpty();
});

test('The environment form says when the environments could not be loaded', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web' });
	await mockActionError(page, 'projects.list', 409, 'conflict', 'the database is busy');
	await open(page, server, admin, '/services/clone?project=shop&as=environment');
	await expect(page.locator('main')).toContainText('The environments of shop could not be loaded (the database is busy): production is copied.');
});

test('A promotion names the version that was confirmed; another live one is asked about again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	shop(server);
	const sent: Record<string, unknown>[] = [];
	await page.route('**/api/v1/actions/services.promote', (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length === 1) return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'live_changed', message: 'Deploy #1 is not the live one any more' } }) });
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { service: 'shop/web', deploy: 6 } }) });
	});
	await open(page, server, admin);
	await promoteButton(page, 'shop-staging/web').click();
	const ask = page.getByRole('dialog', { name: 'Promote to shop/web?' });
	await ask.getByRole('button', { name: 'Promote' }).click();
	await expect(ask).toContainText('Deploy #1 is not the live one any more');
	expect(sent).toHaveLength(1);
	await ask.getByRole('button', { name: 'Promote' }).click();
	await expect.poll(() => sent.length).toBe(2);
	for (const body of sent) expect(body).toMatchObject({ from: 'shop-staging/web', to: 'shop/web', deploy: expect.any(Number) });
});

const switcher = (page: Page) => page.getByTestId('env-switcher');
/** Every entry of the open list, focused in turn, is inside the screen and is what is drawn at its own middle. */
async function onScreen(page: Page) {
	for (const link of await switcher(page).getByRole('link').all()) {
		await link.focus();
		await expect
			.poll(() =>
				link.evaluate((a) => {
					const r = a.getBoundingClientRect();
					return r.left >= 0 && r.right <= document.documentElement.clientWidth && a.contains(document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2));
				})
			)
			.toBe(true);
	}
}
const button = (page: Page, of: string) => page.getByRole('button', { name: new RegExp(`^Environment \\S+\\s*, of ${of}$`) });

test('The switcher goes to the same app in another environment, or to its list when the app is not there', async ({ page, server, admin }) => {
	shop(server);
	seedService(server, { project: 'shop', name: 'worker', image: 'alpine:3' });
	await open(page, server, admin, '/services/shop/web');
	const b = button(page, 'web');
	await expect(b).toContainText('production');
	const deploy = page.getByRole('button', { name: 'Deploy', exact: true });
	const before = await deploy.boundingBox();
	await b.click();
	await expect(b).toHaveAttribute('aria-expanded', 'true');
	const rows = switcher(page).getByRole('listitem');
	await expect(rows).toHaveCount(2);
	await expect(rows.first()).toContainText('Default');
	await expect(rows.first()).toContainText('Production environment');
	await expect(rows.first()).toContainText('Current');
	await expect(switcher(page).getByRole('link', { name: 'New environment' })).toBeVisible();
	// The list floats: nothing on the page moves, the entries are equally high, and it stays on the screen.
	expect(await deploy.boundingBox()).toEqual(before);
	const heights = await rows.evaluateAll((els) => els.map((e) => Math.round(e.getBoundingClientRect().height)));
	expect(Math.abs(heights[0] - heights[1])).toBeLessThanOrEqual(1);
	await onScreen(page);
	await expect(rows.nth(1)).toContainText('Staging environment');
	await expect(switcher(page).getByRole('link', { name: 'New environment' })).toBeVisible();
	await sound(page, 'the open switcher', '[data-testid=env-switcher]');
	await page.keyboard.press('Escape');
	await expect(switcher(page)).toHaveCount(0);
	await expect(b).toBeFocused();
	await b.click();
	await page.getByRole('heading', { level: 1 }).click();
	await expect(switcher(page)).toHaveCount(0);
	await b.click();
	await switcher(page).getByRole('link', { name: 'New environment' }).focus();
	await page.keyboard.press('Tab');
	await expect(switcher(page)).toHaveCount(0);
	// Large text: the list is still on the screen and a focused entry is not under anything.
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await b.click();
	await onScreen(page);
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await page.keyboard.press('Escape');
	// The current one goes nowhere: the list closes and the button keeps the focus.
	await b.click();
	await switcher(page).getByRole('link', { name: /Production environment/ }).click();
	await expect(switcher(page)).toHaveCount(0);
	await expect(b).toBeFocused();
	await expect(page).toHaveURL(/\/services\/shop\/web$/);
	await b.click();
	await switcher(page).getByRole('link', { name: /Staging environment/ }).click();
	await expect(page).toHaveURL(/\/services\/shop-staging\/web$/);
	await expect(button(page, 'web')).toContainText('staging');
	await expect(switcher(page)).toHaveCount(0);

	await page.goto(`${server.baseURL}/services/shop/worker`);
	await button(page, 'worker').click();
	await expect(switcher(page)).toContainText('No app worker here');
	await switcher(page).getByRole('link', { name: /Staging environment/ }).click();
	await expect(page).toHaveURL(/\/services#env-shop-staging$/);
	await expect(page.locator('details[data-project="shop-staging"] > summary')).toBeFocused();

	// On Services itself: the same list at a project, and choosing one opens and focuses it.
	await page.locator('details[data-project="shop-staging"]').getByRole('button', { name: /, of shop-staging$/ }).click();
	await switcher(page).getByRole('link', { name: /Production environment/ }).click();
	await expect(page.locator('details[data-project="shop"] > summary')).toBeFocused();
	// The same choice a second time: the address does not change, the project is still shown.
	await page.locator('details[data-project="shop"] > summary').click();
	await expect(page.locator('details[data-project="shop"]')).not.toHaveAttribute('open');
	await page.locator('details[data-project="shop-staging"]').getByRole('button', { name: /, of shop-staging$/ }).click();
	await switcher(page).getByRole('link', { name: /Production environment/ }).click();
	await expect(page.locator('details[data-project="shop"] > summary')).toBeFocused();
	await expect(page.locator('details[data-project="shop"]')).toHaveAttribute('open');
});

test('A member switches environments and is offered no new one; a failed read is said in the list', async ({ page, server, admin }) => {
	shop(server);
	await signIn(page, server, admin);
	server.sql("UPDATE users SET scope = 'write'");
	await page.goto(`${server.baseURL}/services/shop/web`);
	await button(page, 'web').click();
	await expect(switcher(page)).toContainText('Staging environment');
	await expect(switcher(page).getByRole('link', { name: 'New environment' })).toHaveCount(0);
	await page.keyboard.press('Escape');
	await mockActionError(page, 'environments.get', 409, 'conflict', 'the database is busy');
	await button(page, 'web').click();
	await expect(switcher(page)).toContainText('The environments could not be loaded');
});

test('A new environment from the switcher, its name chosen with a button, and the environment of a new app', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080, deploys: live });
	seedService(server, { project: 'shop-staging', name: 'web', image: 'nginx:1.27', containerPort: 8080 });
	environment(server, 'shop-staging', 'staging', 'shop');
	await open(page, server, admin, '/services/shop/web');
	await button(page, 'web').click();
	await switcher(page).getByRole('link', { name: 'New environment' }).click();
	const quick = page.getByRole('group', { name: 'Quick choices for the name' });
	await expect(quick.getByRole('button')).toHaveText(['dev', 'test']);
	await quick.getByRole('button', { name: 'dev' }).click();
	await expect(page.getByLabel('Name of the environment')).toHaveValue('dev');
	await expect(page.getByTestId('resulting-name')).toHaveText('The new project is called shop-dev.');
	await sound(page, 'the environment form with quick choices');

	await page.goto(`${server.baseURL}/services/environments?project=shop`);
	await expect(page.getByTestId('env-names')).toContainText('Staging environment');
	await sound(page, 'the environments page with names');
	await page.goto(`${server.baseURL}/services/new`);
	await page.getByLabel('Project', { exact: true }).fill('shop');
	await page.getByLabel('Environment', { exact: true }).selectOption({ label: 'staging (shop-staging)' });
	await expect(page.getByLabel('Project', { exact: true })).toHaveValue('shop-staging');
});

test('The switcher on a database page goes to the same database in another environment, or to its list', async ({ page, server, admin }) => {
	shop(server);
	seedService(server, { project: 'shop-dev', name: 'web' });
	environment(server, 'shop-dev', 'dev', 'shop');
	for (const project of ['shop', 'shop-staging']) {
		const id = seedService(server, { project, name: 'db', image: 'postgres:17', deploys: live });
		server.sql("INSERT INTO databases(service_id, engine, db_name, db_user, created_at) VALUES (?, 'postgres', ?, 'app', 'x')", id, `data_of_${project.replace('-', '_')}`);
	}
	await open(page, server, admin, '/databases/shop/db');
	await expect(button(page, 'db')).toContainText('production');
	await button(page, 'db').click();
	await expect(switcher(page).getByRole('link', { name: /Dev environment/ })).toContainText('No app db here');
	await sound(page, 'the open switcher on a database page');
	await switcher(page).getByRole('link', { name: /Staging environment/ }).click();
	await expect(page).toHaveURL(/\/databases\/shop-staging\/db$/);
	await expect(page.getByRole('heading', { level: 1, name: 'shop-staging/db' })).toBeVisible();
	await expect(button(page, 'db')).toContainText('staging');
	await expect(page.locator('main')).toContainText('data_of_shop_staging');
	await button(page, 'db').click();
	await switcher(page).getByRole('link', { name: /Dev environment/ }).click();
	await expect(page).toHaveURL(/\/services#env-shop-dev$/);
	await expect(page.locator('details[data-project="shop-dev"] > summary')).toBeFocused();
});

test('A preview is no environment: not in the switcher, the forms or the environments page', async ({ page, server, admin }) => {
	shop(server);
	seedService(server, { project: 'shop-pr-14', name: 'web' });
	environment(server, 'shop-pr-14', 'pr-14', 'shop');
	await open(page, server, admin, '/services/shop/web');
	await button(page, 'web').click();
	await expect(switcher(page).getByRole('listitem')).toHaveCount(2);
	await page.goto(`${server.baseURL}/services/new`);
	await page.getByLabel('Project', { exact: true }).fill('shop');
	await expect(page.getByLabel('Environment', { exact: true }).locator('option')).toHaveText(['production (shop)', 'staging (shop-staging)']);
	await page.goto(`${server.baseURL}/databases/new`);
	await page.getByLabel('Project', { exact: true }).fill('shop');
	await expect(page.getByLabel('Environment', { exact: true }).locator('option')).toHaveText(['production (shop)', 'staging (shop-staging)']);
	await page.goto(`${server.baseURL}/services/environments?project=shop`);
	await expect(page.getByTestId('env-names').getByRole('listitem')).toHaveCount(2);
	await expect(page.getByTestId('envs')).not.toContainText('pr-14');
	await expect(page.locator('#cmp-from option, #cmp-to option')).toHaveCount(4);
	await page.goto(`${server.baseURL}/services/clone?project=shop&as=environment`);
	await expect(page.getByLabel('Copy from').locator('option')).toHaveText([/^production/, /^staging/]);
	await page.goto(`${server.baseURL}/services/shop-staging/web/deploys`);
	const to = page.getByRole('region', { name: 'Promote this version' }).getByLabel('Promote to');
	await expect(to).toHaveValue('shop/web');
	await expect(to).not.toContainText('shop-pr-14');

	// Production and staging gone: only the preview is left.
	server.sql("DELETE FROM services WHERE project_id IN (SELECT id FROM projects WHERE name IN ('shop', 'shop-staging'))");
	server.sql("DELETE FROM projects WHERE name = 'shop-staging'");
	server.sql("UPDATE projects SET environment_of = 'gone' WHERE name = 'shop-pr-14'");
	await page.goto(`${server.baseURL}/services/environments?project=shop-pr-14`);
	await expect(page.getByTestId('production-missing')).toContainText('The project gone was deleted: only previews of its pull requests are left.');
	await expect(page.locator('main')).not.toContainText('has only production');
	await expect(page.locator('main')).not.toContainText('as a separate project');
	await sound(page, 'the environments page with only previews left');
});

test('A 30-character app name does not widen its page at 320 px', async ({ page, server, admin }) => {
	const name = 'a'.repeat(30);
	seedService(server, { project: 'shop', name });
	await page.setViewportSize({ width: 320, height: 640 });
	await open(page, server, admin, `/services/shop/${name}`);
	await expect(page.getByRole('button', { name: new RegExp(`, of ${name}$`) })).toBeVisible();
	await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});
