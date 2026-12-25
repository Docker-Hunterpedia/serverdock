import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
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
const SERVERS = { enabled: true, servers: [{ name: 'local', kind: 'local', status: 'connected' }, ...['web-1', 'web-2', 'away'].map((name) => ({ name, kind: 'agent', status: 'connected' }))] };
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
	await select.selectOption('web-1');
	await expect(rows).toContainText(['web-1-image:1']);
	await expect(page.getByText('panel-image:1')).toHaveCount(0);
	await expect(page.getByTestId('docker-mode')).toContainText('web-1 is in the mode “view”: everything Docker holds there is shown, and nothing that is not ServerDock’s can be removed from here.');
	await expect(page.getByTestId('docker-mode')).toContainText('/etc/serverdock-agent/agent.env');
	await expect(page.getByRole('button', { name: /^Review/ })).toHaveCount(0);
	await expect(page.getByRole('link', { name: 'Volumes (0)' })).toHaveAttribute('href', '/docker/volumes?server=web-1');
	await noSideways(page);
	await expectNoAxeViolations(page, 'Docker of a server in view');
	await select.selectOption('web-2');
	await expect(page.getByTestId('docker-mode')).toContainText('unused things that are not ServerDock’s can be removed here');
	await page.getByRole('button', { name: 'Review unused images (1)' }).click();
	await expect(page.getByRole('dialog', { name: 'Remove unused images on web-2' })).toContainText('Nothing to clean up here.');
	expect(previews).toEqual([{ kind: 'images', server: 'web-2' }]);
	await page.keyboard.press('Escape');
	// A server that cannot be asked: its sentence, and no list of the server before.
	await select.selectOption('away');
	await expect(page.getByRole('alert').filter({ hasText: 'away is not connected. Its Docker objects are not known now.' })).toBeVisible();
	await expect(rows).toHaveCount(0);
	await select.selectOption('');
	await expect(rows).toContainText(['panel-image:1']);
});

test('the clean-up and the disk use of a server: its name is sent, and what is not read is not a number', async ({ page, server, admin }) => {
	await mockAction(page, 'servers.list', SERVERS);
	await mockAction(page, 'housekeeping.status', { auto_cleanup: true, update_check: true, auto_update: { policies: 0, paused: 0, due: 0 }, last_run_ok: true, schedule: 'Once a day' });
	const sent: unknown[] = [];
	const preview = (s?: string) => ({ images: [{ id: `sha256:${'1'.repeat(64)}`, refs: [`${s ?? 'panel'}-old:1`], size: 1000 }], images_bytes: 1000, kept: 1, summary: `1 image of ${s ?? 'this server'} can be removed.` });
	await byServer(page, 'cleanup.preview', (i) => [200, preview(i.server)], sent);
	await byServer(page, 'housekeeping.disk', (i) => [200, { sampled_at: AT, complete: true, disk: null, rows: i.server ? [{ key: 'build_cache', bytes: 5000, reclaimable: null }] : [], other: { unknown_reason: 'not worked out: the disk is not read' } }], sent);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/housekeeping`);
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of this server can be removed.');
	sent.length = 0;
	await page.getByLabel('Server', { exact: true }).selectOption('web-1');
	await expect(page.getByTestId('cleanup-summary')).toHaveText('1 image of web-1 can be removed.');
	await expect(page.getByRole('heading', { name: 'Disk cleanup on web-1' })).toBeVisible();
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
	await dialog.getByLabel('Type images to confirm').fill('images');
	await dialog.getByRole('button', { name: 'Clean up' }).click();
	await expect.poll(() => runs).toEqual([{ server: 'web-1' }]);
});
