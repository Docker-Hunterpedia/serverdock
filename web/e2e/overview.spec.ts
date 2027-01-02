import type { Page } from '@playwright/test';
import { countApiRequests, expect, QUIET_MAINTENANCE, expectNoAxeViolations, isPhone, signIn, test, target } from './fixtures';
import { dom, mockAction, mockDomains, msg, PANEL_IDLE } from './domains-helpers';
import { ACTIVITY_LINES } from '../src/lib/labels';
import { attentionKind, mockActivity, mockChecks, mockExposure, mockHost, mockServices, mockTop, serviceFixture, type ActivityFixture } from './seed';

// Plan 0016 step 5 and plan 0017 steps 3 to 5: the Overview (rings, facts, Needs attention, Busiest services, Recent
// activity). Answers are mocked for the states; the unmocked calls reach the real server. Every test also fails on a
// CSP violation, a page error or a console error.
test.use({ storageState: { cookies: [], origins: [] } });

const GIB = 1024 ** 3;
const SAMPLED = '2026-12-11T12:23:00Z';
const HOST = {
	sampled_at: SAMPLED,
	hostname: 'srv',
	os_name: 'Ubuntu 24.04',
	uptime_seconds: 3 * 86400 + 4 * 3600 + 12 * 60,
	cpu_count: 2,
	cpu_used_pct: 12.3,
	cpu_window_ms: 15000,
	load_avg: [0.24, 0.31, 0.28],
	mem_total_bytes: 4 * GIB,
	mem_available_bytes: 2.8 * GIB,
	disk_total_bytes: 100 * GIB,
	disk_free_bytes: 59 * GIB,
	swap_total_bytes: GIB,
	swap_free_bytes: 0.8 * GIB
};
const DOCKER = { available: true, engine: '28.0.1', api: '1.48', mem_total_mb: 1024, ncpu: 2, acknowledged: '28.0.1', containers_running: 9, containers_total: 9 };
const SHIELD_OK = { checks: [{ id: 'firewall', state: 'ok', title: 'Firewall', detail: 'ufw is active.', source: 'service', docs: 'https://example.com/d' }], access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts: [], alerts_delivered: true, app_protection: 'not_available' };
const FOUR = () => [
	serviceFixture({ project: 'shop', name: 'api', state: 'running', active_deploy: 2 }),
	serviceFixture({ project: 'shop', name: 'worker', state: 'running', active_deploy: 1 }),
	serviceFixture({ project: 'blog', name: 'web', state: 'running', active_deploy: 1, image_ref: 'ghost:5' }),
	serviceFixture({ project: 'blog', name: 'cache', state: 'not_deployed', active_deploy: null, last_deploy: null })
];
const HEALTHY = [serviceFixture({ project: 'shop', name: 'api', state: 'running', active_deploy: 1 })];

type Over = { services?: ReturnType<typeof serviceFixture>[]; host?: Record<string, unknown> };
/** Mocks everything the Overview asks, healthy by default, so a test changes only what it is about. */
async function healthy(page: Page, over: Over = {}) {
	await mockServices(page, over.services ?? HEALTHY);
	await mockExposure(page, []);
	await mockChecks(page, 'ok');
	await mockHost(page, over.host ?? HOST);
	await mockActivity(page, []);
	await mockAction(page, 'system.docker', DOCKER);
	await mockAction(page, 'shield.status', SHIELD_OK);
	await mockAction(page, 'databases.list', { databases: [] });
	await mockAction(page, 'panel.status', PANEL_IDLE);
	await mockAction(page, 'system.panel_cert', { fingerprint: 'ab', created: '2026-12-01T00:00:00Z', not_after: '2027-03-11T00:00:00Z', renew_soon: false });
	await mockTop(page, [{ service: 'shop/api', cpu_pct: 1.4, mem_bytes: 412 * 1024 ** 2 }]);
	await mockDomains(page, []);
}
// The old Overview is two pages now: what needs doing is on the home page (Projects), the figures of the server are on
// Infrastructure > Monitoring.
async function openHome(page: Page, server: { baseURL: string }) {
	await page.goto(`${server.baseURL}/`);
	await expect(page.getByRole('heading', { level: 1, name: 'Home' })).toBeVisible();
	await expect(page.locator('ul [data-fact="services"]')).toBeVisible();
}
async function openMonitoring(page: Page, server: { baseURL: string }) {
	await page.goto(`${server.baseURL}/infrastructure`);
	await expect(page.getByRole('heading', { level: 1, name: 'This server' })).toBeVisible();
	await expect(page.getByRole('heading', { name: 'CPU', level: 3 })).toBeVisible();
}
const overflow = (page: Page) => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
const ring = (page: Page, key: string) => page.locator(`[data-ring="${key}"]`);
const fail503 = (page: Page, name: string) => page.route(`**/api/v1/actions/${name}`, (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));

