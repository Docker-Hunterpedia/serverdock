import { countApiRequests, expect, expectNoAxeViolations, signIn, callAction, test } from './fixtures';
import { CHECKS_DOCS, checksFixture, mockChecks, mockExposure, mockServices, serviceFixture, type CheckKind } from './seed';

// Plan 0009 step 12 (D16a, Revision 11): the server checks on the Overview. The answers
// are mocked for the states; the last test asks the real server. Every state has a word
// and a symbol, every item the exact docs link, and none shows a host path.
test.use({ storageState: { cookies: [], origins: [] } });

type Case = { name: string; kinds: CheckKind[]; word?: string; symbol?: string; title?: string; items: number; clockUnknown?: boolean };
const CASES: Case[] = [
	{ name: 'none failing', kinds: ['ok'], items: 0 },
	{ name: 'not supervised', kinds: ['not_supervised'], word: 'Warning', symbol: '▲', title: 'ServerDock does not look supervised', items: 1 },
	{ name: 'low disk, warning', kinds: ['disk_warning'], word: 'Warning', symbol: '▲', title: "Free disk space for ServerDock's data", items: 1 },
	{ name: 'low disk, problem', kinds: ['disk_problem'], word: 'Problem', symbol: '✕', title: "Free disk space for ServerDock's data", items: 1 },
	{ name: 'disk unreadable', kinds: ['disk_unknown'], word: 'Unknown', symbol: '◌', title: "Free disk space for ServerDock's data", items: 1 },
	{ name: 'clock unknown', kinds: ['clock_unknown'], items: 0, clockUnknown: true },
	{ name: 'not supervised and low disk', kinds: ['not_supervised', 'disk_problem', 'clock_unknown'], word: 'Warning', symbol: '▲', title: 'ServerDock does not look supervised', items: 2, clockUnknown: true }
];

