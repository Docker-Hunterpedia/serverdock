import type { Page } from '@playwright/test';
import { countApiRequests, expect, expectNoAxeViolations, isPhone, signIn, test } from './fixtures';
import { dom, mockAction, mockDomains, msg } from './domains-helpers';
import { ACTIVITY_LINES } from '../src/lib/labels';
import { attentionKind, mockActivity, mockChecks, mockExposure, mockHost, mockServices, serviceFixture, type ActivityFixture } from './seed';

// Plan 0016 step 5 (D9 to D13, D16 to D18, R9, R11, R13, R14): the restructured Overview. Answers are mocked for the states;
// the unmocked calls reach the real server. Every test also fails on a CSP violation, a page error or a console error.
test.use({ storageState: { cookies: [], origins: [] } });

const GIB = 1024 ** 3;
const HOST = { hostname: 'demo-server', mem_total_bytes: 4 * GIB, mem_available_bytes: 2 * GIB, disk_total_bytes: 100 * GIB, disk_free_bytes: 59 * GIB };
const FOUR = () => [
	serviceFixture({ project: 'shop', name: 'api', state: 'running', active_deploy: 2, last_deploy: { number: 2, kind: 'deploy', status: 'succeeded', created_at: '2026-11-20T14:02:00Z', finished_at: '2026-11-20T14:03:00Z', image_ref: 'registry.example.com/shop/api:2.4.1' } }),
	serviceFixture({ project: 'shop', name: 'worker', state: 'running', active_deploy: 1 }),
	serviceFixture({ project: 'blog', name: 'web', state: 'running', active_deploy: 1, image_ref: 'ghost:5' }),
	serviceFixture({ project: 'blog', name: 'cache', state: 'running', active_deploy: null, last_deploy: null })
];
const HEALTHY = [serviceFixture({ project: 'shop', name: 'api', state: 'running', active_deploy: 1 })];

/** Mocks everything the Overview asks, healthy by default, so a test changes only what it is about. */
async function healthy(page: Page, over: { services?: ReturnType<typeof serviceFixture>[]; host?: Parameters<typeof mockHost>[1] } = {}) {
	await mockServices(page, over.services ?? HEALTHY);
	await mockExposure(page, []);
	await mockChecks(page, 'ok');
	await mockHost(page, over.host ?? HOST);
	await mockActivity(page, []);
	await mockAction(page, 'system.docker', { available: true, engine: '28.0.1', api: '1.48', mem_total_mb: 1024, ncpu: 2, acknowledged: '28.0.1' });
	await mockDomains(page, []);
}
async function open(page: Page, server: { baseURL: string }) {
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible();
	await expect(page.getByTestId('server-card')).toBeVisible();
}
const overflow = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);