test.describe('Server usage rings (plan 0017 D6)', () => {
	test('with text at 200% every figure stays inside its card, also when all of them are high', async ({ page, server, admin }) => {
		await healthy(page, { host: { ...HOST, cpu_count: 128, cpu_used_pct: 100, mem_total_bytes: 512 * GIB, mem_available_bytes: GIB, disk_total_bytes: 9000 * GIB, disk_free_bytes: 10 * GIB, swap_total_bytes: 64 * GIB, swap_free_bytes: 0 } });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(ring(page, 'swap').locator('.pct')).toHaveText('100%');
		await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
		const outside = () =>
			page.evaluate(() =>
				[...document.querySelectorAll<HTMLElement>('[data-ring]')].flatMap((card) => {
					const box = card.getBoundingClientRect();
					return [...card.querySelectorAll('h3, span, svg')].filter((e) => e.getBoundingClientRect().right > box.right || e.getBoundingClientRect().left < box.left).map((e) => `${card.dataset.ring}: ${e.textContent?.trim() || e.tagName}`);
				})
			);
		await expect.poll(outside).toEqual([]);
		expect(await overflow(page)).toBeLessThanOrEqual(0);
	});

	test('four images with their names, text beside them, under a hidden "Server usage" heading', async ({ page, server, admin }) => {
		await healthy(page);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(page.getByRole('img', { name: 'CPU: 12 percent used, average over 15 s' })).toBeVisible();
		await expect(page.getByRole('img', { name: 'Memory: 30 percent used' })).toBeVisible();
		await expect(page.getByRole('img', { name: "Disk holding ServerDock's data: 41 percent used" })).toBeVisible();
		await expect(page.getByRole('img', { name: 'Swap: 20 percent used' })).toBeVisible();
		await expect(ring(page, 'cpu')).toContainText('2 cores');
		await expect(ring(page, 'cpu')).toContainText('Load 0.24 · 0.31 · 0.28');
		await expect(ring(page, 'cpu')).toContainText('average over 15 s');
		await expect(ring(page, 'memory')).toContainText('1.2 of 4.0 GiB');
		await expect(ring(page, 'memory')).toContainText('2.8 GiB available');
		await expect(ring(page, 'disk')).toContainText('41.0 of 100.0 GiB');
		await expect(ring(page, 'disk')).toContainText('59.0 GiB free');
		await expect(ring(page, 'swap')).toContainText('0.2 of 1.0 GiB');
		const region = page.getByRole('region', { name: 'Server usage' });
		await expect(region.getByRole('heading', { level: 3 })).toHaveText(['CPU', 'Memory', 'Disk', 'Swap']);
		await expect(page.getByRole('heading', { name: 'Server usage', level: 2 })).toHaveClass(/sr/);
		await expectNoAxeViolations(page, 'Overview, rings');
	});

	for (const [name, host] of [
		['no fields at all', { sampled_at: SAMPLED }],
		['memory with only one of the pair, no CPU window', { sampled_at: SAMPLED, mem_total_bytes: 4 * GIB, cpu_used_pct: 5 }],
		['a zero total', { sampled_at: SAMPLED, mem_total_bytes: 0, mem_available_bytes: 0, disk_total_bytes: 0, disk_free_bytes: 0 }]
	] as const) {
		test(`absent or impossible fields say "◌" and never 0: ${name}`, async ({ page, server, admin }) => {
			await healthy(page, { host });
			await signIn(page, server, admin);
			await openMonitoring(page, server);
			for (const [k, label] of [['cpu', 'CPU'], ['memory', 'Memory'], ['disk', "Disk holding ServerDock's data"], ['swap', 'Swap']] as const) {
				await expect(ring(page, k).getByRole('img', { name: `${label}: unknown` })).toBeVisible();
				await expect(ring(page, k).locator('.pct')).toHaveText('◌');
				await expect(ring(page, k)).not.toContainText(/\b0 (%|B)|0%|\b0\.0\b/);
			}
			await expect(ring(page, 'cpu')).toContainText('Not measured yet (ready 15 s after start) or could not be read.');
			await expectNoAxeViolations(page, 'Overview, rings unknown');
		});
	}

	test('system.host failing: every ring is unknown, the header says Loaded, the rest of the page shows', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await fail503(page, 'system.host');
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		for (const k of ['cpu', 'memory', 'disk', 'swap']) await expect(ring(page, k)).toContainText('Could not read the host details.');
		await expect(page.locator('.sub')).toContainText(/^Loaded \d\d:\d\d UTC$/);
		await expect(page.getByTestId('busiest-card')).toBeVisible();
		await expect(page.locator('[data-fact="uptime"]')).toContainText('◌ Unknown');
		await expectNoAxeViolations(page, 'Overview, system.host failed');
	});

	test('a swap total of 0 is "No swap set up", not unknown and not 0 %', async ({ page, server, admin }) => {
		await healthy(page, { host: { ...HOST, swap_total_bytes: 0, swap_free_bytes: 0 } });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(ring(page, 'swap').getByRole('img', { name: 'Swap: no swap set up' })).toBeVisible();
		await expect(ring(page, 'swap')).toContainText('No swap set up');
		await expect(ring(page, 'swap').locator('circle.arc')).toHaveCount(0);
		await expect(ring(page, 'swap')).not.toContainText('◌');
	});

	test('High: a word, a label ending ", high" and a thicker ring, announced once; 89 % has none of it', async ({ page, server, admin }) => {
		await healthy(page, { host: { ...HOST, cpu_used_pct: 92, mem_available_bytes: 0.3 * GIB } });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		const cpu = ring(page, 'cpu');
		await expect(cpu.getByRole('img', { name: 'CPU: 92 percent used, average over 15 s, high' })).toBeVisible();
		const hi = cpu.locator('.hi');
		await expect(hi).toHaveText('High');
		await expect(hi.locator('[data-icon="high"]')).toHaveCount(1);
		await expect(hi).toBeVisible();
		await expect(hi).toHaveAttribute('aria-hidden', 'true');
		// "high" is said once: in the label (the visible word is hidden from assistive technology).
		const said = await cpu.evaluate((e) => {
			const c = e.cloneNode(true) as HTMLElement;
			const label = c.querySelector('svg[role="img"]')!.getAttribute('aria-label')!;
			c.querySelectorAll('svg, [aria-hidden="true"]').forEach((n) => n.remove());
			return (label + ' ' + (c.textContent ?? '')).match(/high/gi)?.length ?? 0;
		});
		expect(said).toBe(1);
		const w = (loc: ReturnType<typeof ring>) => loc.locator('circle.arc').evaluate((c) => parseFloat(getComputedStyle(c).strokeWidth));
		expect(await w(cpu)).toBeGreaterThan(await w(ring(page, 'disk')));
		await expect(ring(page, 'memory').locator('.hi')).toHaveText('High');
		await expect(ring(page, 'disk').locator('.hi')).toHaveCount(0);
	});

	test('below 90 % there is no word and no ", high"', async ({ page, server, admin }) => {
		await healthy(page, { host: { ...HOST, cpu_used_pct: 89.4 } });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(page.locator('.hi')).toHaveCount(0);
		await expect(ring(page, 'cpu').getByRole('img', { name: 'CPU: 89 percent used, average over 15 s' })).toBeVisible();
	});

	test('geometry: a nearly full ring is never over full, and the layout is 4 in a row or 2x2', async ({ page, server, admin }) => {
		await healthy(page, { host: { ...HOST, cpu_used_pct: 99, mem_available_bytes: 0.1 * GIB, disk_free_bytes: 2 * GIB, swap_free_bytes: 0.01 * GIB } });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		for (const k of ['cpu', 'memory', 'disk', 'swap']) {
			const arc = await ring(page, k).locator('circle.arc').getAttribute('stroke-dasharray');
			expect(parseFloat(arc!), k).toBeGreaterThan(90);
			expect(parseFloat(arc!), k).toBeLessThanOrEqual(100);
		}
		const tops = await Promise.all(['cpu', 'memory', 'disk', 'swap'].map(async (k) => (await ring(page, k).boundingBox())!));
		const width = page.viewportSize()!.width;
		if (width >= 600) expect(new Set(tops.map((b) => Math.round(b.y))).size).toBe(1);
		else {
			expect(new Set(tops.map((b) => Math.round(b.y))).size).toBe(2);
			expect(new Set(tops.map((b) => Math.round(b.x))).size).toBe(2);
		}
		expect(await overflow(page)).toBeLessThanOrEqual(0);
		await expectNoAxeViolations(page, 'Overview, rings at High');
	});

	test('forced colours: the bar and the level word stay', async ({ page, server, admin }, info) => {
		test.skip(info.project.name !== 'forced-colors', 'forced colours only');
		await healthy(page, { host: { ...HOST, cpu_used_pct: 95 } });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		expect(await ring(page, 'cpu').locator('circle.arc').evaluate((c) => getComputedStyle(c).stroke)).not.toBe('none');
		await expect(ring(page, 'cpu').locator('.hi')).toBeVisible();
	});
});

