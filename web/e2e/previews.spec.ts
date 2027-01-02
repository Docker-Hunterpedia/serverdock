import type { Page } from '@playwright/test';
import type { components } from '../src/lib/api-types';
import { expect, expectNoAxeViolations, expireStepUp, inAppMenu, signIn, test, isPhone } from './fixtures';
import { dom, mockDomains, msg } from './domains-helpers';
import { seedService } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0045 F1, F2: Project > Previews. The settings are saved through the real server. A server without Docker cannot
// put a preview into these states, so the tests named [mocked previews] answer previews.* themselves, typed against
// api-types. previews.docker.spec.ts drives the same screens with the real actions.
test.use({ storageState: { cookies: [], origins: [] } });

type Preview = NonNullable<components['schemas']['PreviewsListOutput']['previews']>[number];
type Settings = components['schemas']['PreviewsSettingsGetOutput'];

const SHA = 'a1b2c3d'.padEnd(40, '0');
const OLD = '9f8e7d6'.padEnd(40, '0');
const AT = '2026-12-20T10:00:00.000Z';

const preview = (number: number, over: Partial<Preview>): Preview => ({
	project: 'shop', number, state: 'active', fork: false, branch: `feature-${number}`, commit: SHA, needs_approval: false,
	addresses: [], behind_login: false, created_at: AT, expires_at: '2026-12-30T10:00:00.000Z', ...over
});
const STATES: Preview[] = [
	preview(12, { state: 'waiting', fork: true, needs_approval: true, branch: 'a-rather-long-branch-name/that-has-to-wrap-on-a-narrow-screen' }),
	preview(13, { state: 'active', fork: true, needs_approval: true, applied_commit: OLD, preview: 'shop-pr-13', addresses: ['pr-13-web-shop.preview.example.com'] }),
	preview(14, { state: 'active', addresses: ['pr-14-web-shop.preview.example.com'], behind_login: true, preview: 'shop-pr-14' }),
	preview(15, { state: 'limit', reason: '3 of 3 previews are open: pull requests 12, 13 and 14' }),
	preview(16, { state: 'creating' }),
	preview(17, { state: 'failed', reason: 'web: the build failed', preview: 'shop-pr-17', applied_commit: SHA }),
	// A removal that failed says why: up to 160 characters of the server's words, with no place to break, and no markup.
	preview(18, { state: 'removing', reason_code: 'age', reason: `<b>volume</b> ${'x'.repeat(150)}; it is tried again daily, or press Remove` }),
	preview(19, { state: 'closed', reason_code: 'closed', closed_at: AT })
];
const SETTINGS: Settings = {
	project: 'shop', configured: true, enabled: true, provider: 'gitlab', repository: 'https://gitlab.example.com/acme/shop', server: 'forks1',
	base_domain: 'preview.example.com', use_wildcard: false, shared_site_ok: false, forks: true, max_open: 3, max_age_days: 7, memory_mb: 512, cpus_milli: 500,
	variables: [{ service: 'web', name: 'PUBLIC_NAME', secret: false, build: false }, { service: 'web', name: 'API_KEY', secret: true, build: false }],
	seed: [], services: [{ name: 'web', variables: ['PUBLIC_NAME', 'API_KEY'], files: ['/etc/app.conf'], has_address: true, has_login: false }],
	server_memory_bytes: 1024 * 1024 * 1024, preview_memory_mb: 1536, open_previews: 3, waiting_full: true
};

/** The list cannot be read (a 409: the browser's own line about it is not a test failure). */
const failList = (page: Page) =>
	page.route('**/api/v1/actions/previews.list', (route) => route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'the panel is restarting' } }) }));
const refuse = (status: number, code: string, message: string) => ({ status, contentType: 'application/json', body: JSON.stringify({ error: { code, message } }) });
const noHScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const json = (data: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'audited', data }) });
/** The calls that were made, by action name. */
async function mock(page: Page, previews: Preview[], settings: Settings) {
	const calls: { action: string; input: Record<string, unknown>; confirm: string | undefined }[] = [];
	await page.route('**/api/v1/actions/previews.*', async (route) => {
		const action = new URL(route.request().url()).pathname.split('/').pop()!;
		const body = route.request().postDataJSON() ?? {};
		if (action === 'previews.list') return route.fulfill(json({ previews }));
		if (action === 'previews.settings_get') return route.fulfill(json(settings));
		calls.push({ action, input: body, confirm: route.request().headers()['sd-confirm'] });
		return route.fulfill(json(previews[0]));
	});
	return calls;
}
async function open(page: Page, server: TestServer, admin: Admin) {
	seedService(server, { project: 'shop', name: 'web', image: 'nginx:1.27', containerPort: 8080 });
	await signIn(page, server, admin);
}
const goto = async (page: Page, server: TestServer) => {
	await page.goto(`${server.baseURL}/services/previews?project=shop`);
	await expect(page.getByRole('heading', { level: 1, name: 'shop', exact: true })).toBeVisible();
};

/** A link of the page's own top that leaves it inside the app: the crumb on a phone, the name of the product on a wide screen. */
const toHome = (page: Page) => (isPhone(page) ? page.getByRole('main').getByRole('link', { name: 'Projects', exact: true }) : page.getByRole('banner').getByRole('link', { name: 'ServerDock' }));

