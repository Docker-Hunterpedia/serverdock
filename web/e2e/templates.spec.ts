import type { Page } from '@playwright/test';
import { sound, zones } from './dns-helpers';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0044, E6: the catalog, an install up to "claimed" and an update, without Docker: nothing is deployed here.

const noHorizontalScroll = async (page: Page) => {
	const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
	expect(over).toBeLessThanOrEqual(0);
};

test('the catalog, an install and an update; axe', async ({ page, server, admin }) => {
	test.slow(); // six axe passes in one story
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates`);
	await expect(page.getByRole('heading', { level: 1, name: 'Templates' })).toBeVisible();
	await expect(page.getByRole('link', { name: 'WordPress' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, catalog');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-catalog.png`, fullPage: true });
	await noHorizontalScroll(page);

	await page.getByRole('link', { name: 'listmonk' }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'Install listmonk' })).toBeVisible();
	await expect(page.getByRole('region', { name: 'What you get' })).toContainText('ADMIN_PASSWORD');
	await page.getByLabel("New project's name").fill('Blog!');
	await expectNoAxeViolations(page, 'templates, install form');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-install-form.png`, fullPage: true });
	await noHorizontalScroll(page);

	// A name ServerDock would refuse: nothing is sent, and the summary has the focus.
	await page.getByRole('button', { name: /^Install / }).click();
	await expect(page.getByRole('alert')).toContainText('1 problem. Nothing was installed.');
	await expectNoAxeViolations(page, 'templates, install refused');

	await page.getByLabel("New project's name").fill('blog');
	await page.getByRole('checkbox', { name: 'Deploy now' }).uncheck();
	await page.getByRole('button', { name: /^Install / }).click();

	await expect(page).toHaveURL(`${server.baseURL}/templates/installed/blog`);
	await expect(page.getByRole('heading', { level: 1, name: 'blog' })).toBeVisible();
	await expect(page.getByRole('region', { name: 'What runs' })).toContainText('blog/listmonk: not deployed yet. No domain yet');
	await expectNoAxeViolations(page, 'templates, installed');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-installed.png`, fullPage: true });
	await noHorizontalScroll(page);

	await page.getByRole('button', { name: 'Check for changes' }).click();
	await expect(page.getByRole('heading', { name: 'What the update changes' })).toBeFocused();
	await expect(page.getByText('Back up before you update:')).toBeVisible();
	await expectNoAxeViolations(page, 'templates, update checked');
	if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/${test.info().project.name}-update-checked.png`, fullPage: true });
	await noHorizontalScroll(page);
	await page.getByRole('checkbox', { name: 'Deploy what changed' }).uncheck();
	await page.getByRole('button', { name: 'Update', exact: true }).click();
	await expect(page.getByRole('heading', { name: 'Update', exact: true })).toBeFocused();

	await page.goto(`${server.baseURL}/templates`);
	await expect(page.getByRole('link', { name: 'blog' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, with an installed project');
	await noHorizontalScroll(page);
});

test('an address before the first account is claimed asks for a site login, with a generated password', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	let sent: Record<string, unknown> | undefined;
	await page.route('**/api/v1/actions/templates.install', (route) => {
		sent = route.request().postDataJSON() as Record<string, unknown>;
		return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'install_unfinished', message: 'the services of vault are saved, but the install did not finish: the domain is in use' } }) });
	});
	await page.goto(`${server.baseURL}/templates/vaultwarden`);
	await expect(page.getByRole('heading', { level: 1, name: 'Install Vaultwarden' })).toBeVisible();
	// The order of the three steps, and why, is read before anything is installed.
	await expect(page.getByRole('region', { name: 'The first account' })).toContainText('remove the site login');
	await page.getByLabel('Domain', { exact: true }).fill('vault.example.com');
	await page.getByRole('button', { name: 'Copy the password' }).click({ force: true });
	await expect(page.getByRole('status').filter({ hasText: 'No password yet' })).toBeVisible();
	await page.getByRole('button', { name: 'Generate a password' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Password generated' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, site login');
	await noHorizontalScroll(page);
	await page.getByRole('button', { name: /^Install / }).click();
	await expect(page.getByRole('alert')).toContainText('did not finish');
	await expect(page.getByRole('link', { name: 'Open vaultwarden' })).toBeVisible();
	expect(sent).toMatchObject({ template: 'vaultwarden', project: 'vaultwarden', domain: 'vault.example.com', login_user: 'owner', deploy: true });
	expect(String(sent!.login_password)).toMatch(/^[A-Za-z0-9_-]{32}$/);
});

// Accessibility MUST 2 and 3: an app that has no address offers no claim; one that runs shows
// the steps, and the claim asks before it acts.
test('the first account: no claim without an address, numbered steps and a confirmation with one', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates/wordpress`);
	await page.getByLabel("New project's name").fill('press');
	await page.getByRole('checkbox', { name: 'Deploy now' }).uncheck();
	await page.getByRole('button', { name: /^Install / }).click();
	const account = page.getByRole('region', { name: 'The first account' });
	await expect(account).toContainText('Not claimed yet.');
	await expect(account.getByRole('link', { name: 'add a domain' })).toBeVisible();
	await expect(account.getByRole('button')).toHaveCount(0);
	await expectNoAxeViolations(page, 'templates, unclaimed without an address');
	await noHorizontalScroll(page);

	// A running app with an address cannot be made without Docker: the state is the server's answer.
	await page.route('**/api/v1/actions/templates.status', async (route) => {
		const res = await route.fetch();
		const body = (await res.json()) as { data: { states: Record<string, unknown>[]; web: string } };
		body.data.states = body.data.states.map((x) => (x.service === body.data.web ? { ...x, deploy: 'live', live: true, domain: 'press.example.com', login: 'owner' } : x));
		await route.fulfill({ response: res, json: body });
	});
	let claims = 0;
	await page.route('**/api/v1/actions/templates.claimed', (route) => {
		claims++;
		return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'not now' } }) });
	});
	await page.getByRole('button', { name: 'Check again' }).click();
	await expect(account.getByRole('listitem').filter({ hasText: 'Sign in to the site login as owner' })).toBeVisible();
	await expect(account.getByRole('link', { name: 'https://press.example.com' })).toBeVisible();
	await noHorizontalScroll(page);
	const button = account.getByRole('button', { name: 'The account is claimed' });
	await button.click();
	const dialog = page.getByRole('dialog', { name: 'Claim press?' });
	await expect(dialog).toContainText('Have you made your account at https://press.example.com?');
	await expectNoAxeViolations(page, 'templates, confirm the claim');
	await page.keyboard.press('Escape');
	await expect(button).toBeFocused();
	expect(claims).toBe(0);
	await button.click();
	await dialog.getByRole('button', { name: 'Claim press' }).click();
	await expect(page.getByRole('alert')).toContainText('not now');
	expect(claims).toBe(1);
});