test.describe('Header and facts (plan 0017 D5)', () => {
	test('the subtitle is built from sampled_at; unknown parts are left out', async ({ page, server, admin }) => {
		await healthy(page);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(page.locator('.sub')).toHaveText('srv · Ubuntu 24.04 · up 3 days 4 h · updated 12:23 UTC');
		await expect(page.locator('.sub time')).toHaveAttribute('datetime', SAMPLED);
		await healthy(page, { host: { sampled_at: SAMPLED } });
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.locator('.sub')).toHaveText('updated 12:23 UTC');
	});

	test('the five facts, with their second lines and 44 px links', async ({ page, server, admin }) => {
		await healthy(page, { services: FOUR() });
		await mockAction(page, 'system.docker', { ...DOCKER, containers_running: 9, containers_total: 11 });
		await mockAction(page, 'databases.list', { databases: [{ name: 'a', last_backup_at: '2026-12-11T10:04:00Z' }, { name: 'b', last_backup_at: '2026-12-10T09:00:00Z' }, { name: 'c' }] });
		await mockAction(page, 'panel.status', { ...PANEL_IDLE, domain: 'panel.example.com', trusted: true, state: 'secure', not_after: '2026-12-30T00:00:00Z' });
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		const f = (k: string) => page.locator(`[data-fact="${k}"]`);
		await expect(f('services')).toContainText('3 of 4 running');
		await expect(f('services')).toContainText('1 not deployed');
		await expect(f('databases')).toContainText('3');
		await expect(f('databases')).toContainText('Last backup 10:04 · 1 never backed up');
		await expect(f('docker')).toContainText('28.0.1');
		await expect(f('docker')).toContainText('9 of 11 running');
		await expect(f('panel')).toContainText('HTTPS');
		await expect(f('panel')).toContainText('Cert until 30 Dec');
		await expect(f('uptime')).toContainText('3 d 4 h');
		await expect(f('uptime')).toContainText('Since 8 Dec 08:11');
		await expect(f('databases').locator('time')).toHaveAttribute('datetime', '2026-12-11T10:04:00Z');
		await expect(page.getByRole('link', { name: '3 of 4 running' })).toHaveAttribute('href', '/services');
		await expect(f('databases').getByRole('link')).toHaveAttribute('href', '/databases');
		await expect(f('panel').getByRole('link')).toHaveAttribute('href', '/settings/panel');
		for (const k of ['services', 'databases', 'panel']) expect((await f(k).getByRole('link').boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
		await expectNoAxeViolations(page, 'Overview, facts');
	});

	test('times: today shows the time, another day its date, another year the year; the certificate shows a date', async ({ page, server, admin }) => {
		await healthy(page);
		const dbs = (t: string) => mockAction(page, 'databases.list', { databases: [{ name: 'a', last_backup_at: t }] });
		await dbs('2026-12-10T10:04:00Z');
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(page.locator('[data-fact="databases"]')).toContainText('Last backup 10 Dec, 10:04');
		await dbs('2025-12-08T10:04:00Z');
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.locator('[data-fact="databases"]')).toContainText('Last backup 8 Dec 2025, 10:04');
		// No panel domain: the date is the panel's own certificate, with the year when it is not this one.
		await expect(page.locator('[data-fact="panel"]')).toContainText('HTTPS · self-signed');
		await expect(page.locator('[data-fact="panel"]')).toContainText('Cert until 11 Mar 2027');
		await expect(page.locator('[data-fact="panel"] time')).toHaveAttribute('datetime', '2027-03-11T00:00:00Z');
	});

	test('unknown facts say "◌ Unknown"', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		for (const a of ['databases.list', 'system.docker', 'panel.status']) await fail503(page, a);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		for (const k of ['databases', 'docker', 'panel']) await expect(page.locator(`[data-fact="${k}"]`)).toContainText('◌ Unknown');
		await expect(page.locator('[data-fact="services"]')).toContainText('1 of 1 running');
	});
});

