import type { Page } from '@playwright/test';
import { countApiRequests, CUE, expect, expectKeyboardScrollableTable, expectNoAxeViolations, isPhone, signIn, tab, test, target } from './fixtures';
import { attentionKind, mockAction, mockActivity, mockExposure, mockServices, seedService, seedThreeServices, serviceFixture } from './seed';

// Plan 0004 step 12: Services list, New service, Overview. The implementer's smoke
// tests; the tester extends them to every listed screen state in all 8 projects.
test.use({ storageState: { cookies: [], origins: [] } });

test('Overview and Services are empty on a new server', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible();
	await expect(page.getByRole('button', { name: 'Create your first project' })).toBeVisible();
	await expect(page.getByTestId('empty-card').getByRole('link', { name: 'an image' })).toHaveAttribute('href', '/services/new');
	await expectNoAxeViolations(page, 'Projects, empty');
	await page.goto(`${server.baseURL}/services`);
	await expect(page.getByRole('heading', { name: 'Services', level: 1 })).toBeVisible();
	await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible();
	await expectNoAxeViolations(page, 'Services, empty');
});

test('seeded services are grouped by project and show unknown without Docker', async ({ page, server, admin }) => {
	seedThreeServices(server);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services`);
	await expect(page.getByRole('heading', { name: 'shop', level: 2 })).toBeVisible();
	await expect(page.getByRole('heading', { name: 'blog', level: 2 })).toBeVisible();
	const api = page.locator('[data-row="shop/api"]:visible');
	await expect(api).toContainText('Unknown'); // no Docker socket: the events stream is down
	await expect(page.locator('[data-row="blog/web"]:visible')).toContainText('Not deployed');
	await expectNoAxeViolations(page, 'Services, seeded');
});

test('Overview lists what needs attention and sends nothing while idle', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', needsAttention: 'previous_version_down', deploys: [{ number: 1, status: 'failed', appSafe: 'no', live: false }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	const list = page.getByTestId('needs-attention');
	await expect(list).toContainText('shop/api');
	await expect(list).toContainText('Last deploy #1 failed');
	await expect(list).toContainText('previous version did not come back');
	const reqs = countApiRequests(page);
	await page.waitForTimeout(3000);
	expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
});



// ---- plan 0004 step 12, the tester's additions ----------------------------------------

// Widths from the 900 px card-to-table switch (plan 0016 D6; it was 768 px) up to a 1040 px window.
const TABLET_WIDTHS = [900, 920, 960, 1000, 1040];
const pageOverflow = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
const MOCK_FOUR = () => [
	serviceFixture({ project: 'shop', name: 'api', state: 'running', public_port: 8081, active_deploy: 2 }),
	serviceFixture({
		project: 'shop',
		name: 'worker',
		state: 'exited',
		container_port: null,
		last_deploy: { number: 3, kind: 'deploy', status: 'failed', created_at: '2026-11-21T08:30:00.000Z', finished_at: '2026-11-21T08:31:00.000Z', app_safe: 'yes', image_ref: 'registry.example.com/shop/worker:2.4.1' }
	}),
	serviceFixture({ project: 'blog', name: 'web', state: 'missing', image_ref: 'ghost:5' }),
	serviceFixture({ project: 'blog', name: 'cache', state: 'unknown', image_ref: 'redis:7' })
];

async function openNew(page: Page, server: { baseURL: string }, advanced = false) {
	await page.goto(`${server.baseURL}/services/new`);
	await expect(page.getByRole('heading', { name: 'Deploy a Docker image', level: 1 })).toBeVisible();
	// The public port, the health check, the strategy and the timings are behind Advanced.
	if (advanced) await page.getByText('Advanced', { exact: true }).click();
}

test.describe('Services list screen states', () => {
	test('three seeded services in two projects: table or cards, no axe violations, captions and rows', async ({ page, server, admin }) => {
		seedThreeServices(server);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.getByRole('heading', { name: 'shop', level: 2 })).toBeVisible();
		await expect(page.locator('[data-row]:visible')).toHaveCount(3);
		if (isPhone(page)) {
			// below 900 px the cards show and the table is hidden
			await expect(page.locator('table:visible')).toHaveCount(0);
		} else {
			await expect(page.getByRole('table', { name: 'Services in shop' })).toBeVisible();
			await expect(page.getByRole('table', { name: 'Services in blog' })).toBeVisible();
		}
		await expect(page.locator('[data-row="shop/worker"]:visible')).toContainText(/#1.*Failed/s);
		await expectNoAxeViolations(page, 'Services, 3 seeded services');
	});

	test('fixed widths: no page or box overflow at 900, 960 and 1456 px, no scroll cue, a named focusable group, the link focus ring is not clipped', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'webkit'].includes(testInfo.project.name), 'one wide layout is enough');
		await mockServices(page, [
			serviceFixture({ project: 'shop', name: 'web', state: 'running', public_port: 8080, active_deploy: 1 }),
			serviceFixture({ project: 'blog', name: 'cache', state: 'running', image_ref: 'redis:7' })
		]);
		await signIn(page, server, admin);
		for (const width of [900, 960, 1456]) {
			await page.setViewportSize({ width, height: 900 });
			await page.goto(`${server.baseURL}/services`);
			const group = page.getByRole('group', { name: 'Services in shop' });
			await expect(group).toBeVisible();
			await expect(page.getByRole('group', { name: 'Services in blog' })).toBeVisible();
			expect(await pageOverflow(page), `page overflow at ${width} px`).toBeLessThanOrEqual(0);
			expect(await group.evaluate((w) => w.scrollWidth - w.clientWidth), `box overflow at ${width} px`).toBeLessThanOrEqual(0);
			await expect(page.getByText(CUE).locator('visible=true')).toHaveCount(0);
			await expect(group).not.toHaveAttribute('aria-describedby', /.+/);
			await expect(group).toHaveAttribute('tabindex', '0');
			const link = group.locator('tbody th a').first();
			await link.focus();
			const [box, lb] = await Promise.all([group.boundingBox(), link.boundingBox()]);
			expect(lb!.x - box!.x, 'room for the focus ring left of the link').toBeGreaterThanOrEqual(6);
		}
	});

	test('a 63-character service name does not scroll the page sideways from 900 to 1040 px, and headers keep whole words', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'webkit'].includes(testInfo.project.name), 'one wide layout is enough');
		await page.setViewportSize({ width: 900, height: 900 });
		const name = 'a'.repeat(63);
		await mockServices(page, [serviceFixture({ project: 'shop', name, state: 'running', public_port: 8081, active_deploy: 1 })]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.locator(`[data-row="shop/${name}"]:visible`)).toBeVisible();
		for (const width of TABLET_WIDTHS) {
			await page.setViewportSize({ width, height: 900 });
			expect(await pageOverflow(page), `page overflow at ${width} px`).toBeLessThanOrEqual(0);
		}
		await page.setViewportSize({ width: 900, height: 900 });
		// a header word is never split: each th is at least as wide as its longest word
		const split = await page.locator('table:visible thead th').evaluateAll((ths) =>
			ths.filter((th) => {
				const r = document.createRange();
				r.selectNodeContents(th);
				const lineHeight = parseFloat(getComputedStyle(th).lineHeight) || 20;
				const words = (th.textContent ?? '').trim().split(/\s+/).length;
				return r.getBoundingClientRect().height > lineHeight * (words + 0.5);
			}).map((th) => th.textContent),
		);
		expect(split).toEqual([]);
	});

	test('a 63-character service name at 320 px does not scroll the page sideways and its link is 44 px', async ({ page, server, admin }, testInfo) => {
		test.skip(!['phone-390', 'phone-320'].includes(testInfo.project.name), 'phone layouts only');
		await page.setViewportSize({ width: 320, height: 800 });
		const name = 'a'.repeat(63);
		await mockServices(page, [serviceFixture({ project: 'shop', name, state: 'running', public_port: 8081, active_deploy: 1 })]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		const row = page.locator(`[data-row="shop/${name}"]:visible`);
		await expect(row).toBeVisible();
		expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
		const box = await row.getByRole('link', { name }).first().boundingBox();
		expect(box!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
	});

	test('the four columns have the same x and width in every project, at 920 and 1456 px', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'webkit'].includes(testInfo.project.name), 'one wide layout is enough');
		await mockServices(page, [
			serviceFixture({ project: 'shop', name: 'web', state: 'running', public_port: 8080, active_deploy: 1 }),
			serviceFixture({ project: 'shop', name: 'worker', state: 'exited', container_port: null, image_ref: 'registry.example.com/shop/worker:2.4.1' }),
			serviceFixture({ project: 'blog', name: 'a-much-longer-service-name', state: 'running', image_ref: 'ghcr.io/example/a-very-long-image-name-indeed:1.2.3' })
		]);
		await signIn(page, server, admin);
		for (const width of [920, 1456]) {
			await page.setViewportSize({ width, height: 900 });
			await page.goto(`${server.baseURL}/services`);
			await expect(page.getByRole('table', { name: 'Services in blog' })).toBeVisible();
			const cols = (name: string) =>
				page.getByRole('table', { name }).locator('thead th').evaluateAll((ths) => ths.map((th) => {
					const r = th.getBoundingClientRect();
					return [r.x, r.width];
				}));
			const [shop, blog] = [await cols('Services in shop'), await cols('Services in blog')];
			expect(shop).toHaveLength(4);
			for (let i = 0; i < 4; i++) {
				expect(Math.abs(shop[i][0] - blog[i][0]), `x of column ${i} at ${width} px`).toBeLessThanOrEqual(1);
				expect(Math.abs(shop[i][1] - blog[i][1]), `width of column ${i} at ${width} px`).toBeLessThanOrEqual(1);
			}
		}
	});

	test('short service names stay on one line at the 1040 px capture width', async ({ page, server, admin }, testInfo) => {
		test.skip(!['desktop', 'webkit'].includes(testInfo.project.name), 'one wide layout is enough');
		await page.setViewportSize({ width: 1040, height: 900 });
		await mockServices(page, [
			serviceFixture({ project: 'shop', name: 'web', state: 'running', public_port: 8080, active_deploy: 1 }),
			serviceFixture({ project: 'shop', name: 'api', state: 'running', public_port: 8081, active_deploy: 1 }),
			serviceFixture({ project: 'shop', name: 'worker', state: 'exited', container_port: null, image_ref: 'registry.example.com/shop/worker:2.4.1' })
		]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		for (const name of ['web', 'api', 'worker']) {
			const link = page.locator(`table:visible [data-row="shop/${name}"] th a`);
			await expect(link).toBeVisible();
			const lines = await link.evaluate((a) => {
				const r = document.createRange();
				r.selectNodeContents(a);
				return new Set([...r.getClientRects()].map((x) => Math.round(x.top))).size;
			});
			expect(lines, name).toBe(1);
		}
	});

	test('running, exited, missing and unknown show a symbol plus a word, no axe violations', async ({ page, server, admin }) => {
		await mockServices(page, MOCK_FOUR());
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		const expectState = async (row: string, symbol: string, word: string) => {
			const r = page.locator(`[data-row="${row}"]:visible`);
			await expect(r, row).toContainText(word);
			await expect(r, row).toContainText(symbol);
		};
		await expectState('shop/api', '●', 'Running');
		await expectState('shop/worker', '', 'Exited');
		await expect(page.locator('[data-row="shop/worker"]:visible').locator('[data-icon="error"]').first()).toBeVisible();
		await expectState('blog/web', '◆', 'Missing');
		await expectState('blog/cache', '◌', 'Unknown');
		await expect(page.locator('[data-row="shop/api"]:visible')).toContainText(':8081');
		await expect(page.locator('[data-row="shop/worker"]:visible')).toContainText('#3');
		// the symbol is decoration: the accessible text carries the word
		await expect(page.locator('[data-row="blog/web"]:visible').getByText('◆')).toHaveAttribute('aria-hidden', 'true');
		await expectNoAxeViolations(page, 'Services, four states');
	});

	test('the list asks the server again only on Refresh, and Refresh shows a new service', async ({ page, server, admin }) => {
		seedThreeServices(server);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.locator('[data-row]:visible')).toHaveCount(3);
		const reqs = countApiRequests(page);
		seedService(server, { project: 'blog', name: 'docs', image: 'nginx:1.27' });
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.locator('[data-row="blog/docs"]:visible')).toBeVisible();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 4 services.' })).toBeVisible();
		expect(reqs.seen.filter((p) => p.endsWith('/actions/services.list')).length).toBe(1);
	});

	test('a failed load says the status is unknown and Refresh recovers', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		seedThreeServices(server);
		await signIn(page, server, admin);
		let fail = true;
		await page.route('**/api/v1/actions/services.list', (route) => (fail ? route.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"boom"}}' }) : route.continue()));
		await page.goto(`${server.baseURL}/services`);
		await expect(page.getByRole('alert')).toBeVisible();
		await expect(page.getByText('Status unknown: could not load the services')).toBeVisible();
		await expect(page.locator('[data-row]')).toHaveCount(0); // never a stale list
		await expectNoAxeViolations(page, 'Services, load failed');
		fail = false;
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.locator('[data-row]:visible')).toHaveCount(3);
	});
});

test.describe('New service screen states', () => {
	test('empty form, no axe violations', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openNew(page, server);
		await expect(page.getByLabel('Project', { exact: true })).toHaveValue('default');
		await expectNoAxeViolations(page, 'New service, empty');
	});

	test('field errors and the error summary: focus, links to the fields, no axe violations', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openNew(page, server, true);
		await page.getByLabel('Project', { exact: true }).fill('Bad Project');
		await page.getByLabel('Name', { exact: true }).fill('Bad Name');
		await page.getByLabel('Public port (optional)').fill('80');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		const alert = page.getByRole('alert').filter({ hasText: 'need fixing' });
		await expect(alert).toBeFocused();
		await expect(alert).toContainText('4 fields need fixing');
		// every error has text, a symbol and a link from the summary
		for (const [id, label] of [['f-project', 'Project'], ['f-name', 'Name'], ['f-image', 'Image'], ['f-public-port', 'Public port']] as const) {
			await expect(page.locator(`#${id}`)).toHaveAttribute('aria-invalid', 'true');
			await expect(page.locator(`#${id}-error`)).toBeVisible();
			await expect(alert.locator(`a[href="#${id}"]`)).toContainText(label);
		}
		await expectNoAxeViolations(page, 'New service, field errors and summary');
		await alert.locator('a[href="#f-image"]').click();
		await expect(page.locator('#f-image')).toBeFocused();
	});

	test('public-port hints: visible, linked to the field, with the docs link', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openNew(page, server, true);
		const field = page.locator('#f-public-port');
		await expect(field).toHaveAttribute('aria-describedby', /\bf-public-port-hint\b/);
		// the long SEC6 paragraph is part of the description only once a public port is set
		await expect(field).not.toHaveAttribute('aria-describedby', /\bpublic-sec6\b/);
		await expect(field).not.toHaveAccessibleDescription(/Read about this/);
		await expect(page.locator('#f-public-port-hint')).not.toContainText('<port>');
		await field.fill('8080');
		await expect(field).toHaveAttribute('aria-describedby', /\bpublic-sec6\b/);
		await expect(page.locator('#f-public-port-hint')).toContainText("Exposes the app on the internet at http://");
		await expect(page.locator('#f-public-port-hint')).toContainText(':8080');
		await expect(page.locator('#f-public-port-hint')).toContainText("unless your host's firewall blocks the port");
		const sec6 = page.locator('#public-sec6');
		await expect(sec6).toBeVisible();
		const docs = sec6.getByRole('link', { name: /Read about this/ });
		await expect(docs).toHaveAttribute('href', /^https:\/\/github\.com\//);
		// what a screen reader gets as the field's description
		await expect(field).toHaveAccessibleDescription(/firewall[\s\S]*Read about this/);
		await expect(page.getByText('After the deploy the app will be at')).toBeVisible();
		await expectNoAxeViolations(page, 'New service, public-port hints');
	});

	test('suggested port: linked to its field, "Use N" fills it', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openNew(page, server);
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		const sug = page.locator('#port-suggestion');
		await expect(sug).toContainText('Suggested for nginx: port 80');
		await expect(page.locator('#f-container-port')).toHaveAttribute('aria-describedby', /\bport-suggestion\b/);
		await expect(page.locator('#f-container-port')).toHaveAccessibleDescription(/Suggested for nginx: port 80/);
		await expectNoAxeViolations(page, 'New service, suggested port');
		await sug.getByRole('button', { name: 'Use port 80' }).click();
		await expect(page.locator('#f-container-port')).toHaveValue('80');
		// the button removes itself: focus goes to the field and the change is announced
		await expect(page.locator('#f-container-port')).toBeFocused();
		await expect(page.getByRole('status')).toContainText('Port set to 80.');
		await expect(sug.getByRole('button')).toHaveCount(0);
		await page.getByLabel('Image', { exact: true }).fill('unknown-thing:1');
		await expect(sug).toHaveCount(0);
		await expect(page.locator('#f-container-port')).not.toHaveAttribute('aria-describedby', /port-suggestion/);
	});

	test('Advanced open, and an error inside it opens it', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openNew(page, server);
		const details = page.locator('details', { hasText: 'Health timeout' });
		await expect(details).not.toHaveAttribute('open', '');
		await page.getByText('Advanced', { exact: true }).click();
		await expect(details).toHaveAttribute('open', '');
		for (const id of ['f-timeout', 'f-passes', 'f-drain', 'f-grace']) await expect(page.locator(`#${id}`)).toBeVisible();
		await expectNoAxeViolations(page, 'New service, Advanced open');
		await page.getByLabel('Name', { exact: true }).fill('web');
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await page.getByLabel('Health timeout (seconds)').fill('2');
		// closed again: the summary must still reach the bad field, so the error opens it
		await page.getByText('Advanced', { exact: true }).click();
		await expect(page.locator('#f-timeout')).toBeHidden();
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(details).toHaveAttribute('open', '');
		await expect(page.locator('#f-timeout-error')).toContainText('5 to 600');
		await expectNoAxeViolations(page, 'New service, Advanced error');
	});

	test('typed input is kept on a browser-side error and on a server-side one', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080 });
		await signIn(page, server, admin);
		await openNew(page, server, true);
		await page.getByLabel('Project', { exact: true }).fill('shop');
		await page.getByLabel('Name', { exact: true }).fill('Bad Name');
		await page.getByLabel('Image', { exact: true }).fill('registry.example.com/shop/api:2.4.1');
		await page.getByLabel('Port your app listens on (optional)').fill('8080');
		await page.getByLabel('Public port (optional)').fill('8081');
		await page.getByRole('radio', { name: /^HTTP/ }).check();
		await page.getByLabel('Health check path').fill('/up');
		await page.getByRole('radio', { name: /Stop-first/ }).check();
		await page.getByLabel('Health passes').fill('4');
		await page.getByLabel('Drain time (seconds)').fill('30');
		const kept = async (name: string) => {
			await expect(page.getByLabel('Project', { exact: true })).toHaveValue('shop');
			await expect(page.getByLabel('Name', { exact: true })).toHaveValue(name);
			await expect(page.getByLabel('Image', { exact: true })).toHaveValue('registry.example.com/shop/api:2.4.1');
			await expect(page.getByLabel('Port your app listens on (optional)')).toHaveValue('8080');
			await expect(page.getByLabel('Public port (optional)')).toHaveValue('8081');
			await expect(page.getByRole('radio', { name: /^HTTP/ })).toBeChecked();
			await expect(page.getByLabel('Health check path')).toHaveValue('/up');
			await expect(page.getByRole('radio', { name: /Stop-first/ })).toBeChecked();
			await expect(page.getByLabel('Health passes')).toHaveValue('4');
			await expect(page.getByLabel('Drain time (seconds)')).toHaveValue('30');
		};
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.locator('#f-name-error')).toBeVisible();
		await kept('Bad Name');
		// the server's own answer: a name that already exists
		await page.getByLabel('Name', { exact: true }).fill('api');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		// with a public port the create waits up to 10 s for the routes to be ready (no Docker here), so say so and wait
		await expect(page.getByRole('status')).toContainText('Creating the service');
		await expect(page.getByRole('alert').filter({ hasText: /already exists/i })).toBeVisible({ timeout: 25_000 });
		await expect(page).toHaveURL(/\/services\/new$/);
		await kept('api');
		expect(server.query(`SELECT 1 FROM deploys`).length).toBe(0); // nothing was queued
		await expectNoAxeViolations(page, 'New service, server error');
	});

	test('a server-side failure of the call itself keeps the input too', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.create', (route) => route.abort('connectionreset'));
		await openNew(page, server);
		await page.getByLabel('Name', { exact: true }).fill('web');
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.getByRole('alert').filter({ hasText: /./ })).toBeVisible();
		await expect(page.getByLabel('Name', { exact: true })).toHaveValue('web');
		await expect(page.getByLabel('Image', { exact: true })).toHaveValue('nginx:1.27');
		await expect(page).toHaveURL(/\/services\/new$/);
		// never claims success
		await expect(page.getByRole('status')).not.toContainText(/created|queued/i);
	});
});