// Umami has no claim button: the page says that ServerDock changes the password, and where that stands.
test('an app with a published password: no domain at install and no claim button', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates/umami`);
	await expect(page.getByLabel('Domain', { exact: true })).toHaveCount(0);
	await page.getByRole('checkbox', { name: 'Deploy now' }).uncheck();
	await page.getByRole('button', { name: /^Install / }).click();
	const account = page.getByRole('region', { name: 'The first account' });
	await expect(account).toContainText('ServerDock is changing the default password.');
	await expect(account).toContainText('after the first healthy deploy');
	await expect(account.getByRole('button')).toHaveCount(0);
	await expectNoAxeViolations(page, 'templates, password not changed yet');
	await noHorizontalScroll(page);
});

test('the memory an app needs, another build of an image, and what a template project loses as a Compose stack', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/templates/wordpress`);
	await expect(page.getByRole('region', { name: 'What you get' })).toContainText('About 520 MB when we tried it');
	await noHorizontalScroll(page);

	await page.getByLabel("New project's name").fill('site');
	await page.getByRole('checkbox', { name: 'Deploy now' }).uncheck();
	await page.getByRole('button', { name: /^Install / }).click();
	await expect(page.getByRole('heading', { level: 1, name: 'site' })).toBeVisible();

	await page.route('**/api/v1/actions/templates.status', async (route) => {
		const res = await route.fetch();
		const body = (await res.json()) as { data: Record<string, unknown> };
		await route.fulfill({ response: res, json: { ...body, data: { ...body.data, account: 'claimed' } } });
	});
	await page.route('**/api/v1/actions/templates.update_check', async (route) => {
		const res = await route.fetch({ url: route.request().url().replace('update_check', 'status'), postData: JSON.stringify({ project: 'site' }) });
		const body = (await res.json()) as { data: Record<string, unknown> };
		await route.fulfill({ status: 200, json: { ...body, data: { ...body.data, account: 'claimed', ok: true, changes: [], services: [], volumes: [], errors: [], digest: 'd', new_images: ['site/wordpress'] } } });
	});
	await page.reload();
	await page.getByRole('button', { name: 'Check for changes' }).click();
	await expect(page.getByText('site/wordpress has another tested build of the same tag: updating deploys it.')).toBeVisible();
	await expect(page.getByRole('status').filter({ hasText: 'No setting differs; there is another tested build of an image.' })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, another build');
	await noHorizontalScroll(page);

	// A conflict's answers name the template, not a file.
	await page.route('**/api/v1/actions/templates.update_check', async (route) => {
		const res = await route.fetch({ url: route.request().url().replace('update_check', 'status'), postData: JSON.stringify({ project: 'site' }) });
		const body = (await res.json()) as { data: Record<string, unknown> };
		const changes = [{ setting: 'image', kind: 'conflict', app: 'wordpress:1', file: 'wordpress:2', note: '', options: ['keep', 'file'] }];
		await route.fulfill({ status: 200, json: { ...body, data: { ...body.data, account: 'claimed', ok: true, services: [{ service: 'site/wordpress', changes }], volumes: [], errors: [], digest: 'd', new_images: [] } } });
	});
	await page.getByRole('button', { name: 'Check for changes' }).click();
	await expect(page.getByRole('radio', { name: "Use the template's" })).toBeVisible();
	await expectNoAxeViolations(page, 'templates, a conflict');
	await noHorizontalScroll(page);

	await page.goto(`${server.baseURL}/compose`);
	await expect(page.getByLabel('Stack name (project)')).toHaveAccessibleDescription(/template updates stop/);
});