test('empty state, set up through the real server, the webhook secret once, switch off', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await page.goto(`${server.baseURL}/services`);
	await page.getByRole('link', { name: /^Previews of shop$/ }).click();
	await expect(page.getByTestId('previews-empty')).toContainText('A preview is a copy of this project');
	await expectNoAxeViolations(page, 'previews, empty');
	await noHScroll(page);

	await page.getByRole('button', { name: 'Set up previews' }).click();
	const form = page.getByTestId('card-preview-settings');
	await expect(form.getByRole('heading', { name: 'Preview settings' })).toBeFocused();
	await form.getByLabel('Git host').selectOption('gitea');
	await form.getByLabel('Repository').fill('https://git.example.com/acme/shop');
	await form.getByLabel('Domain for previews').fill('preview.example.net');
	await expect(form.getByTestId('preview-need')).toContainText('3 previews × 1 service × 512 MB: up to 1.5 GB.');
	await expect(form).toContainText('Commands are copied: put no secret in them.');
	await expectNoAxeViolations(page, 'previews, settings form');
	await noHScroll(page);
	// A limit that would be read as "the default" is refused at its field, and nothing is sent.
	let saves = 0;
	page.on('request', (r) => void (r.url().endsWith('/api/v1/actions/previews.settings_set') && saves++));
	const max = form.getByLabel('Previews open at once');
	await max.fill('0');
	await form.getByRole('button', { name: 'Save settings' }).click();
	await expect(max).toBeFocused();
	await expect(max).toHaveAccessibleDescription(/Enter a whole number from 1 to 20\./);
	await form.getByRole('button', { name: 'Add variable' }).click();
	await expect(form.getByLabel('Its name')).toHaveAccessibleDescription('Type the name of the variable.');
	const cpus = form.getByLabel('Processor per container');
	await cpus.fill('75');
	await form.getByRole('button', { name: 'Save settings' }).click();
	await expect(cpus).toHaveAccessibleDescription(/in steps of 50\./);
	await expectNoAxeViolations(page, 'previews, settings with errors');
	expect(saves).toBe(0);
	await max.fill('3');
	await cpus.fill('100');
	// The reload right after saving fails: the secret, answered once, is shown all the same.
	await failList(page);
	await expireStepUp(server);
	await form.getByRole('button', { name: 'Save settings' }).click();

	const box = page.getByTestId('preview-secret');
	await expect(box.getByRole('heading', { name: 'Webhook secret' })).toBeFocused();
	const secret = (await box.locator('code').innerText()).trim();
	expect(secret.length).toBeGreaterThan(20);
	await toHome(page).click();
	await expect(page.getByRole('status').filter({ hasText: 'Tick "I have saved the secret"' })).toBeVisible();
	await expectNoAxeViolations(page, 'previews, secret shown');
	await noHScroll(page);
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.getByText('What is below may be out of date.')).toBeVisible();
	await expect(box).toContainText(secret);
	await page.unroute('**/api/v1/actions/previews.list');
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.getByText('What is below may be out of date.')).toHaveCount(0);
	await expect(box).toContainText(secret);
	await expect(page.getByTestId('preview-hook')).toContainText('/api/v1/hooks/');
	await box.getByRole('checkbox', { name: 'I have saved the secret' }).check();
	await box.getByRole('button', { name: 'Hide the secret' }).click();
	await expect(box).toHaveCount(0);
	await expect(form.getByRole('heading', { name: 'Webhook' })).toBeFocused();

	await page.reload();
	await expect(page.getByTestId('preview-secret')).toHaveCount(0);
	await expect(page.getByLabel('Repository')).toHaveValue('https://git.example.com/acme/shop');
	await page.getByRole('button', { name: 'Switch previews off' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Previews are off.' })).toBeVisible();
	await expect(page.getByTestId('card-previews')).toContainText('Previews are off: nothing new is built.');
	await expect(page.getByTestId('card-previews')).not.toContainText('One appears when');
	await expect(form.getByRole('heading', { name: 'Preview settings' })).toBeFocused();
});

for (const [url, provider] of [['https://gitlab.com/acme/shop', 'gitlab'], ['https://git.example.com/acme/shop', '']] as const)
	test(`a first setup from ${url} chooses ${provider || 'no git host by itself'}`, async ({ page, server, admin }) => {
		await open(page, server, admin);
		server.sql(`INSERT INTO git_sources(service_id, kind, repo_url, branch, created_at, updated_at) SELECT id, 'git', ?, 'main', created_at, updated_at FROM services WHERE name = 'web'`, url);
		await goto(page, server);
		await page.getByRole('button', { name: 'Set up previews' }).click();
		const form = page.getByTestId('card-preview-settings');
		await expect(form.getByLabel('Repository')).toHaveValue(url);
		await expect(form.getByLabel('Git host')).toHaveValue(provider);
		if (provider) return;
		await form.getByRole('button', { name: 'Save settings' }).click();
		await expect(form.getByLabel('Git host')).toBeFocused();
		await expect(form.getByLabel('Git host')).toHaveAccessibleDescription('Choose the git host.');
		await expectNoAxeViolations(page, 'previews, no git host chosen');
	});