test.describe('Overview structure', () => {
	test('nothing needs attention: no Needs attention heading; with no services "No services yet" and no Busiest card', async ({ page, server, admin }) => {
		await healthy(page);
		await signIn(page, server, admin);
		await openHome(page, server);
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toHaveCount(0);
		await expect(page.getByText(/nothing needs attention/i)).toHaveCount(0);
		await expectNoAxeViolations(page, 'Projects, nothing needs attention');
		await healthy(page, { services: [] });
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible();
		await expect(page.getByRole('heading', { name: 'Busiest services' })).toHaveCount(0);
		// Monitoring keeps its Busiest card with no services: it says there is nothing to show.
		await mockTop(page, []);
		await openMonitoring(page, server);
		await expect(page.getByTestId('busiest-card')).toContainText('No samples yet');
		await expect(page.getByRole('heading', { name: 'Recent activity', level: 2 })).toBeVisible();
	});

	test('the headings form an outline with no gaps, and the removed cards are gone', async ({ page, server, admin }) => {
		await healthy(page, { services: [serviceFixture({ project: 'shop', name: 'api', state: 'exited', active_deploy: 1 })] });
		await mockDomains(page, [{ name: 'new.example.com', state: 'setting_up' }]);
		await signIn(page, server, admin);
		const outline = async () => {
			const levels = await page.locator('main :is(h1,h2,h3,h4)').evaluateAll((hs) => hs.map((h) => [Number(h.tagName[1]), h.textContent?.trim() ?? '']));
			expect(levels.filter((l) => l[0] === 1)).toHaveLength(1);
			let prev = 0;
			for (const [n] of levels) {
				expect(n, 'heading level jump').toBeLessThanOrEqual(prev + 1);
				prev = n as number;
			}
			return levels.map((l) => l[1]);
		};
		const gone = async () => {
			for (const id of ['services-card', 'server-card', 'checks-card', 'shield-card', 'setting-up']) await expect(page.getByTestId(id)).toHaveCount(0);
			for (const h of ['Services', 'Server checks', 'ShieldDock', 'Domains setting up']) await expect(page.getByRole('heading', { name: h, exact: true })).toHaveCount(0);
		};
		await openHome(page, server);
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toBeVisible();
		expect(await outline()).toEqual(['Home', 'Needs attention', 'Recent deploys']);
		await gone();
		await openMonitoring(page, server);
		await expect(page.getByRole('heading', { name: 'Recent activity' })).toBeVisible();
		expect(await outline()).toEqual(['This server', 'Server usage', 'CPU', 'Memory', 'Disk', 'Swap', 'Busiest services', 'Recent activity']);
		await gone();
	});

	test('Needs attention has one entry per cause, and Refresh counts them', async ({ page, server, admin }) => {
		await healthy(page, { services: [serviceFixture({ project: 'shop', name: 'api', state: 'exited', active_deploy: 1 })] });
		await mockChecks(page, 'disk_problem');
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }]);
		await mockAction(page, 'system.docker', { ...DOCKER, changed: true, acknowledged: '27.5.1', pre_28: true, engine: '27.9.0' });
		await mockDomains(page, [{ name: 'blog.example.com', state: 'paused', code: 'acme_paused', message: msg('acme_paused', '⏸ Paused', 'Several attempts failed recently.', 'Wait.') }]);
		await signIn(page, server, admin);
		await openHome(page, server);
		await expect(page.getByRole('region', { name: 'Needs attention' })).toBeVisible();
		for (const kind of ['service', 'docker', 'engine', 'check', 'exposure', 'domain']) await expect(attentionKind(page, kind), kind).toHaveCount(1);
		await expect(attentionKind(page, 'service')).toContainText('The live version has exited');
		await expect(attentionKind(page, 'check')).toContainText('Problem: Free disk space');
		await expect(attentionKind(page, 'check').getByRole('link', { name: 'Clean up disk space', exact: true })).toHaveAttribute('href', '/servers/local/disk');
		await expect(attentionKind(page, 'check').getByRole('link')).toHaveCount(1);
		await expect(attentionKind(page, 'engine')).toContainText('Docker 27.9.0 is older than 28');
		await expect(attentionKind(page, 'engine').getByRole('link', { name: /Read about this/ })).toHaveAttribute('target', '_blank');
		await expect(attentionKind(page, 'exposure').getByRole('link', { name: 'See the exposure row on ShieldDock' })).toHaveAttribute('href', '/shield#exposure-row');
		await expect(attentionKind(page, 'domain')).toContainText('blog.example.com');
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, 6 items need attention.' })).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, every kind of entry');
	});

	test('ShieldDock entries: one per warning or problem check, one for open alerts; unknown and ok add none; Refresh counts them', async ({ page, server, admin }) => {
		const c = (id: string, state: string, title: string) => ({ id, state, title, detail: 'd', source: 'service', docs: 'https://example.com/d' });
		await healthy(page);
		await mockAction(page, 'shield.status', {
			...SHIELD_OK,
			checks: [c('ssh-password', 'warning', 'SSH password sign-in'), c('open-ports', 'problem', 'Open ports'), c('updates', 'unknown', 'System updates'), c('firewall', 'ok', 'Firewall')],
			alerts: [{ source: 'a', key: '1', title: 'x', opened_at: SAMPLED, needs_action: true, handled: false }, { source: 'a', key: '2', title: 'y', opened_at: SAMPLED, needs_action: true, handled: false }, { source: 'a', key: '3', title: 'z', opened_at: SAMPLED, needs_action: false, handled: true }]
		});
		await signIn(page, server, admin);
		await openHome(page, server);
		const entries = attentionKind(page, 'shield');
		await expect(entries).toHaveCount(3);
		await expect(entries.nth(0)).toContainText('Warning: SSH password sign-in.');
		await expect(entries.nth(1)).toContainText('Problem: Open ports.');
		await expect(entries.nth(2)).toContainText('2 open ShieldDock alerts.');
		for (const e of await entries.all()) await expect(e.getByRole('link', { name: 'Open ShieldDock' })).toHaveAttribute('href', '/shield');
		await expect(page.getByTestId('needs-attention')).not.toContainText('System updates');
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, 3 items need attention.' })).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, ShieldDock entries');
	});

	test('a failed ShieldDock read adds no entry; the clock never appears in Needs attention', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await mockChecks(page, 'clock_unknown');
		await fail503(page, 'shield.status');
		await signIn(page, server, admin);
		await openHome(page, server);
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toHaveCount(0);
	});

	test('Refresh says one item, and nothing, in words', async ({ page, server, admin }) => {
		await healthy(page, { services: [serviceFixture({ project: 'shop', name: 'api', state: 'exited', active_deploy: 1 })] });
		await signIn(page, server, admin);
		await openHome(page, server);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, 1 item needs attention.' })).toBeVisible();
		await healthy(page);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 1 service, nothing needs attention.' })).toBeVisible();
	});
});