test.describe('Overview screen states', () => {
	test('with services: Recent activity shows the deploy, the fleet is counted, no axe violations', async ({ page, server, admin }) => {
		await mockServices(page, MOCK_FOUR());
		await mockExposure(page, []);
		await mockActivity(page, [{ kind: 'deploy', at: '2026-11-22T14:02:00Z', subject: 'shop/worker', number: 3, deploy_kind: 'deploy', status: 'failed', result: 'failed', reason_code: 'health_timeout', active_number: 2, by: 'you' }]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		// Monitoring counts the fleet, and the Services page lists every state.
		await expect(page.locator('[data-fact="services"]')).toContainText('1 running in');
		await page.goto(`${server.baseURL}/infrastructure`);
		await expect(page.locator('[data-fact="services"]')).toContainText('1 of 4 running');
		await page.goto(`${server.baseURL}/services`);
		for (const [svc, word] of [['shop/api', 'Running'], ['shop/worker', 'Exited'], ['blog/web', 'Missing'], ['blog/cache', 'Unknown']] as const) {
			await expect(page.locator(`[data-row="${svc}"]:visible`), svc).toContainText(word);
		}
		await page.goto(`${server.baseURL}/infrastructure`);
		const act = page.getByTestId('activity-card');
		await expect(act.getByRole('heading', { name: 'Recent activity', level: 2 })).toBeVisible();
		await expect(act.getByRole('link', { name: 'deploy #3 failed' })).toHaveAttribute('href', '/services/shop/worker/deploys/3');
		await expect(act).toContainText('the health check timed out');
		await expect(act).toContainText('#2 still serving');
		await expect(page.getByRole('heading', { name: 'Recent deploys' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'Overview, with services');
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('exposure-row')).toContainText('OK');
	});

	test('the needs-attention list names each reason with a symbol', async ({ page, server, admin }) => {
		await mockServices(page, MOCK_FOUR());
		await mockExposure(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const list = page.getByTestId('needs-attention');
		await expect(list).toContainText('shop/worker');
		await expect(list).toContainText('Last deploy #3 failed (the previous version kept serving)');
		await expect(list).toContainText('The live version has exited');
		await expect(list).toContainText('blog/web');
		await expect(list).toContainText('container is missing');
		await expect(list).toContainText('cannot confirm this service');
		await expect(list).not.toContainText('shop/api');
		await expectNoAxeViolations(page, 'Overview, needs attention');
	});

	test('an out-of-memory entry names the service, the time and the limit, and claims no restart', async ({ page, server, admin }) => {
		await mockServices(page, [
			serviceFixture({ project: 'shop', name: 'api', state: 'running', active_deploy: 2, last_oom_at: '2026-11-22T14:02:00.000Z', oom: { at: '2026-11-22T14:02:00.000Z', deploy: 2, live: true, memory_mb: 256 } }),
			serviceFixture({ project: 'shop', name: 'web', state: 'running', active_deploy: 1, last_oom_at: '2026-11-22T14:05:00.000Z', oom: { at: '2026-11-22T14:05:00.000Z', deploy: 3 } }),
			serviceFixture({ project: 'shop', name: 'db', state: 'running', active_deploy: 1, last_oom_at: '2026-11-20T09:00:00.000Z' }),
			serviceFixture({ project: 'shop', name: 'cache', state: 'running', active_deploy: 1, last_oom_at: '2026-11-22T14:06:00.000Z', oom: { at: '2026-11-22T14:06:00.000Z' } })
		]);
		await mockExposure(page, []);
		// The real host's own checks decide what else is listed: on a machine with apt the "System updates" entry says "restart". Only the out-of-memory rows are under test here.
		await mockAction(page, 'shield.status', { checks: [], access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts: [], alerts_delivered: true, app_protection: 'not_available' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const list = page.getByTestId('needs-attention');
		await expect(list).toContainText('A process in shop/api ran out of memory at 2026-11-22 14:02 UTC (the live version, memory limit 256 MB).');
		await expect(list).toContainText('A process in shop/web ran out of memory at 2026-11-22 14:05 UTC (deploy #3, not the live version, no memory limit).');
		await expect(list).toContainText('A process in shop/cache ran out of memory at 2026-11-22 14:06 UTC.'); // no deploy: no claim about a limit
		await expect(list).not.toContainText('shop/db'); // last_oom_at alone does not show: the server decides
		await expect(page.getByTestId('needs-attention')).toContainText('ran out of memory at 2026-11-22 14:05 UTC (deploy');
		await expect(list).not.toContainText(/restart/i);
		await expectNoAxeViolations(page, 'Overview, out of memory');
	});

	test('the exposure row on ShieldDock lists the containers and links the docs; the Overview entry links to it and opens it', async ({ page, server, admin }) => {
		await mockServices(page, MOCK_FOUR());
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }, { name: 'redis', ports: [[6379, 'tcp']] }]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(attentionKind(page, 'exposure')).toContainText('2 containers publish ports');
		const link = attentionKind(page, 'exposure').getByRole('link', { name: 'See the exposure row on ShieldDock' });
		await expect(link).toHaveAttribute('href', '/shield#exposure-row');
		await link.click();
		await expect(page).toHaveURL(/\/shield#exposure-row$/);
		const row = page.getByTestId('exposure-row');
		await expect(row).toBeVisible();
		await expect(row).toContainText('Other containers publish ports');
		await expect(row).toContainText('2 containers outside ServerDock');
		await expect(row.locator('.st')).toHaveText('Warning');
		// Following the link opened the full warning.
		const details = row.locator('details');
		await expect(details).toHaveAttribute('open', '');
		await expect(details).toContainText('grafana (3000/tcp)'); // the HOST port, not the container's (mock: 80)
		await expect(details).not.toContainText('(80/tcp)');
		await expect(details).toContainText('redis (6379/tcp)');
		await expect(details).toContainText('could receive your panel sign-in cookie');
		await expect(details.getByRole('link', { name: /Read about this/ })).toHaveAttribute('href', /^https:\/\/github\.com\//);
		await expectNoAxeViolations(page, 'ShieldDock, exposure row');
		// Without the hash the details stay closed.
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('exposure-row').locator('details')).not.toHaveAttribute('open', '');
	});

	test('the exposure row also shows with no services, and a failed exposure check is said honestly', async ({ page, server, admin, allow5xx }) => {
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible();
		await expect(attentionKind(page, 'exposure')).toBeVisible();
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('exposure-row')).toContainText('1 container outside ServerDock');
		await expectNoAxeViolations(page, 'ShieldDock, the exposure row');
		allow5xx();
		await page.unroute('**/api/v1/actions/system.exposure');
		await page.route('**/api/v1/actions/system.exposure', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"no docker"}}' }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		const row = page.getByTestId('exposure-row');
		await expect(row).toContainText('Could not check which other containers publish ports');
		await expect(row.locator('.st')).toHaveText('Unknown');
		await expect(row.locator('details')).toHaveCount(0);
		await page.goto(`${server.baseURL}/`);
		await expect(attentionKind(page, 'exposure')).toHaveCount(0);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status')).toContainText('Could not check which other containers publish ports'); // the Refresh result says it too
	});

	test('Refresh reloads the overview', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible();
		seedService(server, { project: 'shop', name: 'api', needsAttention: 'delete_interrupted' });
		const reqs = countApiRequests(page);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('needs-attention')).toContainText('A delete did not finish');
		await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
		expect(reqs.seen.filter((p) => p.endsWith('/actions/services.list')).length).toBe(1);
		expect(reqs.seen.filter((p) => p.endsWith('/actions/system.exposure')).length).toBe(1);
	});
});