test('[mocked previews] every state in words; rebuild and remove name what they do', async ({ page, server, admin }) => {
	await open(page, server, admin);
	seedService(server, { project: 'shop-pr-14', name: 'web', image: 'nginx:1.27', containerPort: 8080 });
	const calls = await mock(page, STATES, SETTINGS);
	// The build's own reason, a full disk here, is shown in the server's words.
	const full = "the preview's build was stopped: only 4.1 GB were free on Docker's disk, and a preview's build keeps 5.0 GB free";
	await page.route('**/api/v1/actions/builds.list', (route) => route.fulfill(json({ builds: [
		// The newer build is of another commit: its words are not this preview's.
		{ number: 2, status: 'failed', commit: OLD, reason: 'words of another commit' }, { number: 1, status: 'failed', commit: SHA, reason: full }] })));
	await goto(page, server);
	const card = page.getByTestId('card-previews');
	await expect(card.getByText(`The build's last words, which may quote the author: ${full}`).filter({ visible: true })).toBeVisible();
	await expect(card).not.toContainText('words of another commit');
	await expect(card).toContainText('A service added to the project after a preview was made does not reach that preview');
	// Opening the page moves the focus to neither card.
	await expect(page.getByTestId('card-preview-settings')).toBeVisible();
	for (const name of ['Previews', 'Preview settings']) await expect(page.getByRole('heading', { level: 2, name, exact: true })).not.toBeFocused();
	for (const word of ['Waiting for approval', 'Ready', 'Branch, named by the author:', 'Reason, which may quote the author:', 'Not started: limit reached', 'Being made', 'Failed', 'Being removed', 'Closed',
		'Running 9f8e7d6. a1b2c3d waits for approval.', 'It ended by its age.', 'The pull request was closed.', 'web: the build failed', 'Behind a login', 'Open to everyone who knows the address', '20 previews wait'])
		await expect(card.getByText(word, { exact: false }).filter({ visible: true }).first()).toBeVisible();
	await expect(card.getByText('<b>volume</b>', { exact: false }).filter({ visible: true }).first()).toBeVisible();
	await expect(card.getByRole('link', { name: /^web\s+of pull request 14$/ }).filter({ visible: true })).toHaveAttribute('href', '/services/shop-pr-14/web');
	await expectNoAxeViolations(page, 'previews, every state');
	await noHScroll(page);

	for (const none of ['Rebuild pull request 12', 'Rebuild pull request 19', 'Remove pull request 19', 'Approve pull request 14']) await expect(card.getByRole('button', { name: none })).toHaveCount(0);
	await card.getByRole('button', { name: 'Rebuild pull request 17' }).focus();
	await page.keyboard.press('Enter');
	await page.getByRole('dialog').getByRole('button', { name: 'Rebuild' }).focus();
	await page.keyboard.press('Enter');
	await expect(page.getByRole('status').filter({ hasText: 'is being made again' })).toBeVisible();
	// Also beside the button that was pressed.
	const beside = card.getByTestId('rebuilt').filter({ visible: true });
	await expect(beside).toHaveText('The preview of pull request 17 is being made again.');
	// It goes with a Refresh, and with a question that is asked and cancelled; a refusal does not read as success.
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
	await expect(card.getByTestId('rebuilt')).toHaveCount(0);
	await page.route('**/api/v1/actions/previews.rebuild', (route) => route.fulfill(refuse(409, 'conflict', 'previews are switched off for shop')), { times: 1 });
	await card.getByRole('button', { name: 'Rebuild pull request 17' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Rebuild' }).click();
	await expect(beside).toHaveText('Not rebuilt: previews are switched off for shop');
	await card.getByRole('button', { name: 'Rebuild pull request 17' }).click();
	await page.keyboard.press('Escape');
	await expect(card.getByTestId('rebuilt')).toHaveCount(0);
	await card.getByRole('button', { name: 'Remove pull request 14' }).focus();
	await page.keyboard.press('Enter');
	const ask = page.getByRole('dialog', { name: 'Remove the preview of shop, pull request 14?' });
	await expect(ask).toContainText('This cannot be undone.');
	// Escape removes nothing and gives the focus back to the button (also on a desktop with forced colours).
	await page.keyboard.press('Escape');
	await expect(ask).toBeHidden();
	await expect(card.getByRole('button', { name: 'Remove pull request 14' })).toBeFocused();
	await page.keyboard.press('Enter');
	await ask.getByRole('button', { name: 'Remove preview' }).focus();
	await page.keyboard.press('Enter');
	await expect(page.getByRole('status').filter({ hasText: 'Removal of the preview' })).toBeVisible();
	expect(calls.map((c) => c.action)).toEqual(['previews.rebuild', 'previews.remove']);
	await expect.poll(() => page.evaluate(() => document.activeElement === document.body)).toBe(false);
	expect(calls[1]).toMatchObject({ input: { project: 'shop', number: 14 }, confirm: 'shop-pr-14' });
});

test('[mocked previews] a ready preview is opened with its first action, and its address is copied', async ({ page, server, admin }) => {
	await open(page, server, admin);
	const two = preview(20, { preview: 'shop-pr-20', addresses: ['pr-20-web-shop.preview.example.com', 'pr-20-admin-shop.preview.example.com'], behind_login: true });
	await mock(page, [...STATES, two], SETTINGS);
	await page.context().route('https://*.preview.example.com/**', (route) => route.fulfill({ contentType: 'text/html', body: '<title>The preview</title>' }));
	await page.addInitScript(() => {
		const w = window as unknown as { copied: string[] };
		w.copied = [];
		// The admin address (20) is refused, as a browser without the right to the clipboard does.
		Object.defineProperty(navigator, 'clipboard', { value: { writeText: async (t: string) => { if (t.includes('admin')) throw new Error('refused'); w.copied.push(t); } } });
	});
	await goto(page, server);
	const card = page.getByTestId('card-previews');
	const one = card.getByRole('link', { name: 'Open preview of pull request 14 (opens in a new tab)' });
	await expect(one).toHaveAttribute('href', 'https://pr-14-web-shop.preview.example.com');
	await expect(one).toHaveAttribute('rel', 'noopener noreferrer');
	// The first action of the row, also where a newer commit waits for approval.
	for (const n of [13, 14]) {
		const first = await card.getByRole('button', { name: `Remove pull request ${n}` }).evaluate((b) => b.parentElement!.querySelector('a, button')!.textContent);
		expect(first).toContain('Open preview');
	}
	// Only a preview that is ready is opened.
	await expect(card.getByText('Open preview', { exact: false }).filter({ visible: true })).toHaveCount(3);
	const opened = page.context().waitForEvent('page');
	await one.click();
	await expect(await opened).toHaveURL('https://pr-14-web-shop.preview.example.com/');
	await (await opened).close();

	// The address looks like a link, and is copied with a button of its own.
	const address = card.getByRole('link', { name: 'pr-14-web-shop.preview.example.com (opens the preview in a new tab)' });
	expect(await address.evaluate((a) => getComputedStyle(a).textDecorationColor === getComputedStyle(a).color)).toBe(true);
	await card.getByRole('button', { name: 'Copy pr-14-web-shop.preview.example.com' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Copied https://pr-14-web-shop.preview.example.com.' })).toBeVisible();
	expect(await page.evaluate(() => (window as unknown as { copied: string[] }).copied)).toEqual(['https://pr-14-web-shop.preview.example.com']);

	await card.getByRole('button', { name: 'Copy pr-20-admin-shop.preview.example.com' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Could not copy. Select the address and copy it yourself.' })).toBeVisible();
	await expect(card.getByText('Not copied. Select the address and copy it yourself.').filter({ visible: true })).toHaveCount(1);

	// Several addresses: a menu.
	const menu = card.getByRole('button', { name: 'Open preview of pull request 20' });
	await menu.focus();
	await page.keyboard.press('Enter');
	await expect(menu).toHaveAttribute('aria-expanded', 'true');
	const links = card.getByRole('list', { name: 'Open preview of pull request 20' }).getByRole('link');
	await expect(links).toHaveText([/^pr-20-web-shop\.preview\.example\.com/, /^pr-20-admin-shop\.preview\.example\.com/]);
	await expect(links.last()).toHaveAttribute('href', 'https://pr-20-admin-shop.preview.example.com');
	await expect(links.last()).toHaveAttribute('target', '_blank');
	await noHScroll(page);
	await expectNoAxeViolations(page, 'previews, the menu of the addresses');
	await page.keyboard.press('Escape');
	await expect(links).toHaveCount(0);
	await expect(menu).toBeFocused();
	// The page stays open behind the new tab, with the focus where it was.
	await page.keyboard.press('Enter');
	await links.last().focus();
	const second = page.context().waitForEvent('page');
	await page.keyboard.press('Enter');
	await expect(await second).toHaveURL('https://pr-20-admin-shop.preview.example.com/');
	await (await second).close();
	await expect(links).toHaveCount(0);
	await expect(menu).toBeFocused();
});

test('[mocked previews] approve: what the code can reach, the typed code, by keyboard', async ({ page, server, admin }) => {
	await open(page, server, admin);
	const calls = await mock(page, STATES, SETTINGS);
	await goto(page, server);
	const button = page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 12' });
	await button.focus();
	await page.keyboard.press('Enter');
	const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
	const facts = dialog.getByTestId('approve-facts');
	for (const text of [SHA, 'web: PUBLIC_NAME', 'the internet', 'the local network of the server forks1', '169.254.169.254', 'processor and memory', 'whatever this commit downloads']) await expect(facts).toContainText(text);
	await expect(facts).not.toContainText('API_KEY');
	await expect(facts.getByRole('link', { name: /Look at commit a1b2c3d/ })).toHaveAttribute('href', `https://gitlab.example.com/acme/shop/-/commit/${SHA}`);
	await expect(facts).toContainText('Branch, named by the author:');
	await expect(facts.locator('bdi')).toHaveText('a-rather-long-branch-name/that-has-to-wrap-on-a-narrow-screen');
	await expectNoAxeViolations(page, 'previews, approval dialog');
	await noHScroll(page);
	// Escape approves nothing and gives the focus back.
	await page.keyboard.press('Escape');
	await expect(dialog).toBeHidden();
	await expect(button).toBeFocused();
	expect(calls).toEqual([]);

	await page.keyboard.press('Enter');
	await expect(dialog).toBeVisible();
	await dialog.getByRole('button', { name: 'Approve this commit' }).focus();
	await page.keyboard.press('Enter');
	await expect(page.getByRole('status').filter({ hasText: 'Approved a1b2c3d of pull request 12.' })).toBeVisible();
	expect(calls).toEqual([{ action: 'previews.approve', input: { project: 'shop', number: 12, sha: SHA }, confirm: undefined }]);
});

type ComposeDiff = components['schemas']['PreviewsComposeDiffOutput'];
const CHANGES: NonNullable<ComposeDiff['diff']> = {
	services: [
		{
			service: 'web', status: 'changed', base: 'applied', env_cut: true,
			fields: [
				{ field: 'ports', change: 'changed', old: '9100 -> 9100/tcp', new: '9100 -> 9100/tcp, 22 -> 22/tcp', host: true },
				{ field: 'command', change: 'changed', old_hidden: true, new: '["<img src=x onerror=alert(1)>"]', new_cut: true },
				{ field: 'user', change: 'changed', old: 'app', new: '${RUN_AS}', depends_on_variable: true },
				{ field: 'env_file', change: 'not_compared', new: 'prod.env' },
				{ field: 'working_dir', change: 'changed', old: '/a', new: '/a', unshown: true },
				{ field: 'depends_on', change: 'changed', old: 'db', new: 'db, cache' },
				{ field: 'volume', change: 'not_compared', new: '["${DIR}:/x"]', depends_on_variable: true },
				{ field: 'source', change: 'changed', old: 'image x', new: 'built from the repository' },
				{ field: 'image', change: 'not_compared', new: 'shop/web:built' },
				...['A', 'B', 'C', 'D', 'E', 'F'].map((name) => ({ field: 'env', name, change: 'changed', hidden: true }))
			]
		},
		{ service: 'worker', status: 'not_compared', fields: [] },
		{ service: 'old', status: 'removed', fields: [] }
	],
	unchanged: ['db'],
	truncated: true,
	never_compared: 'Never compared: build arguments and labels.'
};
/** previews.compose_diff answers what `answer` gives; the calls are counted. Registered after mock(). */
async function mockDiff(page: Page, answer: (input: { number: number }) => Partial<ComposeDiff>) {
	const asked: number[] = [];
	await page.route('**/api/v1/actions/previews.compose_diff', (route) => {
		const input = route.request().postDataJSON() as { number: number };
		asked.push(input.number);
		return route.fulfill(json({ project: 'shop', number: input.number, ...answer(input) }));
	});
	return asked;
}

test('[mocked previews] the Compose changes: with no difference the status says so', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mock(page, STATES, { ...SETTINGS, compose_path: 'compose.yaml' });
	await mockDiff(page, () => ({ available: true, commit: SHA, diff: { ...CHANGES, services: [], truncated: false } }));
	await goto(page, server);
	const section = page.getByTestId('card-previews').locator('details').filter({ has: page.getByText('What changes in the Compose file: pull request 14', { exact: true }) }).first();
	await section.locator('summary').first().press('Enter');
	await expect(section.getByRole('status')).toHaveText('Changes read: no service is listed as different.');
});

test('[mocked previews] the Compose changes: read when opened, every state in words', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mock(page, STATES, { ...SETTINGS, compose_path: 'compose.yaml' });
	const asked = await mockDiff(page, ({ number }) =>
		number === 14
			? { available: true, commit: SHA, stale: true, diff: CHANGES }
			: number === 13
				? { available: false, reason: 'refused', message: 'The file is refused.', refused: ['services.web.privileged'] }
				: { available: false, reason: 'not_approved', message: 'This commit is not approved, so its file was not read.' }
	);
	await goto(page, server);
	const card = page.getByTestId('card-previews');
	const section = (n: number) => card.locator('details').filter({ has: page.getByText(`What changes in the Compose file: pull request ${n}`, { exact: true }) }).first();
	await expect(section(14)).toBeVisible();
	await expect(section(19)).toHaveCount(0); // closed
	expect(asked).toEqual([]);

	await section(14).locator('summary').first().press('Enter');
	const diff = section(14).getByTestId('compose-diff');
	await expect(section(14).getByRole('status')).toHaveText('Changes read: 3 services listed, new access to the server.');
	for (const text of [
		'web: changed. Compared with the last applied file.',
		'Other published ports: changed',
		'New access to the server: production gets this.',
		'Before: not shown: it holds or looks like a secret. Look at the file.',
		'(cut, look at the file)',
		'It depends on a variable that is not there.',
		'As written in the file: ${RUN_AS}',
		'Volume: not checked',
		'What the file would be refused for here was not looked at.',
		'Start order (depends_on): changed',
		'The name given to what is built.',
		'Never compared: build arguments and labels.',
		'Env files: not compared',
		'ServerDock cannot say whether it differs.',
		'The two differ in characters or in a part that is not shown.',
		'6 variables differ or were not compared',
		'Not every variable that differs is listed.',
		'worker: not compared: nothing is known to differ, but not everything could be compared.',
		'old: removed: the file no longer lists it.',
		'There is more than is listed.',
		'1 service without a difference'
	])
		await expect(diff).toContainText(text);
	await expect(diff.getByText('Variable A')).toBeHidden();
	await diff.getByText('6 variables differ or were not compared').click();
	await expect(diff.getByText('Variable A')).toBeVisible();
	await expect(diff).toContainText('The value differs (not shown).');
	// What the file says is text, never markup.
	await expect(diff).toContainText('<img src=x onerror=alert(1)>');
	await expect(diff.locator('img')).toHaveCount(0);
	await expect(section(14)).toContainText('The file at commit a1b2c3d. The pull request has a newer commit.');
	await expectNoAxeViolations(page, 'previews, compose changes open');
	await noHScroll(page);

	await section(13).locator('summary').first().click();
	await expect(section(13)).toContainText('Not shown. The file is refused.');
	await expect(section(13)).toContainText('services.web.privileged');
	await section(12).locator('summary').first().click();
	await expect(section(12)).toContainText('This commit is not approved');
	expect(asked).toEqual([14, 13, 12]);
	// "Not shown" is asked again at the next opening; what was shown is kept.
	for (const n of [12, 14]) {
		await section(n).locator('summary').first().click();
		await section(n).locator('summary').first().click();
	}
	await expect.poll(() => asked).toEqual([14, 13, 12, 12]);
});

test('[mocked previews] the Compose changes: try again keeps the focus, another state is read again', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await open(page, server, admin);
	await mock(page, STATES, { ...SETTINGS, compose_path: 'compose.yaml' });
	let calls = 0;
	await page.route('**/api/v1/actions/previews.compose_diff', (route) =>
		++calls === 1
			? route.fulfill({ status: 500, json: { error: { code: 'internal', message: 'no luck', request_id: 'x' } } })
			: route.fulfill(json({ project: 'shop', number: 14, available: false, reason: 'not_read', message: 'nothing was read yet.' }))
	);
	await goto(page, server);
	const summary = page.getByText('What changes in the Compose file: pull request 14', { exact: true });
	await summary.click();
	await page.getByRole('button', { name: 'Try again' }).click();
	await expect(page.getByText('Not shown. Nothing was read yet.')).toBeVisible();
	await expect(summary).toBeFocused();
	// The preview's state changes: the section closes, and opening it asks again.
	const changed = STATES.map((p) => (p.number === 14 ? { ...p, state: 'creating' as const } : p));
	await page.route('**/api/v1/actions/previews.list', (route) => route.fulfill(json({ previews: changed })));
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.getByText('Not shown. Nothing was read yet.')).toBeHidden();
	await summary.click();
	await expect.poll(() => calls).toBe(3);
});

test('[mocked previews] the approval of a fork that was never approved says why nothing is shown', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mock(page, STATES, { ...SETTINGS, compose_path: 'compose.yaml' });
	const asked = await mockDiff(page, () => ({ available: true, commit: OLD, diff: CHANGES }));
	await goto(page, server);
	await page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 12' }).click();
	const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
	await expect(dialog).toContainText('not shown: nothing of a fork is fetched before its commit is approved');
	await expect(dialog.getByText('What changes in the Compose file', { exact: true })).toHaveCount(0);
	await expectNoAxeViolations(page, 'previews, approval of a fork');
	await noHScroll(page);
	expect(asked).toEqual([]);
});

test('[mocked previews] the Compose changes in the approval dialog, before the code', async ({ page, server, admin }) => {
	await open(page, server, admin);
	const approved = STATES.map((p) => (p.number === 12 ? { ...p, approved_commit: OLD, applied_commit: OLD } : p));
	await mock(page, approved, { ...SETTINGS, compose_path: 'compose.yaml' });
	const asked = await mockDiff(page, () => ({ available: true, commit: OLD, diff: CHANGES }));
	await goto(page, server);
	await page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 12' }).click();
	const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
	await expect(dialog).toBeVisible();
	expect(asked).toEqual([]);
	// The commands are the stranger's with a Compose file, not the project's.
	await expect(dialog).toContainText('the images and commands of its services, which the Compose file at this commit sets');
	await expect(dialog).not.toContainText('copied from the project');
	await dialog.getByText('What changes in the Compose file', { exact: true }).click();
	const status = dialog.getByRole('status').filter({ hasText: 'not of the commit you are approving' });
	await expect(status).toContainText('These changes are of commit 9f8e7d6, not of the commit you are approving.');
	await expect(status).toContainText('Changes read: 3 services listed, new access to the server.');
	// The older commit's list is folded under a summary of its own.
	await expect(dialog.getByTestId('compose-diff')).toBeHidden();
	await dialog.getByText('Changes of the older commit 9f8e7d6', { exact: true }).click();
	await expect(dialog.getByTestId('compose-diff')).toContainText('New access to the server');
	const summary = await dialog.getByText('What changes in the Compose file', { exact: true }).boundingBox();
	const approve = await dialog.getByRole('button', { name: 'Approve this commit' }).boundingBox();
	expect(summary!.y).toBeLessThan(approve!.y);
	await expectNoAxeViolations(page, 'previews, approval dialog with changes');
	await noHScroll(page);
	expect(asked).toEqual([12]);
});

test('[mocked previews] what one preview may use is said before there is one', async ({ page, server, admin }) => {
	await mock(page, [], SETTINGS);
	await open(page, server, admin);
	await goto(page, server);
	await expect(page.getByTestId('preview-memory')).toContainText('As saved, one preview may use up to 1536 MB in all');
});

test('[mocked previews] switched off: Remove all; a member sees the list without the settings', async ({ page, server, admin }) => {
	await open(page, server, admin);
	const calls = await mock(page, STATES, { ...SETTINGS, enabled: false });
	await goto(page, server);
	await page.getByRole('button', { name: 'Remove all previews' }).click();
	const ask = page.getByRole('dialog', { name: 'Remove all 6 previews of shop?' });
	await expect(ask).toContainText('Pull requests 12, 13, 14, 15, 16, 17.');
	await ask.getByRole('button', { name: 'Remove all' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Removal asked for pull requests 12, 13, 14, 15, 16, 17.' })).toBeVisible();
	expect(calls.map((c) => c.confirm)).toEqual([12, 13, 14, 15, 16, 17].map((n) => `shop-pr-${n}`));

	await page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['previews.list', 'previews.rebuild', 'system.info'] } });
	});
	await page.reload();
	await expect(page.getByTestId('card-previews').getByRole('button', { name: 'Rebuild pull request 17' })).toBeVisible();
	await expect(page.getByTestId('card-preview-settings')).toHaveCount(0);
	for (const name of [/^Approve/, /^Remove/]) await expect(page.getByRole('button', { name })).toHaveCount(0);
	await expectNoAxeViolations(page, 'previews, as a member');
	await noHScroll(page);
});

