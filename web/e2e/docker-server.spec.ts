import { expect, expectNoAxeViolations, signIn, test, isPhone } from './fixtures';
import { mockAction, mockServices } from './seed';
import type { Page } from '@playwright/test';

// Plan 0046 C: Docker and the clean-up of an enrolled server. All answers are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-20T10:00:00Z';
const info = (total: number) => ({ total });
const image = { id: `sha256:${'9'.repeat(64)}`, tags: ['node:20'], size: 1000, created: AT, used_by: { known: true, names: [] }, managed: { class: 'foreign' } };
const inv = (server?: string, mode?: string) => ({
	sampled_at: AT,
	...(server ? { server, mode } : {}),
	containers: [],
	images: [{ ...image, tags: [server ? `${server}-image:1` : 'panel-image:1'] }],
	volumes: [],
	networks: [],
	containers_info: info(0),
	images_info: info(1),
	volumes_info: info(0),
	networks_info: info(0),
	cleanup: { containers: 0, images: 1, volumes: 0, networks: 0 }
});
const SERVERS = { enabled: true, servers: [{ name: 'local', kind: 'local', status: 'connected' }, ...['web-1', 'web-2', 'away'].map((name) => ({ name, kind: 'agent', status: 'connected' })), { name: 'new-one', kind: 'agent', status: 'pending' }, { name: 'gone', kind: 'agent', status: 'revoked' }] };
/** The first call is refused for want of a fresh code, so that the two-factor dialog opens. */
async function stepUpFirst(page: Page, action: string, answer: unknown, sent: unknown[]) {
	await page.route(`**/api/v1/actions/${action}`, (r) => {
		sent.push(r.request().postDataJSON());
		if (sent.length === 1) return r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'A fresh code is needed.' } }) });
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: answer }) });
	});
	await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ contentType: 'application/json', body: '{}' }));
}
const preview = (s?: string) => ({ images: [{ id: `sha256:${'1'.repeat(64)}`, refs: [`${s ?? 'panel'}-old:1`], size: 1000 }], images_bytes: 1000, kept: 1, summary: `1 image of ${s ?? 'this server'} can be removed.` });
async function housekeeping(page: Page, sent: unknown[] = []) {
	await mockAction(page, 'servers.list', SERVERS);
	await mockAction(page, 'housekeeping.status', { auto_cleanup: true, update_check: true, auto_update: { policies: 0, paused: 0, due: 0 }, last_run_ok: true, schedule: 'Once a day' });
	await byServer(page, 'cleanup.preview', (i) => [200, preview(i.server)], sent);
	await byServer(page, 'housekeeping.disk', (i) => [200, { sampled_at: AT, complete: true, disk: null, rows: i.server ? [{ key: 'build_cache', bytes: 5000, reclaimable: null }] : [], other: { unknown_reason: 'not worked out: the disk is not read' } }]);
}
const noSideways = (page: Page) => expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

/** Answers by the input's server, and keeps what was asked. */
async function byServer(page: Page, action: string, answer: (input: { server?: string }) => [number, unknown], sent: unknown[] = []) {
	await page.route(`**/api/v1/actions/${action}`, (r) => {
		const input = r.request().postDataJSON() as { server?: string };
		sent.push(input);
		const [status, body] = answer(input);
		return r.fulfill({ status, contentType: 'application/json', body: JSON.stringify(status === 200 ? { data: body } : { error: { code: 'unavailable', message: body } }) });
	});
}

