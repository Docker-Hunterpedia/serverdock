import { countApiRequests, expect, expectNoAxeViolations, homeLoaded, signIn, callAction, test } from './fixtures';
import { attentionKind, mockAction, CHECKS_DOCS, checksFixture, mockChecks, mockExposure, mockServices, serviceFixture, type CheckKind } from './seed';

// Plan 0009 step 12 (D16a, Revision 11): the server checks. The list lives on the ShieldDock page (plan 0017 D7); Needs attention on the Overview still
// counts the ones that are not OK and links to them. The answers
// are mocked for the states; the last test asks the real server. Every state has a word
// and a symbol, every item its button or the exact docs link, and none shows a host path.
test.use({ storageState: { cookies: [], origins: [] } });

type Case = { name: string; kinds: CheckKind[]; word?: string; icon?: string; symbol?: string; title?: string; items: number; clockUnknown?: boolean };
const CASES: Case[] = [
	{ name: 'none failing', kinds: ['ok'], items: 0 },
	{ name: 'not supervised', kinds: ['not_supervised'], word: 'Warning', icon: 'warn', title: 'ServerDock does not look supervised', items: 1 },
	{ name: 'low disk, warning', kinds: ['disk_warning'], word: 'Warning', icon: 'warn', title: "Free disk space for ServerDock's data", items: 1 },
	{ name: 'low disk, problem', kinds: ['disk_problem'], word: 'Problem', symbol: '✕', title: "Free disk space for ServerDock's data", items: 1 },
	{ name: 'disk unreadable', kinds: ['disk_unknown'], word: 'Unknown', symbol: '◌', title: "Free disk space for ServerDock's data", items: 1 },
	{ name: 'clock unknown', kinds: ['clock_unknown'], items: 0, clockUnknown: true },
	{ name: 'not supervised and low disk', kinds: ['not_supervised', 'disk_problem', 'clock_unknown'], word: 'Warning', icon: 'warn', title: 'ServerDock does not look supervised', items: 2, clockUnknown: true }
];

// ShieldDock's own checks are real-host dependent; they are answered healthy here so only the server checks count.
const SHIELD_OK = { checks: [], access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts: [], alerts_delivered: true, app_protection: 'not_available' };