test('[mocked previews] approve sends the commit that was shown; a newer one is shown and asked for again', async ({ page, server, admin }) => {
	// A dialog's close event is a task of its own. Here it always arrives after the next opening, as it can on a fast answer.
	await page.addInitScript(() =>
		document.addEventListener('close', (e) => {
			if (!e.isTrusted) return;
			e.stopImmediatePropagation();
			setTimeout(() => e.target?.dispatchEvent(new Event('close')), 400);
		}, true)
	);
	await open(page, server, admin);
	const NEW = 'c0ffee1'.padEnd(40, '0');
	// The author's branch name reverses text direction and looks like markup: both stay inside its own run of plain text.
	const hostile = preview(12, { state: 'waiting', fork: true, needs_approval: true, branch: '\u202e<b>approved</b>' });
	let list = [hostile];
	const sent: string[] = [];
	await mock(page, list, SETTINGS);
	await page.route('**/api/v1/actions/previews.list', (route) => route.fulfill(json({ previews: list })));
	await page.route('**/api/v1/actions/previews.approve', (route) => {
		const { sha } = route.request().postDataJSON();
		sent.push(sha);
		if (sha === NEW) return route.fulfill(json(list[0]));
		return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'there is a newer commit, c0ffee1: look at it and approve that one' } }) });
	});
	await goto(page, server);
	await page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 12' }).click();
	const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
	await expect(dialog.locator('bdi')).toHaveText('\u202e<b>approved</b>');
	await expect(dialog.locator('b')).toHaveCount(0);
	// The list changes on the server while the dialog is open: what was shown is what is sent.
	list = [{ ...hostile, commit: NEW }];
	await dialog.getByRole('button', { name: 'Approve this commit' }).click();
	await expect(dialog).toContainText('There is a newer commit than the one you looked at.');
	await expect(dialog).toContainText(NEW);
	await expect(dialog.getByRole('link', { name: /Look at commit c0ffee1/ })).toHaveAttribute('href', `https://gitlab.example.com/acme/shop/-/commit/${NEW}`);
	expect(sent).toEqual([SHA]);
	await expectNoAxeViolations(page, 'previews, a newer commit');
	await dialog.getByRole('button', { name: 'Approve this commit' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Approved c0ffee1 of pull request 12.' })).toBeVisible();
	expect(sent).toEqual([SHA, NEW]);
});