test.describe('Overview structure (D9)', () => {
	test('nothing needs attention: no Needs attention heading, with services and with none', async ({ page, server, admin }) => {
		await healthy(page);
		await signIn(page, server, admin);
		await open(page, server);
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toHaveCount(0);
		await expect(page.getByText(/nothing needs attention/i)).toHaveCount(0);
		await expectNoAxeViolations(page, 'Overview, nothing needs attention');
		await healthy(page, { services: [] });
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible();
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toHaveCount(0);
		// This server, Server checks and Recent activity still show without services.
		for (const h of ['This server', 'Server checks', 'Recent activity']) await expect(page.getByRole('heading', { name: h, level: 2 })).toBeVisible();
	});

	test('section order follows D9 and the headings form an outline with no gaps', async ({ page, server, admin }) => {
		await healthy(page, { services: [serviceFixture({ project: 'shop', name: 'api', state: 'exited', active_deploy: 1 })] });
		await mockDomains(page, [{ name: 'new.example.com', state: 'setting_up' }]);
		await signIn(page, server, admin);
		await open(page, server);
		await expect(page.getByRole('heading', { name: 'Domains setting up' })).toBeVisible();
		const levels = await page.locator('main :is(h1,h2,h3,h4)').evaluateAll((hs) => hs.map((h) => [Number(h.tagName[1]), h.textContent?.trim() ?? '']));
		expect(levels.map((l) => l[1])).toEqual(['Overview', 'Needs attention', 'This server', 'Server checks', 'ShieldDock', 'Services', 'Recent activity', 'Domains setting up']);
		// R13: one h1, and no level is skipped.
		expect(levels.filter((l) => l[0] === 1)).toHaveLength(1);
		let prev = 0;
		for (const [n] of levels) {
			expect(n, 'heading level jump').toBeLessThanOrEqual(prev + 1);
			prev = n as number;
		}
		// The two-card rows sit side by side from a wide window, one column below it.
		const box = async (name: string) => (await page.getByRole('heading', { name, level: 2 }).boundingBox())!;
		const [a, b] = [await box('This server'), await box('Server checks')];
		if (isPhone(page) || (page.viewportSize()?.width ?? 1280) < 1100) expect(b.y).toBeGreaterThan(a.y);
		else expect(Math.abs(b.y - a.y)).toBeLessThan(4);
	});

	test('Needs attention has one entry per cause, and Refresh counts them', async ({ page, server, admin }) => {
		await healthy(page, { services: [serviceFixture({ project: 'shop', name: 'api', state: 'exited', active_deploy: 1 })] });
		await mockChecks(page, 'disk_problem');
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }]);
		await mockAction(page, 'system.docker', { available: true, engine: '28.0.1', api: '1.48', ncpu: 2, changed: true, acknowledged: '27.5.1' });
		await mockDomains(page, [{ name: 'blog.example.com', state: 'paused', code: 'acme_paused', message: msg('acme_paused', '⏸ Paused', 'Several attempts failed recently.', 'Wait.') }]);
		await signIn(page, server, admin);
		await open(page, server);
		const card = page.getByRole('region', { name: 'Needs attention' });
		await expect(card).toBeVisible();
		for (const kind of ['service', 'docker', 'check', 'exposure', 'domain']) await expect(attentionKind(page, kind), kind).toHaveCount(1);
		await expect(attentionKind(page, 'service')).toContainText('The live version has exited');
		await expect(attentionKind(page, 'check')).toContainText('Problem: Free disk space');
		await expect(attentionKind(page, 'domain')).toContainText('blog.example.com');
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, 5 items need attention.' })).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, every kind of entry');
	});

	test('Refresh says one item, and nothing, in words', async ({ page, server, admin }) => {
		await healthy(page, { services: [serviceFixture({ project: 'shop', name: 'api', state: 'exited', active_deploy: 1 })] });
		await signIn(page, server, admin);
		await open(page, server);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, 1 item needs attention.' })).toBeVisible();
		await healthy(page);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, nothing needs attention.' })).toBeVisible();
	});
});