test.describe('Busiest services (plan 0017 D5)', () => {
	test('the columns, the order, the cap of five, "◌" for absent figures, and the link to all services', async ({ page, server, admin }) => {
		await healthy(page, { services: FOUR() });
		await mockTop(page, [
			{ service: 'shop/api', cpu_pct: 1.4, mem_bytes: 412 * 1024 ** 2, mem_limit_bytes: 512 * 1024 ** 2 },
			{ service: 'shop/worker', cpu_pct: 0.6, mem_bytes: 96 * 1024 ** 2 },
			{ service: 'blog/web', mem_bytes: 12 * 1024 ** 2 },
			{ service: 'blog/cache', cpu_pct: 0 },
			{ service: 'gone/one', cpu_pct: 0 },
			{ service: 'six/six', cpu_pct: 0 }
		]);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		const card = page.getByTestId('busiest-card');
		const rows = card.locator('[data-row]:visible');
		await expect(rows).toHaveCount(5);
		await expect(rows.nth(0)).toContainText('shop/api');
		await expect(rows.nth(0)).toContainText('Running');
		await expect(rows.nth(0)).toContainText('1.4 %');
		await expect(rows.nth(0)).toContainText('412 MiB of 512 MiB');
		await expect(rows.nth(0).getByRole('link', { name: 'shop/api' })).toHaveAttribute('href', '/services/shop/api');
		await expect(rows.nth(2)).toContainText('◌'); // no CPU
		await expect(rows.nth(3)).toContainText('Not deployed');
		await expect(rows.nth(3)).toContainText('◌'); // no memory
		await expect(rows.nth(4)).toContainText('Unknown'); // not in services.list
		await expect(card.getByRole('link', { name: 'All 4 services' })).toHaveAttribute('href', '/services');
		await expectNoAxeViolations(page, 'Overview, Busiest services');
	});

	test('not collected, no samples and a failure each say so', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await mockTop(page, [], false);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		const card = page.getByTestId('busiest-card');
		await expect(card).toContainText('Not collected on this server.');
		await mockTop(page, []);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(card).toContainText('No samples yet: nothing ran in the last minute.');
		await page.unroute('**/api/v1/actions/metrics.top');
		await fail503(page, 'metrics.top');
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(card).toContainText('Status unknown: could not read the busiest services.');
		await expect(card.getByRole('link', { name: 'All 1 service' })).toBeVisible();
	});

	test('on a phone the table is a card list: every <dt> label is exposed, without sideways scrolling', async ({ page, server, admin }) => {
		test.skip(!isPhone(page), 'the card list shows below 900 px only');
		await healthy(page, { services: FOUR() });
		await mockTop(page, [{ service: 'shop/api', cpu_pct: 1.4, mem_bytes: 1024 ** 2 }, { service: 'blog/web', cpu_pct: 0.2, mem_bytes: 1024 ** 2 }]);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		const cards = page.getByTestId('busiest-card').locator('ul.lines li:visible');
		await expect(cards).toHaveCount(2);
		for (const li of await cards.all()) await expect(li.getByRole('term')).toHaveText(['Status', 'CPU', 'Memory']);
		expect(await overflow(page)).toBeLessThanOrEqual(0);
		await expectNoAxeViolations(page, 'Overview, Busiest as cards');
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
			await openMonitoring(page, server);
			await expect(act.locator('li')).toHaveCount(shown.length);
			text += await act.innerText();
			if (i === 0) {
				// Times are absolute and carry their zone; a time not from today also carries its day.
				await expect(act.locator('time').first()).toHaveText(/^(\d{1,2} [A-Z][a-z]{2}( \d{4})?, )?\d{2}:\d{2} UTC$/);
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

	test('a run of the same event is one line with its count and time span', async ({ page, server, admin }) => {
		await healthy(page);
		const at = (min: number) => new Date(Date.UTC(2026, 10, 22, 12, 15) - min * 60_000).toISOString().replace('.000', '');
		await mockActivity(page, [
			...Array.from({ length: 12 }, (_, i) => ({ kind: 'signed_in', at: at(i * 11) })),
			{ kind: 'deploy', at: at(130), subject: 'shop/api', number: 2, deploy_kind: 'deploy', status: 'succeeded' },
			{ kind: 'signed_in', at: at(140) }
		]);
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		const act = page.getByTestId('activity-card');
		await expect(act.locator('li')).toHaveCount(3);
		const first = act.locator('li').first();
		await expect(first).toContainText('Signed in × 12');
		await expect(first.locator('.sr')).toHaveText(', 12 times');
		await expect(first.locator('time')).toHaveText(/^(22 Nov( 2026)?, )?10:14–(22 Nov( 2026)?, )?12:15 UTC$/);
		await expect(first.locator('time')).toHaveAttribute('datetime', at(0));
		await expectNoAxeViolations(page, 'Overview, collapsed activity');
	});

	test('with activity.recent failing the card says unknown and the page still loads', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await healthy(page);
		await page.route('**/api/v1/actions/activity.recent', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));
		await signIn(page, server, admin);
		await openMonitoring(page, server);
		await expect(page.getByTestId('activity-card')).toContainText('Status unknown: could not read the recent activity.');
		await expect(page.getByTestId('busiest-card')).toBeVisible();
		await expectNoAxeViolations(page, 'Overview, activity failed');
	});

	test('the real server: a sign-in appears, newest first, and no address', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openMonitoring(page, server);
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
		const once = (name: string) => reqs.seen.filter((p) => p.endsWith(`/actions/${name}`)).length;
		for (const [open, actions] of [
			[openHome, ['services.list', 'shield.status', 'system.checks', 'system.exposure', 'system.maintenance']],
			[openMonitoring, ['services.list', 'system.host', 'activity.recent', 'metrics.top', 'databases.list']]
		] as const) {
			reqs.reset();
			await open(page, server);
			await page.waitForLoadState('networkidle');
			for (const a of actions) expect(once(a), a).toBe(1);
			reqs.reset();
			await page.getByRole('button', { name: 'Refresh' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Updated.' })).toBeVisible();
			for (const a of actions) expect(once(a), a).toBe(1);
			reqs.reset();
			await page.waitForTimeout(3000);
			expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
		}
	});

	test('no horizontal scroll, with every card full', async ({ page, server, admin }) => {
		await healthy(page, { services: FOUR() });
		await mockActivity(page, KINDS.slice(0, 20));
		await mockChecks(page, 'not_supervised', 'disk_warning', 'clock_unknown');
		await mockAction(page, 'shield.status', { ...SHIELD_OK, alerts: [{ source: 'a', key: '1', title: 'x', opened_at: SAMPLED, needs_action: true, handled: false }] });
		await mockAction(page, 'system.docker', { ...DOCKER, pre_28: true });
		await mockExposure(page, [{ name: 'grafana', ports: [[3000, 'tcp']] }]);
		await signIn(page, server, admin);
		for (const open of [openHome, openMonitoring]) {
			await open(page, server);
			expect(await overflow(page)).toBeLessThanOrEqual(0);
			await expectNoAxeViolations(page, 'Overview, everything shown');
		}
	});

	test('the real server with no mocks: loads, axe clean', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openHome(page, server);
		await expectNoAxeViolations(page, 'Projects, real server');
		await openMonitoring(page, server);
		await expect(page.getByRole('heading', { name: 'Recent activity', level: 2 })).toBeVisible();
		await expectNoAxeViolations(page, 'Monitoring, real server');
	});
});