test('[mocked previews] a removal does not ask for a code when the last one is old', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mock(page, STATES, SETTINGS);
	const sent: number[] = [];
	await page.route('**/api/v1/actions/previews.remove', (route) => {
		sent.push(route.request().postDataJSON().number);
		return route.fulfill(json(STATES[0]));
	});
	await goto(page, server);
	await expireStepUp(server);
	await page.getByTestId('card-previews').getByRole('button', { name: 'Remove pull request 14' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Remove preview' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Removal of the preview' })).toBeVisible();
	expect(sent).toEqual([14]);
	await expect(page.getByRole('dialog', { name: 'Confirm it is you' })).toHaveCount(0);
});

test('[mocked previews] Remove all says how many were taken; an approval is reported when the list cannot be read after it', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mock(page, STATES, { ...SETTINGS, enabled: false });
	await page.route('**/api/v1/actions/previews.remove', (route) =>
		route.fulfill(route.request().postDataJSON().number === 14 ? refuse(409, 'conflict', 'its server is being removed') : json(STATES[0])));
	await goto(page, server);
	await page.getByRole('button', { name: 'Remove all previews' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Remove all' }).click();
	await expect(page.getByRole('alert')).toContainText('Removal asked for pull requests 12, 13, 15, 16, 17. Not for pull request 14: its server is being removed.');

	await failList(page);
	await page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 12' }).click();
	const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
	await dialog.getByRole('button', { name: 'Approve this commit' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Approved a1b2c3d of pull request 12.' })).toContainText('The list could not be read again.');
	await expect(page.getByTestId('card-previews')).toBeVisible();
});

test('a refused save is said at its field; a stored secret says why its box is greyed; 200% text does not scroll sideways', async ({ page, server, admin }) => {
	await open(page, server, admin);
	// GitLab with its webhook: the longest hints of the form.
	await mock(page, [], {
		...SETTINGS, forks: false, server: '', waiting_full: false, hook: { path: '/api/v1/hooks/0123456789abcdef0123456789abcdef', has_secret: true },
		variables: [{ service: 'web', name: 'API_KEY', secret: true, build: false }]
	});
	await page.route('**/api/v1/actions/previews.settings_set', (route) => route.fulfill(refuse(400, 'invalid_input', 'base_domain: another project uses it')));
	await goto(page, server);
	const form = page.getByTestId('card-preview-settings');
	await expect(form.getByRole('checkbox', { name: 'Secret (API_KEY, web)' })).toHaveAccessibleDescription('Stored as a secret. Type a new value to change that.');
	await form.getByRole('button', { name: 'Save settings' }).click();
	const alert = page.getByRole('alert');
	await expect(alert).toContainText('Domain for previews: another project uses it');
	await alert.getByRole('link', { name: 'Go to Domain for previews' }).click();
	const domain = form.getByLabel('Domain for previews');
	await expect(domain).toBeFocused();
	await expect(domain).toHaveAttribute('aria-invalid', 'true');
	await expect(domain).toHaveAccessibleDescription(/another project uses it/);
	await expectNoAxeViolations(page, 'previews, a refused save');
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await noHScroll(page);
});

test('[mocked previews] the line at the top of a preview project', async ({ page, server, admin }) => {
	await open(page, server, admin);
	seedService(server, { project: 'shop-pr-13', name: 'web', image: 'nginx:1.27', containerPort: 8080 });
	server.sql(`UPDATE projects SET environment = 'pr-13', environment_of = 'shop' WHERE name = 'shop-pr-13'`);
	await mock(page, STATES, SETTINGS);
	let reads = 0;
	page.on('request', (r) => void (r.url().endsWith('/api/v1/actions/previews.list') && reads++));
	await page.goto(`${server.baseURL}/services/shop-pr-13/web`);
	const line = page.getByTestId('preview-line');
	await expect(line).toContainText('Preview of shop, pull request 13, from a fork or a bot. Deleted on');
	await expect(line.getByRole('link', { name: 'shop' })).toHaveAttribute('href', '/projects/shop/previews');
	await expect(line.getByRole('link', { name: /Pull request 13/ })).toHaveAttribute('href', 'https://gitlab.example.com/acme/shop/-/merge_requests/13');
	await expectNoAxeViolations(page, 'a preview project, the line');
	// Reading the service again does not read the preview again.
	const again = page.waitForResponse('**/api/v1/actions/services.get');
	await (await inAppMenu(page, 'Refresh')).click();
	await again;
	await expect(line).toBeVisible();
	expect(reads).toBe(1);
	await noHScroll(page);
});

test('[mocked domains] a name that a wildcard serves says so under its state on the domains list', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mockDomains(page, [
		dom({ name: 'a.preview.example.com', service: 'shop/web', state: 'secure', message: msg('', 'Served by a wildcard', 'Served with the certificate of *.preview.example.com.', '') }),
		dom({ name: 'b.preview.example.com', service: 'shop/web', state: 'setting_up', message: msg('', '… Waiting for the wildcard', 'The address works when the certificate is there.', '') })
	]);
	await page.goto(`${server.baseURL}/services/shop/web/domains`);
	for (const words of ['Served by a wildcard', 'Waiting for the wildcard']) await expect(page.getByText(words, { exact: true }).filter({ visible: true })).toBeVisible();
	await noHScroll(page);
});

test('[mocked previews] a changed login that the proxy lacks is not called open', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await mock(page, [preview(19, { state: 'active', addresses: ['pr-19-web-shop.preview.example.com'], login_pending: true, preview: 'shop-pr-19' })], SETTINGS);
	await goto(page, server);
	const card = page.getByTestId('card-previews');
	await expect(card.getByText('A changed login has not reached the proxy yet. Until then the old login applies. If there was none, anyone with the address can open the app.').filter({ visible: true })).toBeVisible();
	await expect(card).not.toContainText('Open to everyone who knows the address');
});

// A question, a late answer and the loop after a refusal stay with the project they were about.
const SHOP = [preview(12, { state: 'waiting', fork: true, needs_approval: true }), preview(14, {})];
const BETA = [preview(12, { project: 'beta', state: 'waiting', fork: true, needs_approval: true, commit: OLD }), preview(14, { project: 'beta' })];

/** shop's previews, reached so that two steps back in the history is beta's page, without a reload. */
async function twoProjects(page: Page, server: TestServer, admin: Admin) {
	seedService(server, { project: 'beta', name: 'web', image: 'nginx:1.27', containerPort: 8080 });
	await open(page, server, admin);
	const sent: string[] = [];
	await page.route('**/api/v1/actions/previews.*', (route) => {
		const action = new URL(route.request().url()).pathname.split('/').pop()!;
		const project = route.request().postDataJSON()?.project;
		if (action === 'previews.list') return route.fulfill(json({ previews: project === 'beta' ? BETA : SHOP }));
		if (action === 'previews.settings_get') return route.fulfill(json({ ...SETTINGS, project, max_open: project === 'beta' ? 5 : 3 }));
		sent.push(`${action} ${project}`);
		return route.fulfill(json(SHOP[0]));
	});
	await page.goto(`${server.baseURL}/services`);
	for (const name of ['beta', 'shop']) {
		if (name === 'beta') await page.getByRole('link', { name: 'Previews of beta', exact: true }).click();
		else {
			await page.getByRole('button', { name: 'More for shop' }).click();
			await page.locator('[data-project="shop"]').getByRole('link', { name: 'Previews' }).click();
		}
		await expect(page.getByTestId('card-previews')).toBeVisible();
		// To the other project inside the app (history.go(-2) must come back here): the Projects page, then its card's menu.
		if (name === 'beta') await (isPhone(page) ? toHome(page) : page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Projects', exact: true })).click();
	}
	return sent;
}
async function jump(page: Page) {
	await page.evaluate(() => history.go(-2));
	await expect(page.getByRole('heading', { level: 1, name: 'beta', exact: true })).toBeVisible();
	await expect(page.getByTestId('card-previews')).toBeVisible();
}

test('[mocked previews] a question about one project does not stay over another', async ({ page, server, admin }) => {
	const sent = await twoProjects(page, server, admin);
	const card = page.getByTestId('card-previews');
	await card.getByRole('button', { name: 'Rebuild pull request 14' }).click();
	await expect(page.getByRole('dialog', { name: 'Rebuild the preview of shop, pull request 14?' })).toBeVisible();
	await jump(page);
	await expect(page.getByRole('dialog')).toHaveCount(0);
	await page.evaluate(() => history.go(2));
	await expect(page.getByRole('heading', { level: 1, name: 'shop', exact: true })).toBeVisible();
	await card.getByRole('button', { name: 'Approve pull request 12' }).click();
	await expect(page.getByRole('dialog', { name: 'Approve this commit' })).toContainText('of shop, pull request 12');
	await jump(page);
	await expect(page.getByRole('dialog')).toHaveCount(0);
	expect(sent).toEqual([]);
});

test('[mocked previews] an approval refused after a change of project asks nothing about the other one', async ({ page, server, admin }) => {
	await twoProjects(page, server, admin);
	let answer!: () => void;
	const held = new Promise<void>((r) => (answer = r));
	let asked = 0;
	await page.route('**/api/v1/actions/previews.approve', async (route) => {
		asked++;
		await held;
		await route.fulfill(refuse(409, 'conflict', 'there is a newer commit'));
	});
	await page.getByTestId('card-previews').getByRole('button', { name: 'Approve pull request 12' }).click();
	const dialog = page.getByRole('dialog', { name: 'Approve this commit' });
	await dialog.getByRole('button', { name: 'Approve this commit' }).click();
	await expect.poll(() => asked).toBe(1);
	await jump(page);
	const answered = page.waitForResponse('**/api/v1/actions/previews.approve');
	answer();
	await answered;
	// A turn of the page's loop, in which the question would open.
	await page.getByRole('button', { name: 'Refresh' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
	await expect(page.getByRole('dialog')).toHaveCount(0);
});

test('[mocked previews] the settings are inert while they are saved, and a late answer says nothing elsewhere', async ({ page, server, admin }) => {
	await twoProjects(page, server, admin);
	let answer!: () => void;
	let held = new Promise<void>((r) => (answer = r));
	await page.route('**/api/v1/actions/previews.settings_set', async (route) => {
		await held;
		await route.fulfill(json({ ...SETTINGS, max_open: 3 }));
	});
	const form = page.getByTestId('card-preview-settings');
	const max = form.getByLabel('Previews open at once');
	const inert = () => max.evaluate((el) => el.closest('[inert]') !== null);
	const save = form.getByRole('button', { name: 'Save settings' });
	await max.press('Enter');
	await expect.poll(inert).toBe(true);
	answer();
	await expect(page.getByRole('status').filter({ hasText: 'Saved.' })).toBeVisible();
	expect(await inert()).toBe(false);
	await expect(max).toBeFocused();

	held = new Promise<void>((r) => (answer = r));
	await save.click();
	await expect.poll(inert).toBe(true);
	await jump(page);
	await expect(max).toHaveValue('5');
	const answered = page.waitForResponse('**/api/v1/actions/previews.settings_set');
	answer();
	await answered;
	await page.getByTestId('card-previews').hover();
	await expect(page.getByRole('status').filter({ hasText: 'Saved.' })).toHaveCount(0);
	await expect(max).toHaveValue('5');
});

test('[mocked previews] a save that makes a new webhook secret holds the page until the secret is shown', async ({ page, server, admin }) => {
	await twoProjects(page, server, admin);
	let answer!: () => void;
	const held = new Promise<void>((r) => (answer = r));
	const repository = 'https://gitlab.example.com/acme/other';
	await page.route('**/api/v1/actions/previews.settings_set', async (route) => {
		await held;
		await route.fulfill(json({ ...SETTINGS, repository, hook: { path: '/hooks/previews/abc', has_secret: true }, hook_secret: 'the-new-secret' }));
	});
	const form = page.getByTestId('card-preview-settings');
	await form.getByLabel('Repository', { exact: true }).fill(repository);
	await form.getByRole('button', { name: 'Save settings' }).click();
	await page.evaluate(() => history.go(-2));
	await expect(page.getByRole('status').filter({ hasText: 'Wait for the answer: a secret in it is shown once.' })).toBeVisible();
	await expect(page.getByRole('heading', { level: 1, name: 'shop', exact: true })).toBeVisible();
	answer();
	await expect(page.getByTestId('preview-secret')).toContainText('the-new-secret');
});