test('each server has its own lists and says its mode; nothing is removed where the mode does not allow it', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockServices(page, []);
	await mockAction(page, 'servers.list', SERVERS);
	const modes: Record<string, string> = { 'web-1': 'view', 'web-2': 'clean' };
	await byServer(page, 'docker.inventory', (i) => (i.server === 'away' ? [503, 'away is not connected. Its Docker objects are not known now.'] : [200, inv(i.server, i.server && modes[i.server])]));
	const previews: unknown[] = [];
	await byServer(page, 'docker.prune_preview', () => [200, { kind: 'images', sampled_at: AT, items: [], total: 0 }], previews);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/docker/images`);
	const rows = page.locator('[data-row]:visible');
	await expect(rows).toContainText(['panel-image:1']);
	await expect(page.getByTestId('docker-mode')).toHaveCount(0);
	const select = page.getByLabel('Server', { exact: true });
	const servers = page.getByRole('navigation', { name: 'Servers' });
	/** Beside a wide screen's page the servers are a list of links; on a phone, a choice on the page. */
	const pick = async (name: string) => {
		if (isPhone(page)) await select.selectOption(name);
		else await servers.getByRole('link', { name: new RegExp(`^${name || 'This server'} `) }).click();
	};
	// A server that was never connected, or is revoked, has nothing to answer: no link of theirs asks it for its Docker.
	if (isPhone(page)) await expect(select.locator('option')).toHaveText(['This server', 'web-1', 'web-2', 'away']);
	else for (const name of ['new-one', 'gone']) await expect(servers.getByRole('link', { name: new RegExp(`^${name} `) })).toHaveAttribute('href', `/servers/${name}`);
	if (isPhone(page)) await select.focus();
	await pick('web-1');
	await expect(rows).toContainText(['web-1-image:1']);
	// The choice stays focused (or is marked as the current one), and what is shown now is said.
	if (isPhone(page)) await expect(select).toBeFocused();
	else await expect(servers.getByRole('link', { name: /^web-1 / })).toHaveAttribute('aria-current', 'true');
	await expect(page.getByRole('status').filter({ hasText: 'Showing Docker on web-1.' })).toHaveCount(1);
	await expect(page.getByText('panel-image:1')).toHaveCount(0);
	await expect(page.getByTestId('docker-mode')).toContainText('web-1 is in the mode “view”: everything Docker holds there is shown, and nothing that is not ServerDock’s can be removed from here.');
	await expect(page.getByTestId('docker-mode')).toContainText('/etc/serverdock-agent/agent.env');
	await expect(page.getByRole('button', { name: /^Review/ })).toHaveCount(0);
	await expect(page.getByRole('link', { name: 'Volumes (0)' })).toHaveAttribute('href', '/docker/volumes?server=web-1');
	await noSideways(page);
	await expectNoAxeViolations(page, 'Docker of a server in view');
	await pick('web-2');
	await expect(page.getByTestId('docker-mode')).toContainText('unused things that are not ServerDock’s can be removed here');
	await page.getByRole('button', { name: 'Review unused images (1)' }).click();
	await expect(page.getByRole('dialog', { name: 'Remove unused images on web-2' })).toContainText('Nothing to clean up here.');
	expect(previews).toEqual([{ kind: 'images', server: 'web-2' }]);
	await page.keyboard.press('Escape');
	// A server that cannot be asked: its sentence, and no list of the server before.
	await pick('away');
	await expect(page.getByRole('alert').filter({ hasText: 'away is not connected. Its Docker objects are not known now.' })).toBeVisible();
	await expect(rows).toHaveCount(0);
	await pick('');
	await expect(rows).toContainText(['panel-image:1']);
});

test('the clean-up and the disk use of a server: its name is sent, and what is not read is not a number', async ({ page, server, admin }) => {
	await mockAction(page, 'servers.list', SERVERS);
	await mockAction(page, 'housekeeping.status', { auto_cleanup: true, update_check: true, auto_update: { policies: 0, paused: 0, due: 0 }, last_run_ok: true, schedule: 'Once a day' });
	const sent: unknown[] = [];
	await byServer(page, 'cleanup.preview', (i) => [200, preview(i.server)], sent);
	await byServer(page, 'housekeeping.disk', (i) => [200, { sampled_at: AT, complete: true, disk: null, rows: i.server ? [{ key: 'build_cache', bytes: 5000, reclaimable: null }] : [], other: { unknown_reason: 'not worked out: the disk is not read' } }], sent);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/housekeeping`);
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of this server can be removed.');
	sent.length = 0;
	const which = page.getByLabel('Server', { exact: true });
	await which.focus();
	await which.selectOption('web-1');
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of web-1 can be removed.');
	await expect(page.getByRole('heading', { name: 'Disk cleanup on web-1' })).toBeVisible();
	await expect(which).toBeFocused();
	await expect(page.getByRole('status').filter({ hasText: 'Disk use of web-1 read.' })).toHaveCount(1);
	const disk = page.getByTestId('disk-use');
	await expect(disk).toContainText("Not worked out: the size and free space of web-1's disk are not read.");
	await expect(disk.getByRole('button', { name: 'Empty build cache' })).toHaveCount(0);
	await expect(disk.getByRole('link', { name: 'Docker page' })).toHaveAttribute('href', '/docker?server=web-1');
	expect(sent).toEqual(expect.arrayContaining([{ server: 'web-1' }, { server: 'web-1' }]));
	expect(sent).toHaveLength(2);
	await noSideways(page);
	await expectNoAxeViolations(page, 'clean-up of a server');
	const runs: unknown[] = [];
	await byServer(page, 'cleanup.run', () => [200, preview('web-1')], runs);
	await page.getByTestId('cleanup').getByRole('button', { name: 'Clean up now' }).click();
	const dialog = page.getByRole('dialog', { name: 'Clean up the disk of web-1 now?' });
	// For an enrolled server the word alone is not enough.
	await dialog.getByLabel('Type images on web-1 to confirm').fill('images');
	await expect(dialog.getByRole('button', { name: 'Clean up' })).toHaveAttribute('aria-disabled', 'true');
	await dialog.getByLabel('Type images on web-1 to confirm').fill('images on web-1');
	const confirm: string[] = [];
	page.on('request', (r) => r.url().endsWith('cleanup.run') && confirm.push(r.headers()['sd-confirm']));
	await dialog.getByRole('button', { name: 'Clean up' }).click();
	await expect.poll(() => runs).toEqual([{ server: 'web-1' }]);
	expect(confirm).toEqual(['images on web-1']);
});