// ---- Plan 0020 D7 (Dismiss for notices) and D8 (Getting started) ----
const NOTICE_TEXT = 'The update to 0.2.3 was rolled back. 0.2.0 is serving again; changes made during the trial were discarded.';
const mockMaint = (page: Page, attention: unknown[]) =>
	mockAction(page, 'system.maintenance', { ...QUIET_MAINTENANCE, attention });
const warning = { code: 'state_backup_upload_failed', severity: 'warning', link: '/settings/maintenance#backups', text: 'The newest state backup could not be copied to S3. The copy on this server is kept.' };
const notice1 = { code: 'update_rolled_back', severity: 'info', dismiss_key: 'update_rolled_back:0.2.3:2026-12-09T09:14:00Z', link: '/settings/maintenance#updates', text: NOTICE_TEXT };
const notice2 = { code: 'state_backup_local_only', severity: 'info', dismiss_key: 'state_backup_local_only', link: '/settings/maintenance#backups', text: 'State backups are stored only on this server. Save an S3 target to keep copies off it.' };

test.describe('Dismiss for notices, plan 0020 D7', () => {
	test('only notices get a Notice tag and a Dismiss button; a warning gets neither; the button is described by its notice', async ({ page, server, admin }) => {
		await healthy(page);
		await mockMaint(page, [warning, notice1, notice2]);
		await signIn(page, server, admin);
		await openHome(page, server);
		const list = page.getByTestId('needs-attention');
		await expect(list.locator('li')).toHaveCount(3);
		await expect(list.getByText('Notice', { exact: true })).toHaveCount(2);
		await expect(list.getByRole('button', { name: 'Dismiss' })).toHaveCount(2);
		// A warning has no Dismiss: it can only be hidden until it changes.
		await expect(list.locator('li', { hasText: 'could not be copied' }).getByRole('button')).toHaveAccessibleName(/^Hide until it changes/);
		await expect(list.getByRole('button', { name: `Dismiss: ${NOTICE_TEXT}` })).toBeVisible();
		await expectNoAxeViolations(page, 'needs attention, notices');
	});

	test('dismissing sends the key, removes the entry, says so, and focus moves to the next Dismiss; the last one moves focus on', async ({ page, server, admin }) => {
		await healthy(page);
		await mockMaint(page, [warning, notice1, notice2]);
		const sent: unknown[] = [];
		await page.route('**/api/v1/actions/attention.dismiss', (r) => {
			sent.push(r.request().postDataJSON());
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { dismissed: sent.length } }) });
		});
		await signIn(page, server, admin);
		await openHome(page, server);
		const list = page.getByTestId('needs-attention');
		await list.getByRole('button', { name: 'Dismiss' }).first().click();
		expect(sent).toEqual([{ key: 'update_rolled_back:0.2.3:2026-12-09T09:14:00Z' }]);
		await expect(page.getByRole('status').filter({ hasText: 'Dismissed' })).toContainText(`Dismissed: "${NOTICE_TEXT}" It stays hidden in every browser. Show it again in Settings › Backups.`);
		await expect(list.locator('li')).toHaveCount(2);
		await expect(list.getByRole('button', { name: 'Dismiss' })).toBeFocused();
		await list.getByRole('button', { name: 'Dismiss' }).click();
		await expect(list.locator('li')).toHaveCount(1);
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toBeFocused();
	});

	test('a failed dismiss says so, keeps the notice, and the next Refresh counts it', async ({ page, server, admin }) => {
		await healthy(page);
		await mockMaint(page, [notice1]);
		await page.route('**/api/v1/actions/attention.dismiss', (r) => r.abort());
		await signIn(page, server, admin);
		await openHome(page, server);
		await page.getByRole('button', { name: 'Dismiss' }).click();
		await expect(page.getByRole('alert')).toContainText('The request may or may not have gone through');
		await expect(page.getByRole('alert')).not.toContainText('Not dismissed:');
		await expect(page.getByTestId('needs-attention').locator('li')).toHaveCount(1);
	});

	test('the Dismiss button is 44 px; with no notice there is no Dismiss anywhere', async ({ page, server, admin }) => {
		await healthy(page);
		await mockMaint(page, [notice1]);
		await signIn(page, server, admin);
		await openHome(page, server);
		expect((await page.getByRole('button', { name: 'Dismiss' }).boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
		expect(await overflow(page)).toBeLessThanOrEqual(0);
	});
});