test.describe('Server checks', () => {
	test.beforeEach(async ({ page }) => {
		await mockAction(page, 'shield.status', SHIELD_OK);
	});

	for (const c of CASES) {
		test(`${c.name}: a word, a symbol, the link, no axe violations`, async ({ page, server, admin }) => {
			// One healthy service: the page shows the same whatever the checks say.
			await mockServices(page, [serviceFixture({ project: 'shop', name: 'web', state: 'running', active_deploy: 1 })]);
			await mockExposure(page, []);
			await mockChecks(page, ...c.kinds);
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}/`);
			await homeLoaded(page);
			await expect(page.getByTestId('checks-card')).toHaveCount(0); // the list is on ShieldDock now
			const list = attentionKind(page, 'check');
			await expect(list).toHaveCount(c.items);
			// The Needs attention card exists if and only if it has entries (the clock is never one).
			await expect(page.getByRole('heading', { name: 'Needs attention', level: 2 })).toHaveCount(c.items === 0 ? 0 : 1);
			await expect(page.getByText('Nothing needs attention')).toHaveCount(0);
			for (const li of await list.all()) {
				// The word and the title are text; the symbol is decoration next to them.
				await expect(li.locator('strong')).toContainText(/^(Warning|Problem|Unknown): .+\.$/);
				if ((await li.locator('strong').innerText()).startsWith('Warning')) await expect(li.locator('[data-icon="warn"]')).toHaveCount(1);
				else await expect(li.locator('span[aria-hidden="true"]').first()).toHaveText(/^[✕◌]$/);
				const text = await li.locator('strong').innerText();
				if (text.includes('Free disk space') && !text.startsWith('Unknown')) {
					// Low disk space has a button to the page that frees some, and no other link.
					await expect(li.getByRole('link')).toHaveCount(1);
					await expect(li.getByRole('link', { name: 'Clean up disk space', exact: true })).toHaveAttribute('href', '/settings/housekeeping#disk-use');
					continue;
				}
				const link = li.getByRole('link', { name: /Read about .* \(opens the website\)/ });
				await expect(link).toHaveAttribute('href', CHECKS_DOCS);
				await expect(link).toHaveAttribute('target', '_blank');
				await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
				await expect(li.getByRole('link', { name: /See the check on ShieldDock/ })).toHaveAttribute('href', /^\/shield#check-/);
			}
			if (c.word) {
				const first = list.first();
				await expect(first.locator('strong')).toContainText(`${c.word}: ${c.title}.`);
				if (c.icon) await expect(first.locator(`[data-icon="${c.icon}"]`)).toHaveCount(1);
				else await expect(first.locator('span[aria-hidden="true"]').first()).toHaveText(c.symbol!);
			}
			await expectNoAxeViolations(page, `Overview, server checks: ${c.name}`);
			await page.goto(`${server.baseURL}/shield`);
			const card = page.getByTestId('checks-card');
			await expect(card).toBeVisible();
			// Every check is a row of the Server checks list with a glyph, its title and the state word at the end.
			await expect(card.locator('li[data-check]')).toHaveCount(3);
			if (c.word) {
				// The row says it too, with the state word at its end.
				await expect(card.locator('li[data-check]', { hasText: c.title! }).first().locator('.st')).toHaveText(c.word);
			}
			// The clock is a row of the card, with a glyph and a word, and never an item of Needs attention.
			const clockRow = card.locator('li[data-check="clock"]');
			await expect(clockRow).toContainText('Clock');
			if (c.clockUnknown) {
				await expect(clockRow).toContainText('Unknown');
				await expect(clockRow.locator('span[aria-hidden="true"]').first()).toHaveText('◌');
				await expect(clockRow).toContainText('systemd-timesyncd does not report a synchronised clock.');
				await expect(clockRow.locator('code')).toHaveText('timedatectl');
			} else {
				await expect(clockRow).toContainText('systemd-timesyncd reports that the clock is synchronised.');
				await expect(clockRow.locator('.st')).toHaveText('OK');
			}
			if (c.kinds.includes('not_supervised')) await expect(card.locator('li[data-check="supervised"] code')).toContainText(['sudo serverdock status']);
			// No path and no Docker data root, in any state.
			const text = await card.innerText(); // the checks' own list (the ShieldDock page also holds its reset command, which has a path)
			expect(text).not.toMatch(/data root/i);
			expect(text).not.toMatch(/(^|\s)\/(var|srv|run|etc|home|tmp)\//);
			await expectNoAxeViolations(page, `ShieldDock, server checks: ${c.name}`);
		});
	}

	test('with services: the service entries come first, then the server checks', async ({ page, server, admin }) => {
		await mockServices(page, [serviceFixture({ project: 'shop', name: 'api', state: 'restarting', active_deploy: 1 })]);
		await mockExposure(page, []);
		await mockChecks(page, 'disk_problem', 'clock_unknown');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const section = page.getByRole('region', { name: 'Needs attention' });
		const items = section.getByTestId('needs-attention').locator('li');
		await expect(items.first()).toContainText('shop/api');
		await expect(attentionKind(page, 'check')).toContainText('Problem: Free disk space for ServerDock\'s data.');
		expect(await items.evaluateAll((l) => l.map((x) => x.getAttribute('data-kind')))).toEqual(['service', 'check']); // no ShieldDock entry: its answer is healthy
		await expect(section).not.toContainText('clock'); // the clock stays in Server checks on ShieldDock
		await expectNoAxeViolations(page, 'Overview, service entry and server checks');
	});

	test('a docs link that is not https is not drawn', async ({ page, server, admin }) => {
		const f = checksFixture('not_supervised');
		f.checks[0].docs = 'javascript:alert(1)';
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: f }) }));
		await mockServices(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const li = attentionKind(page, 'check');
		await expect(li).toContainText('ServerDock does not look supervised');
		await expect(li.getByRole('link', { name: /Read about/ })).toHaveCount(0);
	});

	test('text from the server is shown as text, never as HTML', async ({ page, server, admin }) => {
		const f = checksFixture('not_supervised');
		f.checks[0].title = '<img src=x onerror=alert(1)>';
		f.checks[0].detail = '<b>bold</b> sudo serverdock status';
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: f }) }));
		await mockServices(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(attentionKind(page, 'check')).toContainText('<img src=x onerror=alert(1)>');
		await page.goto(`${server.baseURL}/shield`);
		const li = page.getByTestId('checks-card').locator('li[data-check="supervised"]');
		await expect(li).toContainText('<img src=x onerror=alert(1)>');
		await expect(li).toContainText('<b>bold</b>');
		await expect(li.locator('img, b')).toHaveCount(0);
	});

	test('the checks could not be read: the Server checks card says so and the rest of the page stays', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockServices(page, []);
		await mockExposure(page, []);
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"could not read the server checks"}}' }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const card = page.getByTestId('checks-card');
		await expect(card).toContainText('Status unknown: could not read the server checks.');
		await expect(card.locator('li[data-check]')).toHaveCount(0);
		await page.goto(`${server.baseURL}/`);
		// An unreadable check is not an item of Needs attention: the card is for things to act on.
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toHaveCount(0);
		await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible(); // the rest of the page stays
		await expectNoAxeViolations(page, 'Overview, server checks failed');
		// Refresh says it too.
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Could not read the server checks.' })).toBeVisible();
	});

	test('Refresh counts the server checks with the services, and asks system.checks once', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'not_supervised', 'disk_warning');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(attentionKind(page, 'check')).toHaveCount(2);
		const reqs = countApiRequests(page);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 0 services, 2 items need attention.' })).toBeVisible();
		expect(reqs.seen.filter((p) => p.endsWith('/actions/system.checks')).length).toBe(1);
	});

	test('zero services with the clock unknown: the clock row says so and there is no Needs attention card', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'clock_unknown');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await homeLoaded(page); // loaded: only now does "no card" say something
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'Overview, no services, clock unknown');
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('checks-card').locator('li[data-check="clock"]')).toContainText('Unknown');
		await expectNoAxeViolations(page, 'ShieldDock, clock unknown');
	});

	test('Refresh says when the clock status is unknown, and that nothing needs attention', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'clock_unknown');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 0 services, nothing needs attention. The clock status is unknown.' })).toBeVisible();
	});

	test('the page asks system.checks once on load and sends nothing more while idle', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'ok');
		await signIn(page, server, admin);
		const reqs = countApiRequests(page);
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('checks-card')).toContainText('the clock is synchronised');
		await page.waitForLoadState('networkidle');
		expect(reqs.seen.filter((p) => p.endsWith('/actions/system.checks')).length).toBe(1);
		reqs.reset();
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info')), 'requests while idle').toEqual([]); // the 30 s idle test in services.spec.ts covers the longer window
	});

	test('the real server answers, shows a clock row, and its answer holds no path', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('checks-card').locator('li[data-check="clock"]')).toBeVisible();
		const out = await callAction<{ checks: { id: string; state: string; title: string; detail: string; docs: string }[] }>(page, server, 'system.checks');
		expect(out.checks.map((c) => c.id)).toEqual(['supervised', 'disk-data', 'clock']);
		const json = JSON.stringify(out);
		expect(json).not.toContain(server.dataDir);
		expect(json).not.toMatch(/data root/i);
		expect(json).not.toMatch(/"\/|\s\/[a-z]/);
		for (const c of out.checks) expect(c.docs).toBe(CHECKS_DOCS);
		await expectNoAxeViolations(page, 'ShieldDock, real server checks');
	});
});
