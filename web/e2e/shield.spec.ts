import { countApiRequests, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test, target, homeLoaded } from './fixtures';
import { attentionKind, mockAction, mockExposure, mockServices } from './seed';

// ShieldDock (plan 0015 P1-4): the Overview card and the ShieldDock page. The card's states are
// mocked; the allowlist flow runs against the real server, over loopback (which the list never
// blocks), so the test can put a list on trial, keep it and turn it off without locking itself out.
test.use({ storageState: { cookies: [], origins: [] } });

const DOCS = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md';
const check = (id: string, state: string, title: string, detail: string, source = 'service') => ({ id, state, title, detail, source, docs: `${DOCS}#${id}` });

const STATUS = {
	checks: [
		check('ssh-password', 'warning', 'SSH password sign-in', 'SSH accepts passwords, which can be guessed.'),
		check('updates', 'ok', 'System updates', 'No pending updates.'),
		check('open-ports', 'unknown', 'Open ports', 'Could not read the listening ports.'),
		{ ...check('firewall', 'ok', 'Firewall', 'ufw is active.', 'doctor'), checked_at: '2026-12-10T08:00:00Z' }
	],
	access: { enabled: true, entries: 2, pending: false, unreadable: false },
	alerts_delivered: true,
	app_protection: 'not_available',
	alerts: [{ source: 'sign_in_surge', key: '', title: 'Many failed sign-ins: 50 or more in 10 minutes.', opened_at: '2026-12-10T08:30:00Z', needs_action: true, handled: false }]
};

/** The panel's own layer at the top of the page: its state and the button that opens the list. */
const panelLayer = (page: import('@playwright/test').Page) => page.locator('li[data-layer="panel"]');