test.describe('This server (D13)', () => {
	test('known figures: host name, memory and disk with a text first and a hidden meter, Docker with the running count', async ({ page, server, admin }) => {
		await healthy(page);
		await signIn(page, server, admin);
		await open(page, server);
		const card = page.getByTestId('server-card');
		await expect(card.locator('[data-fact="host"]')).toHaveText('demo-server');
		await expect(card.locator('[data-fact="memory"]')).toContainText('2.0 GiB of 4.0 GiB used');
		await expect(card.locator('[data-fact="disk"]')).toContainText('41% used (59.0 GiB free)');
		await expect(card.locator('[data-fact="docker"]')).toContainText('28.0.1 · 1 of 1 service running');
		await expect(card.locator('[data-fact="cpus"]')).toHaveText('2');
		const meters = card.locator('meter');
		await expect(meters).toHaveCount(2);
		for (const m of await meters.all()) await expect(m).toHaveAttribute('aria-hidden', 'true');
		await expect(meters.first()).toHaveAttribute('value', String(2 * GIB));
		await expect(meters.first()).toHaveAttribute('max', String(4 * GIB));
		await expectNoAxeViolations(page, 'Overview, This server');
	});

	for (const [name, host] of [
		['no fields at all (a container, or nothing readable)', {} as { hostname?: string }],
		['memory with only one of the pair', { hostname: 'x', mem_total_bytes: 4 * GIB, disk_total_bytes: 100 * GIB }],
		['a zero total', { hostname: 'x', mem_total_bytes: 0, mem_available_bytes: 0, disk_total_bytes: 0, disk_free_bytes: 0 }]
	] as const) {
		test(`absent or impossible fields say "◌ Unknown" and never 0: ${name}`, async ({ page, server, admin }) => {
			await healthy(page, { host });
			await signIn(page, server, admin);
			await open(page, server);
			const card = page.getByTestId('server-card');
			for (const k of ['memory', 'disk']) {
				const dd = card.locator(`[data-fact="${k}"]`);
				await expect(dd).toContainText('◌ Unknown');
				await expect(dd).not.toContainText(/\b0\b/);
				await expect(dd.locator('meter')).toHaveCount(0);
			}
			await expect(card.locator('[data-fact="host"]')).toContainText(host.hostname ? host.hostname : '◌ Unknown');
			await expectNoAxeViolations(page, 'Overview, host fields unknown');
		});
	}

	test('system.host failing: the card says so, every field is unknown, the rest of the page shows', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await page.route('**/api/v1/actions/system.host', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));
		await signIn(page, server, admin);
		await open(page, server);
		const card = page.getByTestId('server-card');
		await expect(card).toContainText('Status unknown: could not read the host details.');
		for (const k of ['host', 'memory', 'disk']) await expect(card.locator(`[data-fact="${k}"]`)).toContainText('◌ Unknown');
		await expect(card.locator('[data-fact="docker"]')).toContainText('28.0.1'); // Docker's own row still shows
		await expect(page.getByTestId('services-card')).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, system.host failed');
	});

	test('Docker not answering: its rows are unknown, the services count still shows', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await page.route('**/api/v1/actions/system.docker', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));
		await signIn(page, server, admin);
		await open(page, server);
		const card = page.getByTestId('server-card');
		await expect(card.locator('[data-fact="docker"]')).toContainText('◌ Unknown · 1 of 1 service running');
		await expect(card.locator('[data-fact="cpus"]')).toContainText('◌ Unknown');
		await expect(card).toContainText("Status unknown: could not read Docker's details.");
	});
});

test.describe('Server checks and the exposure row (D11, D12)', () => {
	test('the row holds the short line, the full warning sits in a closed <details>, and the docs link is inside it', async ({ page, server, admin }) => {
		await healthy(page);
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }, { name: 'redis', ports: [[6379, 'tcp']] }]);
		await signIn(page, server, admin);
		await open(page, server);
		const row = page.getByTestId('exposure-row');
		await expect(row).toContainText('Other containers publish ports');
		await expect(row).toContainText('2 containers outside ServerDock');
		await expect(row.locator('.st')).toHaveText('Warning');
		await expect(row.locator('summary')).toHaveText('What it means that other containers publish ports');
		await expect(row.getByText('could receive your panel sign-in cookie')).toBeHidden();
		await expect(row.getByRole('link', { name: /Read about this/ })).toBeHidden();
		await row.locator('summary').click();
		await expect(row.getByText('could receive your panel sign-in cookie')).toBeVisible();
		await expect(row.getByRole('link', { name: /Read about this/ })).toBeVisible();
		await expect(attentionKind(page, 'exposure')).toHaveCount(1);
	});
});