test('the links to the Docker of a server open that server, not this one', async ({ page, server, admin }) => {
	await housekeeping(page);
	await mockServices(page, []);
	await mockAction(page, 'servers.get', { name: 'web-1', kind: 'agent', status: 'connected', connected: true, projects: 0, services: 0, apps: [], caps: ['deploy'] });
	await byServer(page, 'docker.inventory', (i) => [200, inv(i.server, i.server && 'view')]);
	await signIn(page, server, admin);
	for (const [from, link] of [['/settings/housekeeping?server=web-1', 'Docker page'], ['/servers/web-1', 'What it holds, and what the panel may remove']]) {
		await page.goto(`${server.baseURL}${from}`);
		await page.getByRole('link', { name: link }).click();
		await expect(page).toHaveURL(`${server.baseURL}/docker/containers?server=web-1`);
		await expect(page.getByTestId('docker-mode')).toContainText('web-1 is in the mode “view”');
	}
});

test('a clean-up is of the server its dialog named: Back closes the dialog and nothing is sent', async ({ page, server, admin }) => {
	await housekeeping(page);
	const runs: unknown[] = [];
	await byServer(page, 'cleanup.run', () => [200, preview()], runs);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/housekeeping`);
	const select = page.getByLabel('Server', { exact: true });
	const now = page.getByTestId('cleanup').getByRole('button', { name: 'Clean up now' });
	const summary = page.getByTestId('cleanup-summary');
	// From web-1 back to this server, and from web-2 back to web-1.
	for (const [first, then, back] of [[undefined, 'web-1', 'this server'], ['web-1', 'web-2', 'web-1']] as const) {
		if (first) await select.selectOption(first);
		await select.selectOption(then);
		await expect(summary).toHaveText(`1 image of ${then} can be removed.`);
		await now.click();
		const dialog = page.getByRole('dialog', { name: `Clean up the disk of ${then} now?` });
		await expect(dialog).toBeVisible();
		await page.goBack();
		await expect(summary).toHaveText(`1 image of ${back} can be removed.`);
		await expect(page.getByRole('dialog')).toHaveCount(0);
	}
	expect(runs).toEqual([]);
});

test('the code is asked for the named server, the repeat goes there, and a late result says which', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await housekeeping(page);
	const sent: unknown[] = [];
	await stepUpFirst(page, 'cleanup.run', { ...preview('web-1'), summary: 'removed 1 image.' }, sent);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/housekeeping`);
	await page.getByLabel('Server', { exact: true }).selectOption('web-1');
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of web-1 can be removed.');
	await page.getByTestId('cleanup').getByRole('button', { name: 'Clean up now' }).click();
	const dialog = page.getByRole('dialog', { name: 'Clean up the disk of web-1 now?' });
	await dialog.getByLabel('Type images on web-1 to confirm').fill('images on web-1');
	await dialog.getByRole('button', { name: 'Clean up' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to clean up the disk of web-1');
	await page.goBack();
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of this server can be removed.');
	await step.getByLabel('Code from your authenticator').fill('123456');
	await step.getByRole('button', { name: 'Clean up' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Done on web-1: removed 1 image.' })).toBeVisible();
	expect(sent).toEqual([{ server: 'web-1' }, { server: 'web-1' }]);

	// A failure is said with its server too, and what is listed is read again.
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of web-2 can be removed.');
	const reads: unknown[] = [];
	await page.unroute('**/api/v1/actions/cleanup.preview');
	await byServer(page, 'cleanup.preview', (i) => [200, preview(i.server)], reads);
	await page.unroute('**/api/v1/actions/cleanup.run');
	await byServer(page, 'cleanup.run', () => [503, 'web-2 is not connected.'], []);
	await page.getByTestId('cleanup').getByRole('button', { name: 'Clean up now' }).click();
	const again = page.getByRole('dialog', { name: 'Clean up the disk of web-2 now?' });
	await again.getByLabel('Type images on web-2 to confirm').fill('images on web-2');
	await again.getByRole('button', { name: 'Clean up' }).click();
	await expect(page.getByRole('alert').filter({ hasText: 'The cleanup on web-2 failed: web-2 is not connected.' })).toBeVisible();
	await expect.poll(() => reads).toEqual([{ server: 'web-2' }]);
});

test('a Docker removal is of the server its dialog named', async ({ page, server, admin }) => {
	await mockAction(page, 'servers.list', SERVERS);
	await byServer(page, 'docker.inventory', (i) => [200, inv(i.server, i.server && 'clean')]);
	const item = { ref: `sha256:${'9'.repeat(64)}`, fingerprint: 'f', label: 'old:1', preselect: true, bytes: 1000 };
	await byServer(page, 'docker.prune_preview', () => [200, { kind: 'images', sampled_at: AT, items: [item], total: 1 }]);
	const sent: { server?: string }[] = [];
	await stepUpFirst(page, 'docker.prune', { summary: 'Removed 1 image.', outcomes: [] }, sent);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/docker/images`);
	const pick = async (name: string) => {
		if (isPhone(page)) await page.getByLabel('Server', { exact: true }).selectOption(name);
		else await page.getByRole('navigation', { name: 'Servers' }).getByRole('link', { name: new RegExp(`^${name} `) }).click();
	};
	const review = page.getByRole('button', { name: 'Review unused images (1)' });
	const dialog = page.getByRole('dialog', { name: 'Remove unused images on web-1' });
	await pick('web-1');
	await review.click();
	await expect(dialog).toBeVisible();
	await page.goBack();
	await expect(page.getByRole('dialog')).toHaveCount(0);
	expect(sent).toEqual([]);

	await pick('web-1');
	await review.click();
	await expect(dialog.locator('label[for^="pd-t-"]')).toHaveText('Type prune 1 images on web-1 to confirm');
	const confirm: string[] = [];
	page.on('request', (r) => r.url().endsWith('docker.prune') && confirm.push(r.headers()['sd-confirm']));
	await dialog.getByRole('textbox').fill((await dialog.locator('label[for^="pd-t-"]').innerText()).replace(/^Type (.*) to confirm$/, '$1'));
	await dialog.getByRole('button', { name: 'Remove 1 image' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to remove from Docker on web-1');
	await page.goBack();
	await expect(dialog).toBeVisible();
	await step.getByLabel('Code from your authenticator').fill('123456');
	await step.getByRole('button', { name: 'Remove' }).click();
	await expect(dialog.getByRole('heading', { name: 'Removed 1 image.' })).toBeVisible();
	expect(sent.map((s) => s.server)).toEqual(['web-1', 'web-1']);
	expect(confirm).toEqual(['prune 1 images on web-1', 'prune 1 images on web-1']);
});

test('an agent that is too old is said, with the way to upgrade it; a clean-up that stopped early is not called done', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await housekeeping(page);
	const old = { error: { code: 'server_agent_old', message: 'the agent on web-1 is older than this feature: upgrade it on the Servers page, then try again' } };
	for (const action of ['docker.inventory', 'cleanup.preview'])
		await page.route(`**/api/v1/actions/${action}`, (r) => {
			const at = (r.request().postDataJSON() as { server?: string }).server;
			return at === 'web-1' ? r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify(old) }) : r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: action === 'docker.inventory' ? inv(at, 'view') : preview(at) }) });
		});
	await signIn(page, server, admin);
	for (const path of ['/docker/containers?server=web-1', '/settings/housekeeping?server=web-1']) {
		await page.goto(`${server.baseURL}${path}`);
		await expect(page.getByRole('main')).toContainText('the agent on web-1 is older than this feature');
		await expect(page.getByRole('link', { name: 'Upgrade the agent on web-1' })).toHaveAttribute('href', '/servers/web-1');
		await noSideways(page);
	}
	await byServer(page, 'cleanup.run', () => [200, { ...preview('web-2'), skipped: 'a deploy started', summary: '0 images removed (up to 0 B); a deploy started.' }]);
	await page.getByLabel('Server', { exact: true }).selectOption('web-2');
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of web-2 can be removed.');
	await expect(page.getByRole('link', { name: /^Upgrade the agent/ })).toHaveCount(0);
	await page.getByTestId('cleanup').getByRole('button', { name: 'Clean up now' }).click();
	const dialog = page.getByRole('dialog', { name: 'Clean up the disk of web-2 now?' });
	await dialog.getByLabel('Type images on web-2 to confirm').fill('images on web-2');
	await dialog.getByRole('button', { name: 'Clean up' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Not finished on web-2: 0 images removed' })).toBeVisible();
});
