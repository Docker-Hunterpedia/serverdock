import { expect, expectNoAxeViolations, isPhone, signIn, test } from './fixtures';
import { mockAction, mockActionError, mockServices } from './seed';

// The Docker page (plan 0022 step 7): the four tabs, the unknown and cut states, and the prune dialogs. Docker's
// answers are mocked; nothing here reaches a real Docker, so no object is ever removed.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-11T10:00:00Z';
const hex = (n: number) => n.toString(16).padStart(64, '0');
const sd = { class: 'serverdock', links: [{ project: 'shop', service: 'api' }] };
const foreign = { class: 'foreign' };
const container = (n: number, name: string, state: string, managed: object = foreign) => ({ id: hex(n), name, image: 'img:1', state, status: state === 'running' ? 'Up 3 days' : 'Exited (0) 3 months ago', created: AT, ports: [], managed });
const info = (total: number, over: object = {}) => ({ total, ...over });
const inv = (over: object = {}) => ({
	sampled_at: AT,
	containers: [container(1, 'sd-shop-api-d1-a1', 'running', sd), container(2, 'plausible', 'running'), container(3, 'redis-dev', 'exited'), container(4, 'quirky_hopper', 'created')],
	images: [{ id: `sha256:${hex(9)}`, tags: ['node:20'], size: 980_000_000, created: AT, used_by: { known: true, names: [] }, managed: foreign }],
	volumes: [{ name: 'blog_uploads', driver: 'local', used_by: { known: true, names: [] }, managed: foreign }],
	networks: [{ id: hex(20), name: 'test-net', driver: 'bridge', used_by: { known: true, names: [] }, managed: foreign }],
	containers_info: info(4),
	images_info: info(1),
	volumes_info: info(1),
	networks_info: info(1),
	cleanup: { containers: 2, images: 1, volumes: 1, networks: 1 },
	...over
});
const item = (n: number, label: string, over: object = {}) => ({ ref: hex(n), fingerprint: AT, label, detail: 'Exited (0) 3 months ago', bytes: 100_000_000, preselect: true, ...over });
const preview = (kind: string, items: object[], over: object = {}) => ({ kind, sampled_at: AT, items, total: items.length, bytes_wording: 'about', ...over });

async function open(page: import('@playwright/test').Page, server: { baseURL: string }, admin: unknown, answer: object = inv()) {
	await mockServices(page, []);
	await mockAction(page, 'docker.inventory', answer);
	await signIn(page, server as never, admin as never);
	await page.goto(`${server.baseURL}/docker/containers`);
}