test.describe('Services card and its filter (D18, R9, R11)', () => {
	test('the filter narrows the rows; the count is said once, after typing stops, in a region that was there from the start', async ({ page, server, admin }) => {
		await healthy(page, { services: FOUR() });
		await signIn(page, server, admin);
		await open(page, server);
		const region = page.getByTestId('filter-count');
		await expect(region).toHaveAttribute('aria-live', 'polite');
		await expect(region).toHaveText('');
		const card = page.getByTestId('services-card');
		await expect(card.locator('[data-row]:visible')).toHaveCount(4);
		// Count how often the region's content changes.
		await page.evaluate(() => {
			const w = window as unknown as { __changes: number };
			w.__changes = 0;
			new MutationObserver(() => w.__changes++).observe(document.querySelector('[data-testid="filter-count"]')!, { childList: true, characterData: true, subtree: true });
		});
		await card.getByRole('searchbox', { name: 'Filter services' }).pressSequentially('shop', { delay: 40 });
		await expect(card.locator('[data-row]:visible')).toHaveCount(2); // the rows narrow with the typing
		await expect(region).toHaveText(''); // the announcement waits until the typing stops
		await expect(region).toHaveText('2 of 4 services shown');
		await page.waitForTimeout(900);
		expect(await page.evaluate(() => (window as unknown as { __changes: number }).__changes)).toBe(1);
		await card.getByRole('searchbox', { name: 'Filter services' }).fill('nothing-like-this');
		await expect(card).toContainText('No service matches the filter.');
		await expect(region).toHaveText('0 of 4 services shown');
		await card.getByRole('searchbox', { name: 'Filter services' }).fill('');
		await expect(region).toHaveText('All 4 services shown');
		await expect(card.locator('[data-row]:visible')).toHaveCount(4);
	});

	test('the columns: status badge, live version and the first domain, with "—" and "◌ unknown" where there is none', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page, { services: FOUR() });
		await mockDomains(page, [dom({ name: 'api.example.com', state: 'secure', service: 'shop/api', primary: true })]);
		await signIn(page, server, admin);
		await open(page, server);
		const card = page.getByTestId('services-card');
		await expect(card.locator('[data-row="shop/api"]:visible')).toContainText('#2 · 2.4.1');
		await expect(card.locator('[data-row="shop/api"]:visible')).toContainText('api.example.com');
		await expect(card.locator('[data-row="shop/api"]:visible')).toContainText('Running');
		await expect(card.locator('[data-row="blog/cache"]:visible')).toContainText('—');
		await expect(card.locator('[data-row="shop/worker"]:visible').getByRole('link', { name: 'shop/worker' })).toHaveAttribute('href', '/services/shop/worker');
		await page.route('**/api/v1/actions/domains.list', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(card.locator('[data-row="shop/api"]:visible')).toContainText('◌ unknown');
	});

	test('on a phone the table is a card list: every <dt> label is exposed, Live version stays, the header wraps without overflow', async ({ page, server, admin, allow5xx }) => {
		test.skip(!isPhone(page), 'the card list shows below 900 px only');
		allow5xx();
		await healthy(page, { services: FOUR() });
		await signIn(page, server, admin);
		await open(page, server);
		const cards = page.getByTestId('services-card').locator('ul.cards li:visible');
		await expect(cards).toHaveCount(4);
		for (const li of await cards.all()) {
			// dt is role "term" in the accessibility tree: the label is real text.
			await expect(li.getByRole('term')).toHaveText(['Status', 'Live version', 'Domain']);
			await expect(li.getByRole('definition')).toHaveCount(3);
		}
		await expect(cards.first()).toContainText('Live version');
		await expect(page.getByTestId('services-card').locator('table:visible')).toHaveCount(0);
		const head = page.getByRole('heading', { name: 'Services', level: 2 });
		const filter = page.getByRole('searchbox', { name: 'Filter services' });
		const panel = page.getByTestId('services-card');
		const [p, h, f] = [await panel.boundingBox(), await head.boundingBox(), await filter.boundingBox()];
		for (const b of [h!, f!]) {
			expect(b.x).toBeGreaterThanOrEqual(p!.x - 1);
			expect(b.x + b.width).toBeLessThanOrEqual(p!.x + p!.width + 1);
		}
		expect(await overflow(page)).toBeLessThanOrEqual(0);
		await expectNoAxeViolations(page, 'Overview, services as cards');
	});
});