test.describe('idle', () => {
	// A real 30 s window, not a fake clock: a timer that survives would be missed by a
	// stubbed one. The Services list and the Overview run in two tabs of one context at
	// the same time, so a project costs 30 s, not 60 s.
	test('the Services list, Projects and Monitoring send no requests for 30 s', async ({ page, context, server, admin }) => {
		test.setTimeout(90_000);
		seedThreeServices(server);
		await signIn(page, server, admin);
		const other = await context.newPage();
		const home = await context.newPage();
		await page.goto(`${server.baseURL}/services`);
		await other.goto(`${server.baseURL}/infrastructure`);
		await home.goto(`${server.baseURL}/`);
		await expect(page.locator('[data-row]:visible')).toHaveCount(3);
		await expect(other.getByTestId('busiest-card')).toBeVisible();
		await expect(home.locator('[data-fact="services"]')).toBeVisible();
		await page.waitForLoadState('networkidle');
		await home.waitForLoadState('networkidle');
		const a = countApiRequests(page);
		const b = countApiRequests(other);
		const c = countApiRequests(home);
		const t0 = Date.now();
		await page.waitForTimeout(30_000);
		const secs = (Date.now() - t0) / 1000;
		console.log(`idle window ${secs.toFixed(1)} s: Services ${a.seen.length} requests, Monitoring ${b.seen.length}, Projects ${c.seen.length}`);
		expect(secs).toBeGreaterThanOrEqual(30);
		// The shell's footer status polls system.info every 15 s (src/lib/status.ts, M2, visible
		// pages only). It is not the page's own traffic: the pages send nothing else.
		const own = (seen: string[]) => seen.filter((p) => !p.endsWith('/actions/system.info'));
		expect(own(a.seen), 'Services list requests while idle').toEqual([]);
		expect(own(b.seen), 'Monitoring requests while idle').toEqual([]);
		expect(own(c.seen), 'Projects requests while idle').toEqual([]);
		expect(a.seen.length, 'footer status polls only').toBeLessThanOrEqual(3);
		// and the pages still work afterwards: Refresh is the one way to ask again
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect.poll(() => a.seen.length).toBeGreaterThan(0);
		await other.close();
	});
});

