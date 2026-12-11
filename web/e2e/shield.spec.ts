import { countApiRequests, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test } from './fixtures';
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
	alerts: [{ source: 'sign_in_surge', key: '', title: 'Many failed sign-ins: 50 or more in 10 minutes.', opened_at: '2026-12-10T08:30:00Z' }]
};

test.describe('ShieldDock', () => {
	test('ShieldDock page: every state is a word and a symbol, the source and the docs link are said; the Overview lists the problems', async ({ page, server, admin }) => {
		await mockServices(page, []);
		await mockExposure(page, []);
		await mockAction(page, 'shield.status', STATUS);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield`);
		const card = page.getByTestId('host-checks');
		await expect(card.getByRole('heading', { name: 'Host checks', level: 2 })).toBeVisible();
		await expect(card.locator('li[data-shield-check]')).toHaveCount(4);
		await expect(card.locator('li[data-shield-check="ssh-password"] .st')).toHaveText('Warning');
		await expect(card.locator('li[data-shield-check="ssh-password"] span[aria-hidden="true"]').first()).toHaveText('▲');
		await expect(card.locator('li[data-shield-check="open-ports"] .st')).toHaveText('Unknown');
		await expect(card.locator('li[data-shield-check="open-ports"] span[aria-hidden="true"]').first()).toHaveText('◌');
		await expect(card.locator('li[data-shield-check="firewall"]')).toContainText('From sudo serverdock doctor, 2026-12-10 08:00 UTC.');
		await expect(card.locator('li[data-shield-check="updates"]')).toContainText('Read by ServerDock just now.');
		const link = card.getByRole('link', { name: 'Read about ssh password sign-in (opens GitHub)' });
		await expect(link).toHaveAttribute('href', `${DOCS}#ssh-password`);
		await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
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
		await expect(page.getByRole('heading', { name: 'CPU', level: 3 })).toBeVisible();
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
		await expect(page.getByTestId('host-checks').locator('li[data-shield-check]')).toHaveCount(4);
		for (const st of await page.getByTestId('host-checks').locator('.st').allTextContents()) expect(['OK', 'Warning', 'Unknown']).toContain(st);
		await expectNoAxeViolations(page, 'ShieldDock, allowlist off');

		// No timer: nothing is asked while the page sits idle.
		calls.reset();
		await page.waitForTimeout(3000);
		expect(calls.seen).toEqual([]);

		await access.getByRole('button', { name: 'Set up an allowlist' }).click();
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
		await expect(page.getByRole('status').first()).toContainText('The new list is on trial until');
		const keep = access.getByRole('button', { name: 'Keep the new list' });
		await expect(keep).toBeFocused();
		await expect(access.getByTestId('trial')).toContainText('198.51.100.0/24 office');
		await expect(access.getByTestId('access-state')).toContainText('On trial: a new list is in force until');
		// The server has it pending, not active.
		const raw = server.query<{ value: string }>(`SELECT value FROM meta WHERE key = 'panel_access'`)[0].value;
		expect(JSON.parse(raw).pending).toHaveLength(2);
		await expectNoAxeViolations(page, 'ShieldDock, list on trial');

		await keep.click();
		await expect(page.getByRole('status').first()).toContainText('Kept. 2 address ranges may reach the panel.');
		await expect(access.getByTestId('access-state')).toHaveText('On: 2 address ranges may reach the panel.');
		await expect(access).toContainText('2001:db8::/48'); // a table from 900 px up, a card list below
		await expectNoAxeViolations(page, 'ShieldDock, list kept');
		// Still reachable: loopback is never blocked.
		await page.reload();
		await expect(access.getByTestId('access-state')).toHaveText('On: 2 address ranges may reach the panel.');

		await access.getByRole('button', { name: 'Turn off', exact: true }).click();
		await expect(page.getByRole('status').first()).toContainText('The allowlist is off');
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
		await expect(access.getByTestId('hooks-strict')).toHaveText('Off');
		const toggle = access.getByTestId('hooks-toggle');
		await expect(toggle).toHaveText('Turn on for webhooks');
		await expect(toggle).toHaveAccessibleDescription(/Signed webhooks \(GitHub, generic\) are accepted from any address because their signature is checked\. Turn this on to require the allowlist for them too\./);
		await expireStepUp(server);
		await toggle.click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await expect(step).toContainText('to make webhooks pass the allowlist too');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Turn on' }).click();
		await expect(page.getByRole('status').first()).toHaveText('On: webhooks must also come from an address on the allowlist.');
		await expect(access.getByTestId('hooks-strict')).toHaveText('On');
		await expect(toggle).toHaveText('Turn off for webhooks');
		await expect(toggle).toBeFocused(); // the same button, its words switched
		expect(server.query(`SELECT 1 FROM meta WHERE key = 'panel_access_hooks_strict'`).length).toBeGreaterThan(0);
		await expectNoAxeViolations(page, 'ShieldDock, webhooks must pass the allowlist');
		await toggle.click();
		await expect(page.getByRole('status').first()).toHaveText('Off: signed webhooks are accepted from any address.');
		await expect(access.getByTestId('hooks-strict')).toHaveText('Off');
		const audited = server.query<{ action: string }>(`SELECT action FROM audit_log WHERE action = 'access.set_hooks' AND phase = 'intent'`);
		expect(audited).toHaveLength(2);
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
		await expect(access.getByRole('button', { name: 'Set up an allowlist' })).toHaveCount(0);
		await expect(access.getByRole('heading', { name: 'Locked out? Reset the list from the server', level: 3 })).toBeVisible();
		await expect(access.getByTestId('reset-command')).toHaveText('sudo -u serverdock serverdock access reset --data /var/lib/serverdock');
		await expectNoAxeViolations(page, 'ShieldDock, behind Cloudflare');
		const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
		expect(overflow).toBeLessThanOrEqual(0);
	});
});