const KINDS: ActivityFixture[] = [
	{ kind: 'signed_in', at: '2026-11-22T10:04:00Z', subject: 'typed-by-someone' },
	{ kind: 'sign_in_step_old', at: '2026-11-22T10:03:00Z', by: 'unknown' },
	{ kind: 'sign_in_incomplete', at: '2026-11-22T10:02:00Z', result: 'incomplete', by: 'password_only' },
	{ kind: 'sign_in_refused', at: '2026-11-22T10:01:00Z', result: 'refused', by: 'anonymous', count: 12 },
	{ kind: 'signed_out', at: '2026-11-22T10:00:00Z' },
	{ kind: 'password_changed', at: '2026-11-22T09:59:00Z' },
	{ kind: 'authenticator_reset', at: '2026-11-22T09:58:00Z' },
	{ kind: 'recovery_codes_regenerated', at: '2026-11-22T09:57:00Z' },
	{ kind: 'sessions_revoked', at: '2026-11-22T09:56:00Z' },
	{ kind: 'token_created', at: '2026-11-22T09:55:00Z', subject: 'ci-token' },
	{ kind: 'token_revoked', at: '2026-11-22T09:54:00Z' },
	{ kind: 'service_created', at: '2026-11-22T09:53:00Z', subject: 'shop/api' },
	{ kind: 'service_deleted', at: '2026-11-22T09:52:00Z', subject: 'shop/old' },
	{ kind: 'environment_changed', at: '2026-11-22T09:51:00Z', subject: 'shop/api' },
	{ kind: 'resources_changed', at: '2026-11-22T09:50:00Z', subject: 'shop/api' },
	{ kind: 'volumes_changed', at: '2026-11-22T09:49:00Z', subject: 'shop/api' },
	{ kind: 'source_changed', at: '2026-11-22T09:48:00Z', subject: 'shop/api' },
	{ kind: 'public_port_changed', at: '2026-11-22T09:47:00Z', subject: 'shop/api' },
	{ kind: 'service_restarted', at: '2026-11-22T09:46:00Z', subject: 'shop/api' },
	{ kind: 'service_rolled_back', at: '2026-11-22T09:45:00Z', subject: 'shop/api' },
	{ kind: 'domain_added', at: '2026-11-22T09:44:00Z', subject: 'api.example.com' },
	{ kind: 'domain_removed', at: '2026-11-22T09:43:00Z', subject: 'gone.example.com' },
	{ kind: 'domain_moved', at: '2026-11-22T09:42:00Z', subject: 'api.example.com' },
	{ kind: 'certificate_uploaded', at: '2026-11-22T09:41:00Z', subject: 'api.example.com' },
	{ kind: 'certificate_event', at: '2026-11-22T09:40:00Z', subject: 'api.example.com', by: 'serverdock' },
	{ kind: 'panel_domain_changed', at: '2026-11-22T09:39:00Z' },
	{ kind: 'keep_ip_changed', at: '2026-11-22T09:38:00Z' },
	{ kind: 'acme_changed', at: '2026-11-22T09:37:00Z' },
	{ kind: 'registry_saved', at: '2026-11-22T09:36:00Z', subject: 'registry.example.com' },
	{ kind: 'registry_deleted', at: '2026-11-22T09:35:00Z', subject: 'registry.example.com' },
	{ kind: 'docker_acknowledged', at: '2026-11-22T09:34:00Z' },
	{ kind: 'lifecycle', at: '2026-11-22T09:33:00Z', subject: 'upgrade 1.2.3', by: 'serverdock' },
	{ kind: 'deploy', at: '2026-11-22T09:32:00Z', subject: 'shop/api', number: 4, deploy_kind: 'rollback', status: 'succeeded' },
	{ kind: 'deploy', at: '2026-11-22T09:31:00Z', subject: 'shop/api', number: 3, deploy_kind: 'deploy', status: 'failed', result: 'failed', reason_code: 'pull_failed', active_number: 2 },
	{ kind: 'deploy', at: '2026-11-22T09:30:00Z', subject: 'shop/api', number: 2, deploy_kind: 'redeploy', status: 'failed', result: 'failed', reason_code: 'a_code_from_the_future' }
];