test.describe('keyboard and targets', () => {
	test('keyboard only: Services, New service, a failed submit, the summary link, the fix', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.getByRole('heading', { name: 'Services', level: 1 })).toBeVisible();
		const tabTo = async (target: ReturnType<Page['locator']>, what: string) => {
			for (let i = 0; i < 40; i++) {
				if (await target.evaluate((el) => el === document.activeElement).catch(() => false)) return;
				await tab(page);
			}
			throw new Error(`Tab never reached ${what}`);
		};
		await tabTo(page.getByRole('main').getByRole('link', { name: 'New service' }), 'New service');
		await page.keyboard.press('Enter');
		await expect(page).toHaveURL(/\/services\/new$/);
		await expect(page.getByRole('heading', { name: 'Deploy a Docker image', level: 1 })).toBeFocused();
		// The four kinds are links and come first; then the order follows the visual order of the fields
		for (const kind of ['Docker image', 'Git repository', 'Docker Compose', 'Database', 'Static site']) {
			await tab(page);
			await expect(page.getByRole('navigation', { name: 'What to add' }).getByRole('link', { name: kind })).toBeFocused();
		}
		const order = ['f-project', 'f-name', 'f-image', 'f-container-port', 'f-domain'];
		for (const id of order) {
			await tab(page);
			await expect(page.locator(`#${id}`), id).toBeFocused();
		}
		// type with the keyboard; leave the name invalid
		await page.locator('#f-name').focus();
		await page.keyboard.type('Bad');
		await tab(page);
		await page.keyboard.type('nginx:1.27');
		// the suggestion button is the next stop after the port field
		await tab(page);
		await expect(page.locator('#f-container-port')).toBeFocused();
		await tab(page);
		await expect(page.getByRole('button', { name: 'Use port 80' })).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(page.locator('#f-container-port')).toHaveValue('80');
		// Advanced (opens with Space), its radios, then submit
		await tabTo(page.getByText('Advanced', { exact: true }), 'Advanced');
		await page.keyboard.press('Space');
		await expect(page.locator('#f-timeout')).toBeVisible();
		await tabTo(page.getByRole('radio', { name: /^TCP/ }), 'the health radios');
		await page.keyboard.press('ArrowDown');
		await expect(page.getByRole('radio', { name: /^HTTP/ })).toBeChecked();
		await page.keyboard.press('ArrowDown');
		await expect(page.getByRole('radio', { name: /^Stays running/ })).toBeChecked();
		await tabTo(page.getByRole('button', { name: 'Create and deploy' }), 'Create and deploy');
		await page.keyboard.press('Enter');
		const alert = page.getByRole('alert').filter({ hasText: 'needs fixing' });
		await expect(alert).toBeFocused();
		await tab(page); // the first link in the summary is the Name field
		await expect(alert.getByRole('link', { name: /^Name/ })).toBeFocused();
		await page.keyboard.press('Enter');
		await expect(page.locator('#f-name')).toBeFocused();
		await expect(page.locator('#f-name')).toHaveValue('Bad');
		// no focus trap: Shift+Tab walks back out
		await page.keyboard.press('Shift+Tab');
		await expect(page.locator('#f-project')).toBeFocused();
		await expectNoAxeViolations(page, 'New service, keyboard path');
	});

	test('interactive targets are at least 44 px', async ({ page, server, admin }) => {
		seedThreeServices(server);
		await signIn(page, server, admin);
		const big = async (loc: ReturnType<Page['locator']>, what: string) => {
			const box = await loc.first().boundingBox();
			expect(box, what).not.toBeNull();
			expect(box!.height, `${what} height`).toBeGreaterThanOrEqual(target(page));
			expect(box!.width, `${what} width`).toBeGreaterThanOrEqual(target(page));
		};
		await page.goto(`${server.baseURL}/services`);
		await expect(page.locator('[data-row]:visible')).toHaveCount(3);
		await big(page.getByRole('main').getByRole('link', { name: 'New service' }), 'New service');
		await big(page.getByRole('button', { name: 'Refresh' }), 'Refresh');
		await big(page.locator('[data-row="shop/api"]:visible').getByRole('link', { name: 'api' }), 'service name link');
		await page.goto(`${server.baseURL}/`);
		await expect(page.locator('[data-fact="services"]')).toBeVisible();
		await big(page.getByRole('button', { name: 'Create project' }), 'Projects Create project');
		await big(page.getByRole('button', { name: 'Refresh' }), 'Projects Refresh');
		await page.goto(`${server.baseURL}/infrastructure`);
		await expect(page.getByTestId('busiest-card')).toBeVisible();
		await big(page.getByRole('button', { name: 'Refresh' }), 'Monitoring Refresh');
		await big(page.getByRole('link', { name: 'All 3 services' }), 'All services link');
		await page.goto(`${server.baseURL}/services/new`);
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await big(page.getByText('Advanced', { exact: true }), 'Advanced summary');
		await page.getByText('Advanced', { exact: true }).click();
		for (const id of ['f-project', 'f-name', 'f-image', 'f-container-port', 'f-domain', 'f-public-port']) await big(page.locator(`#${id}`), id);
		await big(page.getByRole('button', { name: 'Use port 80' }), 'Use port 80');
		await big(page.getByRole('button', { name: 'Create and deploy' }), 'Create and deploy');
		await big(page.getByRole('link', { name: 'Cancel' }), 'Cancel');
		for (const re of [/TCP:/, /HTTP:/, /Stays running/, /Blue-green/, /Stop-first/]) await big(page.locator('.choice').filter({ hasText: re }), `radio ${re}`);
		for (const id of ['f-timeout', 'f-passes', 'f-drain', 'f-grace']) await big(page.locator(`#${id}`), id);
	});

	test('the pages send a Content-Security-Policy and load without a violation', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		for (const path of ['/', '/services', '/services/new']) {
			const res = await page.goto(`${server.baseURL}${path}`);
			expect(res!.headers()['content-security-policy'], path).toMatch(/default-src|script-src/);
			await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
			// let the page's own loads finish: WebKit logs a request cut off by the next navigation as a console error
			await page.waitForLoadState('networkidle');
		}
		// The auto `problems` fixture turns every securitypolicyviolation event, page error and
		// console error of the three pages above into a failure of this test.
	});
});