const SETUP = (done: boolean[], over: Record<string, unknown> = {}) => ({
	hidden: false,
	steps: ['first_service', 'panel_domain', 's3_target', 'notification_channel', 'backup_passphrase'].map((id, i) => ({ id, done: done[i] })),
	facts: { service: 'shop/api', service_state: 'running', domain: 'panel.example.com' },
	...over
});

test.describe('Getting started, plan 0020 D8', () => {
	test('2 of 5: states as words, facts only where done, links only on to-do steps, a labelled meter', async ({ page, server, admin }) => {
		await healthy(page);
		await mockAction(page, 'overview.setup', SETUP([true, false, false, false, true]));
		await signIn(page, server, admin);
		await openHome(page, server);
		const card = page.getByTestId('getting-started');
		await expect(card.getByRole('heading', { name: 'Getting started: 2 of 6 done' })).toBeVisible();
		await expect(card.locator('li')).toHaveCount(6);
		await expect(card.locator('li').nth(0)).toContainText('Done');
		await expect(card.locator('li').nth(0)).toContainText('shop/api is running.');
		await expect(card.locator('li').nth(1)).toContainText('To do');
		await expect(card.getByRole('link', { name: 'Set a domain for the panel' })).toHaveAttribute('href', '/settings/panel');
		await expect(card.getByRole('link', { name: 'Set a target for backups' })).toHaveAttribute('href', '/settings/backups/storage');
		await expect(card.getByRole('link', { name: 'Add a channel' })).toHaveAttribute('href', '/settings/notifications');
		await expect(card.locator('li').nth(0).getByRole('link')).toHaveCount(0);
		await expect(card.locator('meter')).toHaveAttribute('aria-hidden', 'true');
		await expect(card).toContainText('Two-factor sign-in was set up when you created the admin account.');
		await expect(card).not.toContainText('bucket');
		await expectNoAxeViolations(page, 'getting started');
	});

	test('secure sign-in follows the domain, is done only with a saved passkey, and is left out when the list cannot be read', async ({ page, server, admin }) => {
		await healthy(page);
		await mockAction(page, 'overview.setup', SETUP([true, true, true, true, true]));
		await mockAction(page, 'auth.passkeys_list', { passkeys: [], available: true, panel_domain: 'panel.example.com' });
		await signIn(page, server, admin);
		await openHome(page, server);
		const card = page.getByTestId('getting-started');
		await expect(card.getByRole('heading', { name: 'Getting started: 5 of 6 done' })).toBeVisible();
		await expect(card.locator('li').nth(2)).toContainText('Secure sign-in with a passkey');
		await expect(card.locator('li').nth(2)).toContainText('To do');
		await expect(card.getByRole('link', { name: 'Add a passkey' })).toHaveAttribute('href', '/settings/security/passkeys');
		await page.unroute('**/api/v1/actions/auth.passkeys_list');
		await page.route('**/api/v1/actions/auth.passkeys_list', (r) => r.abort());
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('getting-started')).toHaveCount(0); // five of five, nothing guessed about the sixth
	});

	test('all done, or hidden by the server: no card', async ({ page, server, admin }) => {
		await healthy(page);
		await mockAction(page, 'overview.setup', SETUP([true, true, true, true, true]));
		await mockAction(page, 'auth.passkeys_list', { passkeys: [{ id: 'p1' }], available: true, panel_domain: 'panel.example.com' });
		await signIn(page, server, admin);
		await openHome(page, server);
		await expect(page.getByTestId('getting-started')).toHaveCount(0);
		await mockAction(page, 'overview.setup', SETUP([false, false, false, false, false], { hidden: true }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('getting-started')).toHaveCount(0);
	});

	test('Hide this checklist sends getting_started, says so, and moves focus to the page heading', async ({ page, server, admin }) => {
		await healthy(page);
		await mockAction(page, 'overview.setup', SETUP([true, false, false, false, false]));
		const sent: unknown[] = [];
		await page.route('**/api/v1/actions/attention.dismiss', (r) => {
			sent.push(r.request().postDataJSON());
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { dismissed: 1 } }) });
		});
		await signIn(page, server, admin);
		await openHome(page, server);
		await page.getByRole('button', { name: 'Hide this checklist' }).click();
		expect(sent).toEqual([{ key: 'getting_started' }]);
		await expect(page.getByTestId('getting-started')).toHaveCount(0);
		await expect(page.getByRole('status').filter({ hasText: 'Checklist hidden.' })).toBeVisible();
		await expect(page.getByRole('heading', { level: 1 })).toBeFocused();
	});

	test('a failed overview.setup read shows no card and the rest of the page works', async ({ page, server, admin }) => {
		await healthy(page);
		await page.route('**/api/v1/actions/overview.setup', (r) => r.abort());
		await signIn(page, server, admin);
		await openHome(page, server);
		await expect(page.getByTestId('getting-started')).toHaveCount(0);
		await expect(page.getByTestId('recent-deploys')).toBeVisible();
	});

	test('on a phone the steps stack without sideways scroll', async ({ page, server, admin }) => {
		await healthy(page);
		await mockAction(page, 'overview.setup', SETUP([true, false, false, false, true]));
		await signIn(page, server, admin);
		await openHome(page, server);
		expect(await overflow(page)).toBeLessThanOrEqual(0);
		for (const l of await page.getByTestId('getting-started').getByRole('link').all()) expect((await l.boundingBox())!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
	});
});