// The DNS record of a template's domain: offered only inside a stored zone and with this server's address entered.
test('a domain in a Cloudflare zone: the DNS record is offered, and what happened to it is said', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	let data: Record<string, unknown> | undefined = zones();
	await page.route('**/api/v1/actions/dns.zones_list', (route) =>
		data ? route.fulfill({ json: { data } }) : route.fulfill({ status: 403, json: { error: { code: 'forbidden', message: 'administrators only' } } })
	);
	const sent: Record<string, unknown>[] = [];
	let result: Record<string, unknown> | undefined = { done: false, message: 'The record was not created: Cloudflare did not answer. Try again with Fix it.' };
	await page.route('**/api/v1/actions/templates.install', (route) => {
		sent.push(route.request().postDataJSON() as Record<string, unknown>);
		return route.fulfill({ json: { data: { project: 'blog', services: [], account: 'generated', notice: '', record_result: result } } });
	});
	const open = async () => {
		await page.goto(`${server.baseURL}/templates/listmonk`);
		await expect(page.getByRole('heading', { level: 1, name: 'Install listmonk' })).toBeVisible();
		await page.getByLabel("New project's name").fill('blog');
	};
	const domain = page.getByLabel('Domain (optional)');
	const create = page.getByRole('checkbox', { name: 'Create the DNS record for me' });
	const install = () => page.getByRole('button', { name: /^Install / }).click();

	await open();
	await domain.fill('news.other.net');
	await expect(domain).toHaveAccessibleDescription(/its DNS record must point at this server/);
	await expect(create).toHaveCount(0);
	await domain.fill('news.example.com');
	await expect(create).toBeChecked();
	await expect(create).toHaveAccessibleDescription(/in the Cloudflare zone example\.com/);
	await sound(page, 'templates, DNS record offered');
	await install();
	await expect(page.getByRole('status').filter({ hasText: 'The DNS record is not confirmed. The record was not created' })).toBeVisible();
	expect(sent.at(-1)).toMatchObject({ domain: 'news.example.com', create_dns: true });

	result = { done: true, message: 'The DNS record was created.' };
	await open();
	await domain.fill('news.example.com');
	await install();
	await expect(page.getByRole('status').filter({ hasText: 'The DNS record was created.' })).toBeVisible();

	result = undefined;
	await open();
	await domain.fill('news.example.com');
	await create.uncheck();
	await install();
	await expect(page).toHaveURL(/templates\/installed\/blog$/);
	expect(sent.at(-1)).not.toHaveProperty('create_dns');

	// No address entered for this server: a warning instead of the box.
	data = zones({ address: {} });
	await open();
	await domain.fill('news.example.com');
	await expect(page.getByText("No DNS record can be made yet: enter this server's public address")).toBeVisible();
	await expect(page.getByRole('main').getByRole('link', { name: 'Settings › DNS' })).toHaveAttribute('href', '/settings/dns');
	await expect(create).toHaveCount(0);
	await sound(page, 'templates, no server address');
	await install();
	await expect(page).toHaveURL(/templates\/installed\/blog$/);
	expect(sent.at(-1)).not.toHaveProperty('create_dns');

	// The zones cannot be read: the form is as it was.
	data = undefined;
	await open();
	await domain.fill('news.example.com');
	await expect(create).toHaveCount(0);
	await install();
	await expect(page).toHaveURL(/templates\/installed\/blog$/);
	expect(sent.at(-1)).not.toHaveProperty('create_dns');
});