// ---- step 12 review fixes ----------------------------------------------------------

test.describe('review fixes', () => {
	test('the exposure banner shows host ports once, even when 0.0.0.0 and :: both publish', async ({ page, server, admin }) => {
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp', 80, '0.0.0.0'], [3000, 'tcp', 80, '::']] }]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield#exposure-row`);
		const banner = page.getByTestId('exposure-row').locator('details');
		await expect(banner).toContainText('grafana (3000/tcp)');
		await expect(banner).not.toContainText('3000/tcp, 3000/tcp');
		await expect(banner).not.toContainText('80/tcp');
	});

	test('a create the proxy could not apply says so on the landing page, and the SEC6 text matches the server', async ({ page, server, admin }) => {
		test.setTimeout(60_000); // the create waits about 20 s for the proxy's route on a server without Docker
		// A server with no Docker: the route cannot be applied yet, and the first deploy fails later.
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		await page.getByLabel('Name', { exact: true }).fill('web');
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await page.getByLabel('Port your app listens on (optional)').fill('80');
		await page.getByText('Advanced', { exact: true }).click();
		await page.getByLabel('Public port (optional)').fill('18090');
		const draft = (await page.locator('#public-sec6').innerText()).replace(/\s+/g, ' ');
		const created = page.waitForResponse((r) => r.url().endsWith('/actions/services.create'));
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		const body = await (await created).json();
		const serverText = (body.data.service.warnings[0].message as string).replace(/\s+/g, ' ');
		expect(draft, 'the SPA draft starts with the server wording for the same port').toContain(serverText);
		expect(body.data.applied).toBe(false);
		await expect(page).toHaveURL(/\/services\/default\/web\/deploys\/1$/);
		const note = page.getByTestId('not-applied');
		await expect(note).toHaveText(body.data.notice.replace(/\s+/g, ' '));
		await expect(note.locator('[data-icon="warn"]')).toHaveCount(1);
		await expect(note).not.toContainText('Saved, but not applied yet: Saved');
		await expect(page.getByText('This deploy was just queued')).toBeVisible();
		await expectNoAxeViolations(page, 'Deploy placeholder, not applied');
	});

	test('a deploy page opened directly does not claim the deploy was just queued', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 1, status: 'succeeded', live: true }] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api/deploys/1`);
		await expect(page.getByRole('heading', { name: 'Deploy #1' })).toBeVisible();
		await expect(page.getByText('just queued')).toHaveCount(0);
		await expect(page.getByTestId('deploy-status')).toContainText('Live');
		await expect(page.getByTestId('not-applied')).toHaveCount(0);
	});

	test('a network failure on create does not claim nothing changed; typing clears a field error', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		await page.route('**/actions/services.create', (r) => r.abort('failed'));
		await page.getByLabel('Name', { exact: true }).fill('web');
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.getByRole('alert')).toContainText('may have been created');
		await expect(page.getByRole('alert')).not.toContainText('Nothing was changed');
		await page.getByLabel('Name', { exact: true }).fill('Bad Name');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.locator('#f-name')).toHaveAttribute('aria-invalid', 'true');
		await page.locator('#f-name').pressSequentially('x');
		await expect(page.locator('#f-name')).not.toHaveAttribute('aria-invalid', 'true');
		await expect(page.locator('#f-name-error')).toHaveCount(0);
		await expect(page.locator('#f-name')).toHaveAttribute('autocomplete', 'off');
	});

	test('the health radio says it was chosen for you until you pick one', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		await page.getByText('Advanced', { exact: true }).click();
		await expect(page.locator('#health-hint')).toContainText('Chosen for you');
		await page.getByRole('radio', { name: /^HTTP/ }).check();
		await expect(page.locator('#health-hint')).not.toContainText('Chosen for you');
		await expect(page.getByRole('radio', { name: /Blue-green/ })).toHaveAccessibleDescription(/beside the old one/);
	});

	test('project headings are named "Project <name>" and the sections are not landmarks', async ({ page, server, admin }) => {
		seedThreeServices(server);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.getByRole('heading', { name: 'Project shop', level: 2 })).toBeVisible();
		await expect(page.locator('main').getByRole('region')).toHaveCount(0);
	});
});


// ---- Plan 0020 D1: the Services list, redesigned ----
const NOW_ISO = '2026-12-09T12:23:00.000Z';
const shopServices = () => [
	serviceFixture({
		project: 'shop', name: 'api', image_ref: 'ghcr.io/example/api:1.9.0', state: 'running', active_deploy: 127,
		domains: [
			{ name: 'api.example.com', unicode: '', primary: true, state: 'secure', code: 'secure' },
			{ name: 'b.example.com', unicode: '', primary: false, state: 'secure', code: 'secure' }
		],
		last_deploy: { number: 128, kind: 'deploy', status: 'failed', created_at: '2026-12-09T12:04:00.000Z', finished_at: '2026-12-09T12:05:00.000Z', app_safe: 'yes' }
	}),
	serviceFixture({ project: 'shop', name: 'web', image_ref: 'ghcr.io/example/web:2.4.0', state: 'running', public_port: 8081, active_deploy: 64, last_deploy: { number: 64, kind: 'deploy', status: 'succeeded', created_at: '2026-12-09T10:19:00.000Z', finished_at: '2026-12-09T10:20:00.000Z' } }),
	serviceFixture({ project: 'shop', name: 'worker', image_ref: 'ghcr.io/example/worker:3.2.1', state: 'running', container_port: null, oom: { at: '2026-12-09T02:23:00.000Z', live: true, deploy: 32, memory_mb: 256 }, last_deploy: { number: 32, kind: 'deploy', status: 'running', created_at: '2026-12-09T12:21:00.000Z' } }),
	serviceFixture({ project: 'blog', name: 'ghost', image_ref: 'ghost:5.105', state: 'running', public_port: 8082 }),
	serviceFixture({ project: 'blog', name: 'cache', image_ref: 'redis:7.4', state: 'not_deployed', active_deploy: null, last_deploy: null })
];

test.describe('Services list, plan 0020 D1', () => {
	test.beforeEach(async ({ page, server, admin }) => {
		await page.clock.install({ time: new Date(NOW_ISO) });
		await mockServices(page, shopServices());
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		await expect(page.getByRole('heading', { name: 'Project shop', level: 2 })).toBeVisible();
	});
	const rows = (page: Page) => page.locator('[data-row]:visible');

	test('four columns in order, none of Memory or Live deploy; the OOM line; relative times with their hidden full time', async ({ page }) => {
		test.skip(isPhone(page), 'the table layout');
		await expect(page.getByRole('table', { name: 'Services in shop' }).locator('thead th')).toHaveText(['Service', 'State', 'Address', 'Last deploy']);
		await expect(page.getByRole('columnheader', { name: /Memory|Live deploy/ })).toHaveCount(0);
		const worker = page.locator('[data-row="shop/worker"]:visible');
		await expect(worker).toContainText('Out of memory 02:23 UTC');
		await expect(worker).toContainText('Deploying #32');
		const api = page.locator('[data-row="shop/api"]:visible');
		await expect(api.locator('time')).toHaveText('18 min ago');
		await expect(api).toContainText(', finished 2026-12-09 12:05 UTC');
		await expect(api).toContainText('#127 still serving');
		await expect(api.getByRole('link', { name: '#128' })).toHaveAttribute('href', '/services/shop/api/deploys/128');
		await expect(api).toContainText('api.example.com');
		await expect(api).toContainText('and 1 more');
		await expect(page.locator('[data-row="shop/web"]:visible')).toContainText('Plain HTTP, public port');
		await expect(page.locator('[data-row="blog/cache"]:visible')).toContainText('Not exposed');
		await expect(page.locator('[data-row="shop/web"]:visible time')).toHaveText('2 h ago');
		await expect(page.locator('.sub')).toContainText('loaded 12:23 UTC');
		await expectNoAxeViolations(page, 'Services list, redesigned');
	});

	test('on a phone the full time is visible on the second line', async ({ page }) => {
		test.skip(!isPhone(page), 'the card layout');
		const api = page.locator('[data-row="shop/api"]:visible');
		await expect(api).toContainText('18 min ago · 2026-12-09 12:05 UTC');
	});

	test('search narrows the rows and announces Showing N of M; no match says so and Clear restores', async ({ page }) => {
		await page.getByRole('searchbox', { name: 'Filter by name or image' }).fill('REDIS');
		await expect(rows(page)).toHaveCount(1);
		await expect(page.getByTestId('showing')).toHaveText('Showing 1 of 5 services');
		await expect(page.getByRole('heading', { name: 'Project shop', level: 2 })).toHaveCount(0);
		await page.getByRole('searchbox', { name: 'Filter by name or image' }).fill('zzz');
		await expect(page.getByTestId('showing')).toContainText('No services match.');
		await page.getByRole('button', { name: 'Clear the filter' }).click();
		await expect(rows(page)).toHaveCount(5);
		await expect(page.getByTestId('showing')).toHaveText('');
	});

	test('each chip filters, with counts, and one is pressed at a time', async ({ page }) => {
		const chip = (n: RegExp) => page.getByRole('button', { name: n });
		await expect(chip(/^All 5$/)).toHaveAttribute('aria-pressed', 'true');
		await chip(/^Needs attention/).click();
		await expect(chip(/^Needs attention/)).toHaveAttribute('aria-pressed', 'true');
		await expect(chip(/^All/)).toHaveAttribute('aria-pressed', 'false');
		await expect(rows(page)).toHaveCount(2); // the failed deploy and the not-deployed one
		await chip(/^Deploying/).click();
		await expect(rows(page)).toHaveCount(1);
		await expect(rows(page)).toContainText('worker');
		await chip(/^Not deployed/).click();
		await expect(rows(page)).toContainText('cache');
		await chip(/^All/).click();
		await expect(rows(page)).toHaveCount(5);
	});

	test('collapsing hides the rows and keeps the pills, a problem pill stays; it survives a reload; Expand and Collapse all projects; Enter and Space toggle', async ({ page, server }) => {
		const shop = page.locator('details[data-project="shop"]');
		const summary = shop.locator('summary');
		await expect(shop).toHaveAttribute('open', '');
		await summary.focus();
		await page.keyboard.press('Enter');
		await expect(shop).not.toHaveAttribute('open', '');
		await expect(page.locator('[data-row="shop/api"]:visible')).toHaveCount(0);
		await expect(summary).toContainText('1 failed deploy');
		await expect(summary).toContainText('1 out of memory');
		// Marked by its border too, not only by a word: red, or thicker where the system sets the colours.
		const mark = await summary.locator('.pill.bad').first().evaluate((el) => {
			const cs = getComputedStyle(el);
			return { red: cs.borderTopColor !== cs.color, width: parseFloat(cs.borderTopWidth), forced: matchMedia('(forced-colors: active)').matches };
		});
		expect(mark.forced ? mark.width >= 2 : mark.red).toBe(true);
		await page.reload();
		await expect(page.locator('details[data-project="shop"]')).not.toHaveAttribute('open', '');
		await expect(page.locator('details[data-project="blog"]')).toHaveAttribute('open', '');
		await page.locator('details[data-project="shop"] summary').focus();
		await page.keyboard.press('Space');
		await expect(page.locator('details[data-project="shop"]')).toHaveAttribute('open', '');
		await page.getByRole('button', { name: 'Collapse all projects' }).click();
		await expect(page.locator('details[open]')).toHaveCount(0);
		await page.getByRole('button', { name: 'Expand all projects' }).click();
		await expect(page.locator('details[open]')).toHaveCount(2);
		expect(await page.evaluate(() => localStorage.getItem('sd-services-collapsed'))).toBe('[]');
		void server;
	});

	test('a filter opens projects with a match without changing the stored state; blocked storage opens everything', async ({ page }) => {
		await page.getByRole('button', { name: 'Collapse all projects' }).click();
		await page.getByRole('searchbox', { name: 'Filter by name or image' }).fill('ghost');
		await expect(page.locator('details[data-project="blog"]')).toHaveAttribute('open', '');
		await expect(page.locator('details[data-project="shop"]')).toHaveCount(0);
		await page.getByRole('searchbox', { name: 'Filter by name or image' }).fill('');
		await expect(page.locator('details[open]')).toHaveCount(0); // restored
		expect(JSON.parse((await page.evaluate(() => localStorage.getItem('sd-services-collapsed'))) ?? '[]').sort()).toEqual(['blog', 'shop']);
	});

	test('blocked storage: every project opens and nothing throws', async ({ page, server, admin }) => {
		const errors: string[] = [];
		page.on('pageerror', (e) => errors.push(e.message));
		await page.addInitScript(() => {
			const boom = () => {
				throw new DOMException('blocked', 'SecurityError');
			};
			Storage.prototype.getItem = boom;
			Storage.prototype.setItem = boom;
		});
		await page.goto(`${server.baseURL}/services`);
		await expect(page.locator('details[open]')).toHaveCount(2);
		await page.locator('details[data-project="shop"] summary').click();
		await expect(page.locator('details[data-project="shop"]')).not.toHaveAttribute('open', '');
		expect(errors).toEqual([]);
		void admin;
	});

	test('typing in the filter and toggling projects send no request', async ({ page }) => {
		const seen = countApiRequests(page);
		seen.reset();
		await page.getByRole('button', { name: 'Collapse all projects' }).click();
		await page.getByRole('searchbox', { name: 'Filter by name or image' }).fill('web');
		await page.getByRole('button', { name: 'Needs attention' }).click();
		await expect(page.getByRole('button', { name: 'Expand all projects' })).toHaveAttribute('aria-disabled', 'true');
		await expect(page.getByRole('button', { name: 'Expand all projects' })).toHaveAccessibleDescription(/Not available while a filter is on/);
		await page.waitForTimeout(300);
		expect(seen.seen.filter((u) => !u.endsWith('/services.list'))).toEqual([]);
	});

	test('the new controls are 44 px; a project summary too; the 320 px summary does not overflow', async ({ page }) => {
		const targets = [
			page.getByRole('searchbox', { name: 'Filter by name or image' }),
			...(await page.locator('.chip').all()),
			page.getByRole('button', { name: 'Expand all projects' }),
			page.getByRole('button', { name: 'Collapse all projects' }),
			page.locator('details[data-project="shop"] summary')
		];
		for (const t of targets) expect((await t.boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
		expect(await pageOverflow(page)).toBeLessThanOrEqual(0);
	});

	test('forced colours: the tokens are system colours even with the dark theme chosen, and the pressed chip differs from an unpressed one', async ({ page }, testInfo) => {
		test.skip(testInfo.project.name !== 'forced-colors', 'forced colours only');
		await page.evaluate(() => (document.documentElement.dataset.theme = 'dark'));
		const t = await page.evaluate(() => {
			const cs = getComputedStyle(document.documentElement);
			return ['--bg', '--text', '--line', '--accent'].map((k) => cs.getPropertyValue(k).trim());
		});
		expect(t).toEqual(['Canvas', 'CanvasText', 'CanvasText', 'ButtonText']);
		await page.getByRole('button', { name: /^Needs attention/ }).click();
		const on = page.getByRole('button', { name: /^Needs attention/ });
		const off = page.getByRole('button', { name: /^Deploying/ });
		await expect(on).toHaveAttribute('aria-pressed', 'true');
		await expect(off).toHaveAttribute('aria-pressed', 'false');
		const w = (l: typeof on) => l.evaluate((el) => parseFloat(getComputedStyle(el).borderTopWidth));
		expect(await w(on)).toBeGreaterThan(await w(off));
	});
});