test.describe('ShieldDock', () => {
	test('ShieldDock page: every state is a word and a symbol, a doctor result says its source and a row that is wrong has its fix link; Projects lists the problems', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockAction(page, 'shield.status', STATUS);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const card = page.getByTestId('host-checks');
		await expect(card.getByRole('heading', { name: 'Server checks', level: 2 })).toBeVisible();
		await expect(card.locator('li[data-shield-check]')).toHaveCount(4);
		await expect(card.locator('li[data-shield-check="ssh-password"] .st')).toHaveText('Warning');
		await expect(card.locator('li[data-shield-check="ssh-password"] [data-icon="warn"]')).toHaveCount(1);
		await expect(card.locator('li[data-shield-check="open-ports"] .st')).toHaveText('Unknown');
		await expect(card.locator('li[data-shield-check="open-ports"] span[aria-hidden="true"]').first()).toHaveText('◌');
		await expect(card.locator('li[data-shield-check="firewall"]')).toContainText('From sudo serverdock doctor, 2026-12-10 08:00 UTC.');
		// What needs you comes first. Only a row that is not OK offers a fix; the guide for all of them is under the list.
		await expect(card.locator('li[data-shield-check] .st')).toHaveText(['Warning', 'Unknown', 'OK', 'OK']);
		await expect(card.locator('li[data-shield-check="updates"]').getByRole('link')).toHaveCount(0);
		const link = card.getByRole('link', { name: /^How to fix it ?: SSH password sign-in \(opens GitHub\)$/ });
		await expect(link).toHaveAttribute('href', `${DOCS}#ssh-password`);
		await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
		const all = card.getByRole('link', { name: 'What each check means (opens GitHub)' });
		await expect(all).toHaveAttribute('href', /shielddock\.md#host-checks$/);
		await expect(all).toHaveAttribute('rel', 'noopener noreferrer');
		await expect(page.getByTestId('access-state')).toBeVisible();
		await expectNoAxeViolations(page, 'ShieldDock, host checks');
		// The Overview has no ShieldDock card: a warning and the open alerts are Needs attention entries.
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByTestId('shield-card')).toHaveCount(0);
		const entries = attentionKind(page, 'shield');
		await expect(entries).toHaveCount(2);
		await expect(entries.first()).toContainText('Warning: SSH password sign-in.');
		await expect(entries.last()).toContainText('1 open ShieldDock alert.');
		await expect(entries.first().getByRole('link', { name: 'Open ShieldDock' })).toHaveAttribute('href', '/shield');
	});

	test('a failed ShieldDock read says unknown on the page, and adds no Needs attention entry', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockServices(page, []);
		await mockExposure(page, []);
		await page.route('**/api/v1/actions/shield.status', (r) => r.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'x' } }) }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await homeLoaded(page);
		await expect(attentionKind(page, 'shield')).toHaveCount(0);
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByText('Status unknown: could not load ShieldDock.')).toBeVisible();
	});

	test('allowlist: put on trial, keep, turn off, with step-up and no idle requests', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const calls = countApiRequests(page);
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByRole('heading', { name: 'ShieldDock', level: 1 })).toBeVisible();
		const access = page.getByTestId('panel-access');
		await expect(access.getByTestId('access-state')).toHaveText('Off: any address can reach the sign-in page.');
		await expect(access.getByTestId('your-address')).toContainText('You are on loopback (an SSH tunnel), which the list never blocks.');
		// The host checks have a row each, with a word.
		await expect(page.getByTestId('host-checks').locator('li[data-shield-check]')).toHaveCount(5);
		for (const st of await page.getByTestId('host-checks').locator('.st').allTextContents()) expect(['OK', 'Warning', 'Unknown']).toContain(st);
		await expectNoAxeViolations(page, 'ShieldDock, allowlist off');

		// No timer: nothing is asked while the page sits idle.
		calls.reset();
		await page.waitForTimeout(3000);
		expect(calls.seen).toEqual([]);

		await panelLayer(page).getByRole('button', { name: 'Set up an allowlist' }).click();
		const box = page.getByLabel('Allowed addresses');
		await expect(box).toBeFocused();
		await box.fill('');
		await access.getByRole('button', { name: /Put on trial/ }).click();
		await expect(page.getByRole('alert')).toContainText('Add at least one address.');
		await box.fill('198.51.100.0/24 office\n2001:db8::/48 home');
		await expectNoAxeViolations(page, 'ShieldDock, editing the list');
		await expireStepUp(server);
		await access.getByRole('button', { name: /Put on trial/ }).click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(step).toContainText('to change who can reach the panel');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Put on trial' }).click();
		// The deadline is said politely, and focus goes to the button that keeps the list.
		await expect(page.getByRole('status').filter({ hasText: 'The new list is on trial until' })).toBeVisible();
		const keep = access.getByRole('button', { name: 'Keep the new list' });
		await expect(keep).toBeFocused();
		await expect(access.getByTestId('trial')).toContainText('198.51.100.0/24 office');
		await expect(access.getByTestId('access-state')).toContainText('On trial: a new list is in force until');
		// The server has it pending, not active.
		const raw = server.query<{ value: string }>(`SELECT value FROM meta WHERE key = 'panel_access'`)[0].value;
		expect(JSON.parse(raw).pending).toHaveLength(2);
		await expectNoAxeViolations(page, 'ShieldDock, list on trial');

		await keep.click();
		await expect(page.getByRole('status').filter({ hasText: 'Kept. 2 address ranges may reach the panel.' })).toBeVisible();
		await expect(access.getByTestId('access-state')).toHaveText('On: 2 address ranges may reach the panel.');
		await expect(access).toContainText('2001:db8::/48'); // a table from 900 px up, a card list below
		await expectNoAxeViolations(page, 'ShieldDock, list kept');
		// Still reachable: loopback is never blocked.
		await page.reload();
		await expect(access.getByTestId('access-state')).toHaveText('On: 2 address ranges may reach the panel.');

		await access.getByRole('button', { name: 'Turn off', exact: true }).click();
		await expect(page.getByRole('status').filter({ hasText: 'The allowlist is off' })).toBeVisible();
		await expect(access.getByTestId('access-state')).toHaveText('Off: any address can reach the sign-in page.');
		expect(server.query(`SELECT 1 FROM meta WHERE key = 'panel_access'`)).toHaveLength(0);
		// Every change is in the audit log.
		const audited = server.query<{ action: string }>(`SELECT DISTINCT action FROM audit_log WHERE action LIKE 'access.%' AND phase = 'intent'`).map((r) => r.action);
		expect(audited.sort()).toEqual(['access.confirm', 'access.disable', 'access.set']);
	});

	test('webhooks and the allowlist: off by default, turned on and off with step-up, audited', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const access = page.getByTestId('panel-access');
		await access.locator('summary', { hasText: 'Webhooks:' }).click();
		await expect(access.getByTestId('hooks-strict')).toHaveText('Off');
		const toggle = access.getByTestId('hooks-toggle');
		await expect(toggle).toHaveText('Turn on for webhooks');
		await expect(toggle).toHaveAccessibleDescription(/Signed webhooks \(GitHub, generic\) are accepted from any address because their signature is checked\. You can require the list for them too\. It has no effect while the list is off\./);
		await expireStepUp(server);
		await toggle.click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(step).toContainText('to make webhooks pass the allowlist too');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Turn on' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'On: webhooks must also come from an address on the allowlist.' })).toBeVisible();
		await expect(access.getByTestId('hooks-strict')).toHaveText('On');
		await expect(toggle).toHaveText('Turn off for webhooks');
		await expect(toggle).toBeFocused(); // the same button, its words switched
		expect(server.query(`SELECT 1 FROM meta WHERE key = 'panel_access_hooks_strict'`).length).toBeGreaterThan(0);
		await expectNoAxeViolations(page, 'ShieldDock, webhooks must pass the allowlist');
		await toggle.click();
		await expect(page.getByRole('status').filter({ hasText: 'Off: signed webhooks are accepted from any address.' })).toBeVisible();
		await expect(access.getByTestId('hooks-strict')).toHaveText('Off');
		const audited = server.query<{ action: string }>(`SELECT action FROM audit_log WHERE action = 'access.set_hooks' AND phase = 'intent'`);
		expect(audited).toHaveLength(2);
	});

	test('state lines: every state is a glyph and a word, and no line says protection works when it does not', async ({ page, server, admin }) => {
		await mockAction(page, 'shield.status', { ...STATUS, access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts_delivered: false, alerts: [{ ...STATUS.alerts[0], needs_action: false, handled: true, source: 'protection_weakened', title: 'A channel was removed' }] });
		const list = { active: [], pending: [], unreadable: false, your_address: '', loopback: true, behind_cdn: false, allowed_now: true, allowed_pending: false, window_seconds: 300, max_entries: 50, hooks_strict: false };
		await mockAction(page, 'access.get', list);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const panel = panelLayer(page).locator('.now');
		await expect(panel).toHaveText(/Off: any address can open it/);
		await expect(panel.locator('[aria-hidden="true"]')).toHaveText('○');
		const apps = page.locator('li[data-layer="apps"] .now');
		await expect(apps).toHaveText(/Not available on this server yet/);
		await expect(apps.locator('[aria-hidden="true"]')).toHaveText('○');
		await expect(page.locator('li[data-layer="host"] .now')).toContainText('need');
		await expect(page.getByTestId('shield-state').locator('li[data-layer] .now svg, li[data-layer] .now [aria-hidden="true"]')).toHaveCount(3);
		await expect(page.getByRole('main').getByRole('listitem').filter({ hasText: /^.?\s*(Alerts show here only|Protection weakened)/ })).toHaveText([/Alerts show here only: no notification channel is set up\./, /Protection weakened: A channel was removed \(handled\)/]);
		const entry = { cidr: '198.51.100.0/24', label: 'office', created_at: '2026-12-10T08:00:00Z' };
		for (const [change, layer, card] of [
			[{ pending: [entry], deadline: '2026-12-10T14:05:00Z' }, /On trial until .*14:05/, 'On trial: a new list is in force until'],
			[{ unreadable: true }, /The list could not be read/, 'only an SSH tunnel reaches the panel']
		] as const) {
			await mockAction(page, 'access.get', { ...list, ...change });
			await page.getByRole('button', { name: 'Refresh' }).click();
			await expect(panel).toContainText(layer);
			await expect(page.getByTestId('panel-access')).toContainText(card);
		}
		await expectNoAxeViolations(page, 'ShieldDock, state lines');
	});

	test('allowlist warnings: shown before saving, focus on them, Save anyway needs "I understand" and sends ack_warnings', async ({ page, server, admin }) => {
		const warnings = [
			{ code: 'other_sessions_blocked', text: '2 other signed-in sessions come from addresses this list blocks.' },
			{ code: 'single_family', text: 'You came over IPv6 and the list has no IPv6 entry.' }
		];
		const sent: Record<string, unknown>[] = [];
		await mockAction(page, 'access.check', { weakens: false, reasons: [], warnings });
		await page.route('**/api/v1/actions/access.set', (r) => {
			const body = r.request().postDataJSON();
			sent.push(body);
			if (!body.ack_warnings) return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'needs_ack', message: 'this list has 2 warning(s)' } }) });
			return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { deadline: '2026-12-10T14:05:00Z', pending: [], window_seconds: 300 } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const access = page.getByTestId('panel-access');
		await panelLayer(page).getByRole('button', { name: 'Set up an allowlist' }).click();
		await page.getByLabel('Allowed addresses').fill('198.51.100.0/24 office');
		await access.getByRole('button', { name: /Put on trial/ }).click();
		const region = page.getByTestId('warnings');
		await expect(region.getByRole('heading', { name: /Nothing is saved yet/ })).toBeFocused();
		await expect(region.locator('li')).toHaveCount(2);
		expect(sent).toEqual([]); // the check came first; nothing was saved
		const save = access.getByRole('button', { name: 'Save anyway' });
		await expect(save).toHaveAttribute('aria-disabled', 'true');
		const box = await region.locator('label.chk').boundingBox();
		expect(box!.height).toBeGreaterThanOrEqual(target(page));
		await expectNoAxeViolations(page, 'ShieldDock, allowlist warnings');
		await save.click({ force: true }); // not acknowledged: refused with a message, nothing sent
		await expect(page.getByRole('alert')).toContainText('Tick "I understand"');
		expect(sent).toEqual([]);
		await region.getByLabel('I understand').check();
		await expect(save).not.toHaveAttribute('aria-disabled', 'true');
		await save.click();
		await expect(page.getByRole('status').filter({ hasText: 'The new list is on trial until' })).toBeVisible();
		expect(sent).toEqual([{ entries: [{ cidr: '198.51.100.0/24', label: 'office' }], ack_warnings: true }]);
	});

	test('allowlist warnings: a 409 needs_ack from the save saves nothing and the next Save shows the warnings; editing the list clears them', async ({ page, server, admin }) => {
		let checks = 0;
		await page.route('**/api/v1/actions/access.check', (r) => {
			checks++;
			const warnings = checks === 1 ? [] : [{ code: 'exact_address_only', text: 'You are on the list only through one address.' }];
			return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { weakens: false, reasons: [], warnings } }) });
		});
		await page.route('**/api/v1/actions/access.set', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'needs_ack', message: 'this list has 1 warning(s)' } }) }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const access = page.getByTestId('panel-access');
		await panelLayer(page).getByRole('button', { name: 'Set up an allowlist' }).click();
		await page.getByLabel('Allowed addresses').fill('198.51.100.7');
		await access.getByRole('button', { name: /Put on trial/ }).click();
		await expect(page.getByRole('alert')).toContainText('The warnings changed. Nothing was saved');
		await access.getByRole('button', { name: /Put on trial/ }).click();
		await expect(page.getByTestId('warnings').getByRole('heading', { name: /Nothing is saved yet/ })).toBeFocused();
		await expect(page.getByTestId('warnings')).toContainText('only through one address');
		await page.getByLabel('Allowed addresses').fill('198.51.100.0/24');
		await expect(page.getByTestId('warnings').locator('li')).toHaveCount(0);
	});

	test('allowlist: behind Cloudflare the page explains and offers no set-up; the reset command is shown', async ({ page, server, admin }) => {
		await mockAction(page, 'access.get', {
			active: [],
			pending: [],
			your_address: '104.16.1.1',
			allowed_now: true,
			allowed_pending: true,
			loopback: false,
			behind_cdn: true,
			unreadable: false,
			reset_command: 'sudo -u serverdock serverdock access reset --data /var/lib/serverdock',
			max_entries: 64,
			window_seconds: 300
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const access = page.getByTestId('panel-access');
		await expect(access.getByTestId('your-address')).toContainText("ServerDock sees Cloudflare's address, not yours");
		await expect(panelLayer(page).getByRole('button', { name: 'Set up an allowlist' })).toHaveCount(0);
		await expect(access.locator('summary', { hasText: 'Locked out? Reset the list from the server' })).toBeVisible();
		await expect(access.getByTestId('reset-command')).toHaveText('sudo -u serverdock serverdock access reset --data /var/lib/serverdock');
		await expectNoAxeViolations(page, 'ShieldDock, behind Cloudflare');
		const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
		expect(overflow).toBeLessThanOrEqual(0);
	});
});