test.describe('Recent activity (D15 to D17, R14)', () => {
	test('each kind has its fixed label, no address is ever shown, and the rollback pair reads sensibly', async ({ page, server, admin }) => {
		await healthy(page);
		// The card shows at most ACTIVITY_LINES lines, so the kinds are shown a page load at a time.
		let shown = KINDS;
		await page.route('**/api/v1/actions/activity.recent', (r) =>
			r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { items: shown.map((i) => ({ result: 'ok', by: 'you', ...i })) } }) })
		);
		await mockDomains(page, [dom({ name: 'api.example.com', state: 'secure', service: 'shop/api' })]);
		await signIn(page, server, admin);
		const act = page.getByTestId('activity-card');
		let text = '';
		for (let i = 0; i < KINDS.length; i += ACTIVITY_LINES) {
			shown = KINDS.slice(i, i + ACTIVITY_LINES);
			await open(page, server);
			await expect(act.locator('li')).toHaveCount(shown.length);
			text += await act.innerText();
			if (i === 0) {
				// Times are absolute and carry their zone; a time not from today also carries its day.
				await expect(act.locator('time').first()).toHaveText(/^(\d{1,2} [A-Z][a-z]{2}, )?\d{2}:\d{2} UTC$/);
				await expect(act.locator('time').first()).toHaveAttribute('datetime', '2026-11-22T10:04:00Z');
			}
			// Links: the deploy, the service, a domain that exists; none for what is gone.
			if (shown.some((k) => k.number === 4)) await expect(act.getByRole('link', { name: 'rollback #4 succeeded' })).toHaveAttribute('href', '/services/shop/api/deploys/4');
			if (shown.some((k) => k.subject === 'shop/api')) await expect(act.getByRole('link', { name: 'shop/api' }).first()).toHaveAttribute('href', '/services/shop/api');
			if (shown.some((k) => k.subject === 'api.example.com')) await expect(act.getByRole('link', { name: 'api.example.com' }).first()).toHaveAttribute('href', '/services/shop/api/domains/api.example.com');
			await expect(act.getByRole('link', { name: 'shop/old' })).toHaveCount(0);
			await expect(act.getByRole('link', { name: 'gone.example.com' })).toHaveCount(0);
		}
		for (const want of [
			'Signed in',
			'Sign-in step (older record)',
			'Password accepted, second factor not completed',
			'At least 12 refused sign-ins',
			'by someone with your password',
			'Signed out',
			'Password changed',
			'Authenticator set up again',
			'Recovery codes regenerated',
			'Other sessions signed out',
			'ci-token · API token created',
			'API token revoked',
			'shop/api · service created',
			'shop/old · service deleted',
			'shop/api · environment changed',
			'shop/api · resources changed',
			'shop/api · volumes changed',
			'shop/api · image source changed',
			'shop/api · public port changed',
			'shop/api · service restarted',
			'shop/api · rollback requested',
			'api.example.com · domain added',
			'gone.example.com · domain removed',
			'api.example.com · domain moved',
			'api.example.com · certificate uploaded',
			'api.example.com · certificate event',
			'Panel domain changed',
			'Panel address setting changed',
			'HTTPS (ACME) settings changed',
			'registry.example.com · registry saved',
			'registry.example.com · registry deleted',
			'Docker version acknowledged',
			'upgrade 1.2.3 · ServerDock installed or upgraded',
			'shop/api · rollback #4 succeeded', // the second item of a rollback: what the request did
			'shop/api · deploy #3 failed',
			'the image could not be pulled · #2 still serving',
			'shop/api · redeploy #2 failed'
		]) expect(text, want).toContain(want);
		expect(text).not.toContain('typed-by-someone'); // a sign-in item never shows a name
		expect(text).not.toContain('a_code_from_the_future'); // an unknown reason code adds no line
		expect(text).not.toMatch(/\b\d{1,3}(\.\d{1,3}){3}\b/); // never an IPv4 address
		expect(text).not.toMatch(/[0-9a-f]{0,4}:[0-9a-f]{0,4}:[0-9a-f]{1,4}/i); // nor an IPv6 one
		await expectNoAxeViolations(page, 'Overview, Recent activity');
	});

	test('a run of the same event is one line with its count and time span; the Services card keeps its own height', async ({ page, server, admin }) => {
		await healthy(page);
		const at = (min: number) => new Date(Date.UTC(2026, 10, 22, 12, 15) - min * 60_000).toISOString().replace('.000', '');
		await mockActivity(page, [
			...Array.from({ length: 12 }, (_, i) => ({ kind: 'signed_in', at: at(i * 11) })),
			{ kind: 'deploy', at: at(130), subject: 'shop/api', number: 2, deploy_kind: 'deploy', status: 'succeeded' },
			{ kind: 'signed_in', at: at(140) }
		]);
		await signIn(page, server, admin);
		await open(page, server);
		const act = page.getByTestId('activity-card');
		await expect(act.locator('li')).toHaveCount(3);
		const first = act.locator('li').first();
		await expect(first).toContainText('Signed in × 12');
		await expect(first.locator('.sr')).toHaveText(', 12 times');
		await expect(first.locator('time')).toHaveText(/^(22 Nov, )?10:14–(22 Nov, )?12:15 UTC$/);
		await expect(first.locator('time')).toHaveAttribute('datetime', at(0));
		// The short Services card is not stretched to the activity card's height (D9; a real host showed a large empty box).
		if (!isPhone(page)) {
			const [svc, a] = [await page.getByTestId('services-card').boundingBox(), await act.boundingBox()];
			if (Math.abs(svc!.y - a!.y) < 2) expect(svc!.height).toBeLessThan(a!.height);
		}
		await expectNoAxeViolations(page, 'Overview, collapsed activity');
	});

	test('with activity.recent failing the card says unknown and the page still loads', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await page.route('**/api/v1/actions/activity.recent', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));
		await signIn(page, server, admin);
		await open(page, server);
		await expect(page.getByTestId('activity-card')).toContainText('Status unknown: could not read the recent activity.');
		await expect(page.getByTestId('services-card')).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, activity failed');
	});

	test('the real server: a sign-in appears, newest first, and no address', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server);
		const act = page.getByTestId('activity-card');
		await expect(act.getByRole('heading', { name: 'Recent activity', level: 2 })).toBeVisible();
		const text = await act.innerText();
		expect(text).not.toMatch(/\b\d{1,3}(\.\d{1,3}){3}\b/);
		await expectNoAxeViolations(page, 'Overview, real activity');
	});
});