test.describe('Overview server checks', () => {
	for (const c of CASES) {
		test(`${c.name}: a word, a symbol, the docs link, no axe violations`, async ({ page, server, admin }) => {
			// One healthy service, so the Needs attention section exists whatever the checks say.
			await mockServices(page, [serviceFixture({ project: 'shop', name: 'web', state: 'running', active_deploy: 1 })]);
			await mockExposure(page, []);
			await mockChecks(page, ...c.kinds);
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}/`);
			await expect(page.getByTestId('server-card')).toBeVisible();
			const list = page.getByTestId('server-attention');
			await expect(list.locator('li')).toHaveCount(c.items);
			const clockRow = page.getByTestId('server-card').locator('div', { has: page.locator('dt', { hasText: 'Clock' }) }).last();
			if (c.items === 0) {
				await expect(page.getByRole('heading', { name: 'Server checks', level: 3 })).toHaveCount(0);
			} else {
				await expect(page.getByRole('heading', { name: 'Server checks', level: 3 })).toBeVisible();
			}
			for (const li of await list.locator('li').all()) {
				// The word and the title are text; the symbol is decoration next to them.
				await expect(li.locator('strong')).toContainText(/^(Warning|Problem|Unknown): .+\.$/);
				await expect(li.locator('span[aria-hidden="true"]').first()).toHaveText(/^[▲✕◌]$/);
				const link = li.getByRole('link', { name: /Read about .* \(opens GitHub\)/ });
				await expect(link).toHaveAttribute('href', CHECKS_DOCS);
				await expect(link).toHaveAttribute('target', '_blank');
				await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
			}
			if (c.word) {
				const first = list.locator('li').first();
				await expect(first.locator('strong')).toContainText(`${c.word}: ${c.title}.`);
				await expect(first.locator('span[aria-hidden="true"]').first()).toHaveText(c.symbol!);
			}
			// The clock is never an item of Needs attention; it is a Server card row, with a symbol and a word.
			await expect(page.getByTestId('server-card').getByText('Clock', { exact: true })).toBeVisible();
			if (c.clockUnknown) {
				await expect(clockRow).toContainText('◌ Unknown. systemd-timesyncd does not report a synchronised clock.');
				await expect(clockRow.locator('code')).toHaveText('timedatectl');
				await expect(page.getByRole('region', { name: 'Needs attention' })).not.toContainText('Nothing needs attention');
				if (c.items === 0) await expect(page.getByRole('region', { name: 'Needs attention' })).toContainText('The clock status is unknown (see Server).');
			} else {
				await expect(clockRow).toContainText('● Synchronised (systemd-timesyncd)');
				if (c.items === 0) await expect(page.getByRole('region', { name: 'Needs attention' })).toContainText('Nothing needs attention.');
			}
			if (c.kinds.includes('not_supervised')) await expect(list.locator('code')).toContainText(['sudo serverdock status']);
			// No path and no Docker data root, in any state.
			const text = await page.locator('main').innerText();
			expect(text).not.toMatch(/data root/i);
			expect(text).not.toMatch(/(^|\s)\/(var|srv|run|etc|home|tmp)\//);
			await expectNoAxeViolations(page, `Overview, server checks: ${c.name}`);
		});
	}

	test('with services: the Server checks group sits after the service entries and before Domains', async ({ page, server, admin }) => {
		await mockServices(page, [serviceFixture({ project: 'shop', name: 'api', state: 'restarting', active_deploy: 1 })]);
		await mockExposure(page, []);
		await mockChecks(page, 'disk_problem', 'clock_unknown');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const section = page.getByRole('region', { name: 'Needs attention' });
		await expect(section.getByTestId('needs-attention')).toContainText('shop/api');
		await expect(section.getByTestId('server-attention')).toContainText('Problem: Free disk space for ServerDock\'s data.');
		await expect(section).not.toContainText('The clock status is unknown'); // something else needs attention
		await expectNoAxeViolations(page, 'Overview, service entry and server checks');
	});

	test('a docs link that is not https is not drawn', async ({ page, server, admin }) => {
		const f = checksFixture('not_supervised');
		f.checks[0].docs = 'javascript:alert(1)';
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: f }) }));
		await mockServices(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const li = page.getByTestId('server-attention').locator('li');
		await expect(li).toContainText('ServerDock does not look supervised');
		await expect(li.getByRole('link')).toHaveCount(0);
	});

	test('text from the server is shown as text, never as HTML', async ({ page, server, admin }) => {
		const f = checksFixture('not_supervised');
		f.checks[0].title = '<img src=x onerror=alert(1)>';
		f.checks[0].detail = '<b>bold</b> sudo serverdock status';
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: f }) }));
		await mockServices(page, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const li = page.getByTestId('server-attention').locator('li');
		await expect(li).toContainText('<img src=x onerror=alert(1)>');
		await expect(li).toContainText('<b>bold</b>');
		await expect(li.locator('img, b')).toHaveCount(0);
	});

	test('the checks could not be read: said in Needs attention with no services, never "Nothing needs attention"', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockServices(page, []);
		await mockExposure(page, []);
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"could not read the server checks"}}' }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const section = page.getByRole('region', { name: 'Needs attention' });
		await expect(section).toContainText('Status unknown: could not read the server checks.');
		await expect(section).not.toContainText('Nothing needs attention');
		await expect(page.getByRole('heading', { name: 'No services yet' })).toBeVisible(); // the rest of the page stays
		await expect(page.getByTestId('server-card')).toContainText('Clock◌ Unknown. The server checks could not be read. Use Refresh to ask again.');
		await expectNoAxeViolations(page, 'Overview, server checks failed');
		// Refresh says it too.
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Could not read the server checks.' })).toBeVisible();
	});

	test('with services and failed checks the line shows too', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockServices(page, [serviceFixture({ project: 'shop', name: 'api', state: 'running', active_deploy: 1 })]);
		await mockExposure(page, []);
		await page.route('**/api/v1/actions/system.checks', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: '{"error":{"code":"unavailable","message":"x"}}' }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const section = page.getByRole('region', { name: 'Needs attention' });
		await expect(section).toContainText('Status unknown: could not read the server checks.');
		await expect(section).not.toContainText('Nothing needs attention');
	});

	test('Refresh counts the server checks with the services, and asks system.checks once', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'not_supervised', 'disk_warning');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByTestId('server-attention').locator('li')).toHaveCount(2);
		const reqs = countApiRequests(page);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 0 services, 2 need attention.' })).toBeVisible();
		expect(reqs.seen.filter((p) => p.endsWith('/actions/system.checks')).length).toBe(1);
	});

	test('zero services with the clock unknown: Needs attention says so, never "Nothing needs attention"', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'clock_unknown');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const section = page.getByRole('region', { name: 'Needs attention' });
		await expect(section).toContainText('The clock status is unknown (see Server).');
		await expect(section).not.toContainText('Nothing needs attention');
		await expectNoAxeViolations(page, 'Overview, no services, clock unknown');
	});

	test('Refresh says when the clock status is unknown', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'clock_unknown');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated. 0 services, 0 need attention. The clock status is unknown.' })).toBeVisible();
	});

	test('the page asks system.checks once on load and sends nothing more while idle', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockChecks(page, 'ok');
		await signIn(page, server, admin);
		const reqs = countApiRequests(page);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByTestId('server-card')).toContainText('Synchronised');
		await page.waitForLoadState('networkidle');
		expect(reqs.seen.filter((p) => p.endsWith('/actions/system.checks')).length).toBe(1);
		reqs.reset();
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info')), 'requests while idle').toEqual([]); // the 30 s idle test in services.spec.ts covers the longer window
	});

	test('the real server answers, shows a clock row, and its answer holds no path', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByTestId('server-card').getByText('Clock', { exact: true })).toBeVisible();
		const out = await callAction<{ checks: { id: string; state: string; title: string; detail: string; docs: string }[] }>(page, server, 'system.checks');
		expect(out.checks.map((c) => c.id)).toEqual(['supervised', 'disk-data', 'clock']);
		const json = JSON.stringify(out);
		expect(json).not.toContain(server.dataDir);
		expect(json).not.toMatch(/data root/i);
		expect(json).not.toMatch(/"\/|\s\/[a-z]/);
		for (const c of out.checks) expect(c.docs).toBe(CHECKS_DOCS);
		await expectNoAxeViolations(page, 'Overview, real server checks');
	});
});