test.describe('Docker page', () => {
	test('the four tabs, the managed-by words, the filters and the clean-up bar', async ({ page, server, admin }) => {
		await open(page, server, admin);
		await expect(page.getByRole('heading', { name: 'Docker', level: 1 })).toBeVisible();
		await expect(page.getByRole('link', { name: 'Containers 4' })).toHaveAttribute('aria-current', 'page');
		expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), 'the page scrolls sideways').toBeLessThanOrEqual(0);
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click(); // the nav is closed behind Menu below 900 px
		await expect(page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Docker' })).toHaveAttribute('aria-current', 'true'); // the page open is one of Docker's lists
		if (isPhone(page)) await page.getByRole('button', { name: 'Menu', exact: true }).click(); // and closed again, so the page is as it was
		const row = page.locator('[data-row]:visible');
		await expect(row).toHaveCount(4);
		await expect(row.filter({ hasText: 'sd-shop-api-d1-a1' }).getByRole('link', { name: 'shop/api' })).toHaveAttribute('href', '/services/shop/api');
		await expect(row.filter({ hasText: 'plausible' })).toContainText("Not ServerDock's");
		await page.getByLabel('Filter').fill('redis');
		await expect(page.getByRole('status').filter({ hasText: 'matching' })).toHaveText('Showing 1 of 1 matching');
		await page.getByLabel('Filter').fill('');
		if (isPhone(page)) await page.getByRole('button', { name: /^Filters/ }).click();
		await page.getByLabel('Show', { exact: true }).selectOption('sd');
		await expect(row).toHaveCount(1);
		await page.getByLabel('Show', { exact: true }).selectOption('all');
		await page.getByRole('button', { name: 'Clean up' }).click();
		await expect(page.getByRole('button', { name: /^Stopped containers \(2\)/ })).toBeVisible();
		await page.keyboard.press('Escape');
		await expectNoAxeViolations(page, 'Docker, containers');
		for (const [tab, text] of [['Images 1', 'node:20'], ['Volumes 1', 'blog_uploads'], ['Networks 1', 'test-net']] as const) {
			await page.getByRole('link', { name: tab }).click();
			await expect(page.getByRole('link', { name: tab })).toHaveAttribute('aria-current', 'page');
			await expect(page.locator('[data-row]:visible').first()).toContainText(text);
		}
	});

	test('a list that could not be read is unknown, never empty; a cut list says so', async ({ page, server, admin }) => {
		await open(page, server, admin, inv({ containers: [], containers_info: info(0, { failed: true }), images_info: info(1200, { truncated: true }) }));
		await expect(page.getByRole('alert').filter({ hasText: 'Status unknown' })).toContainText('empty list would say there is nothing');
		await expect(page.locator('tr[data-row]')).toHaveCount(0);
		await expect(page.getByRole('link', { name: 'Containers', exact: true })).toBeVisible(); // no count for an unknown list
		await page.getByRole('link', { name: /Images/ }).click();
		await expect(page.getByText('Showing the newest 1 of 1200 images.')).toBeVisible();
	});

	test('a failed read shows the error and no stale list', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockServices(page, []);
		await mockActionError(page, 'docker.inventory', 503, 'unavailable', 'Docker is not answering.');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/docker/containers`);
		await expect(page.getByRole('alert').filter({ hasText: 'Docker is not answering.' })).toBeVisible();
		await expect(page.locator('tr[data-row]')).toHaveCount(0);
	});

	test('the stopped containers dialog: preselected, typed confirmation gates the button, the result is said item by item', async ({ page, server, admin }) => {
		let sent: { items?: { ref: string }[] } | undefined;
		await mockAction(page, 'docker.prune_preview', preview('containers', [item(3, 'redis-dev'), item(4, 'quirky_hopper', { bytes: 0 })]));
		await page.route('**/api/v1/actions/docker.prune', async (route) => {
			sent = route.request().postDataJSON();
			expect(route.request().headers()['x-confirm'] ?? route.request().headers()['confirm'] ?? '').toBeDefined();
			await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { kind: 'containers', outcomes: [{ ref: hex(3), status: 'removed' }, { ref: hex(4), status: 'kept', reason: 'it is running now' }], removed: 1, kept: 1, not_tried: 0, summary: 'Done: 1 container removed (about 100 MB). 1 kept: it is running now.' } }) });
		});
		await open(page, server, admin);
		await page.getByRole('button', { name: 'Clean up', exact: true }).click();
		await page.getByRole('button', { name: /^Stopped containers \(2\)/ }).click();
		const d = page.getByRole('dialog', { name: 'Remove stopped containers' });
		await expect(d.getByLabel(/redis-dev/)).toBeChecked();
		await expect(d.getByText('2 of 2 selected')).toBeVisible();
		await expectNoAxeViolations(page, 'Docker, prune dialog');
		const go = d.getByRole('button', { name: 'Remove 2 containers' });
		await expect(go).toHaveAttribute('aria-disabled', 'true');
		// A disabled-looking button is not clicked (Playwright waits for it to be enabled): Enter in the empty field submits.
		await d.getByLabel(/^Type prune 2 containers/).press('Enter');
		await expect(d.getByRole('status').filter({ hasText: 'Type prune 2 containers exactly.' }).first()).toBeAttached();
		expect(sent).toBeUndefined(); // refused before any request
		await d.getByLabel(/^Type prune 2 containers/).fill('prune 2 containers');
		await d.getByLabel(/quirky_hopper/).uncheck();
		await expect(d.getByRole('button', { name: 'Remove 1 container' })).toHaveAttribute('aria-disabled', 'true'); // the typed number no longer matches
		await d.getByLabel(/^Type prune 1 containers/).fill('prune 1 containers');
		await d.getByRole('button', { name: 'Remove 1 container' }).click();
		await expect(d.getByRole('status').filter({ hasText: 'Done: 1 container removed' }).first()).toBeVisible();
		expect(sent?.items?.map((i) => i.ref)).toEqual([hex(3)]);
		await d.getByRole('button', { name: 'Close' }).click();
		await expect(d).toBeHidden();
	});

	test('volumes: nothing ticked, no Select all, the acknowledgement and the typed name are both needed', async ({ page, server, admin }) => {
		await mockAction(page, 'docker.prune_preview', preview('volumes', [{ ref: 'blog_uploads', fingerprint: AT, label: 'blog_uploads', detail: 'local', preselect: false }]));
		await open(page, server, admin);
		await page.getByRole('link', { name: /Volumes/ }).click();
		await page.getByRole('button', { name: 'Clean up', exact: true }).click();
		await page.getByRole('button', { name: /^Unused volumes \(1\)/ }).click();
		const d = page.getByRole('dialog', { name: 'Delete unused volumes' });
		await expect(d.getByText('This deletes data.')).toBeVisible();
		await expect(d.getByRole('button', { name: 'Select all' })).toHaveCount(0);
		await expect(d.getByLabel(/blog_uploads/)).not.toBeChecked();
		await d.getByLabel(/blog_uploads/).check();
		await d.getByLabel(/^Type the volume's name/).fill('blog_uploads');
		await expect(d.getByRole('button', { name: 'Delete 1 volume' })).toHaveAttribute('aria-disabled', 'true'); // not acknowledged
		await d.getByLabel(/I understand/).check();
		await expect(d.getByRole('button', { name: 'Delete 1 volume' })).not.toHaveAttribute('aria-disabled', 'true');
		await d.getByRole('button', { name: 'Cancel' }).click();
		await expect(d).toBeHidden();
	});

	test('a lost connection says the removal may or may not have happened; Escape closes a dialog and gives focus back', async ({ page, server, admin }) => {
		await mockAction(page, 'docker.prune_preview', preview('networks', [item(20, 'test-net', { bytes: undefined, detail: 'bridge' })]));
		await page.route('**/api/v1/actions/docker.prune', (r) => r.abort());
		await open(page, server, admin);
		await page.getByRole('link', { name: /Networks/ }).click();
		const opener = page.getByRole('button', { name: 'Clean up', exact: true });
		await opener.click();
		await page.getByRole('button', { name: /^Unused networks \(1\)/ }).click();
		const d = page.getByRole('dialog', { name: 'Remove unused networks' });
		await d.getByLabel(/^Type prune 1 networks/).fill('prune 1 networks');
		await d.getByRole('button', { name: 'Remove 1 network' }).click();
		await expect(d.getByRole('alert')).toContainText('may or may not have happened');
		await d.getByRole('button', { name: 'Close' }).click();
		await opener.click();
		await page.getByRole('button', { name: /^Unused networks \(1\)/ }).click();
		await expect(d).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
		await expect(opener).toBeFocused();
	});
});