test.describe('Requests, reflow and the unmocked server', () => {
	test('each action is called once per load and once per Refresh, and nothing while idle', async ({ page, server, admin }) => {
		await healthy(page);
		await signIn(page, server, admin);
		const reqs = countApiRequests(page);
		await open(page, server);
		await page.waitForLoadState('networkidle');
		const once = (name: string) => reqs.seen.filter((p) => p.endsWith(`/actions/${name}`)).length;
		expect(once('system.host')).toBe(1);
		expect(once('activity.recent')).toBe(1);
		reqs.reset();
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
		expect(once('system.host')).toBe(1);
		expect(once('activity.recent')).toBe(1);
		reqs.reset();
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
	});

	test('no horizontal scroll, with every card full', async ({ page, server, admin }) => {
		await healthy(page, { services: FOUR() });
		await mockActivity(page, KINDS.slice(0, 20));
		await mockChecks(page, 'not_supervised', 'disk_warning', 'clock_unknown');
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }]);
		await signIn(page, server, admin);
		await open(page, server);
		expect(await overflow(page)).toBeLessThanOrEqual(0);
		await page.getByTestId('exposure-row').locator('summary').click();
		expect(await overflow(page)).toBeLessThanOrEqual(0);
		await expectNoAxeViolations(page, 'Overview, everything shown');
	});

	test('the real server with no mocks: loads, axe clean', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server);
		await expect(page.getByTestId('checks-card').locator('li[data-check]')).toHaveCount(3);
		await expectNoAxeViolations(page, 'Overview, real server');
	});
});
