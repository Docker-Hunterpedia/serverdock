import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockActionError } from './seed';

// Plan 0028 (M10a): Settings > Servers. The test server runs without --agent-listen, so the real answer is "off";
// the other states are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const later = new Date(Date.now() + 3600_000).toISOString();
const year = new Date(Date.now() + 360 * 86400_000).toISOString();

const list = {
	enabled: true,
	servers: [
		{ name: 'web-2', state: 'enrolled', cert_not_after: year, enrolled_at: '2026-12-13T10:00:00Z', enrolled_from: '203.0.113.7', connected: true, connected_since: '2026-12-13T10:01:00Z', agent_version: '0.2.0', created_at: '2026-12-13T09:00:00Z' },
		{ name: 'db-1', state: 'pending', token_expires_at: later, connected: false, created_at: '2026-12-13T09:30:00Z' }
	]
};

test.describe('Settings > Servers', () => {
	test('remote servers off: the page says how to turn them on, and Add is disabled', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/servers`);
		await expect(page.getByRole('heading', { name: 'Servers', level: 1 })).toBeVisible();
		await expect(page.getByTestId('servers-off')).toContainText('--agent-listen');
		const add = page.getByRole('button', { name: 'Add server…' });
		await expect(add).toHaveAttribute('aria-disabled', 'true');
		await expect(add).toHaveAccessibleDescription(/does not accept other servers/);
		await add.click({ force: true }); // aria-disabled: Playwright would wait for it to be enabled
		await expect(page.getByRole('status').filter({ hasText: 'Remote servers are turned off' })).toBeVisible();
		await expect(page.getByRole('dialog')).toHaveCount(0);
		await expectNoAxeViolations(page, 'Servers, off');
	});

	test('a list, then Add shows the command once and closing clears it', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await mockAction(page, 'servers.add', {
			name: 'cache-1',
			token: 'sde_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
			expires_at: later,
			ca_fingerprint: 'sha256:' + 'ab'.repeat(32),
			command: "umask 077\nT=$(mktemp) && cat > \"$T\" <<'EOF'\nsde_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\nEOF\nserverdock agent enroll …",
			reenroll: false
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/servers`);
		const table = page.getByTestId('servers');
		await expect(table).toContainText('Connected');
		await expect(table).toContainText('Waiting to enroll');
		await expectNoAxeViolations(page, 'Servers, list');

		await page.getByRole('button', { name: 'Add server…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add server' });
		await dlg.getByLabel('Name').fill('local');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		await expect(page.locator('#server-name-error')).toContainText('this server’s own name');
		await dlg.getByLabel('Name').fill('cache-1');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		const shown = page.getByRole('dialog', { name: 'Enroll cache-1' });
		await expect(shown.getByRole('heading', { name: 'Run this on cache-1' })).toBeFocused();
		await expect(shown.locator('pre')).toContainText('serverdock agent enroll');
		await expectNoAxeViolations(page, 'Servers, token shown');
		// Escape does not throw the one-time command away; it says how to close.
		await page.keyboard.press('Escape');
		await expect(shown).toBeVisible();
		await expect(shown.getByRole('status')).toContainText('shown only once');
		await shown.getByRole('button', { name: 'I have copied it' }).click();
		await expect(page.getByText('sde_AAAA')).toHaveCount(0);
	});

	test('an enrolled name without Re-enroll is refused and points at the checkbox', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await mockActionError(page, 'servers.add', 409, 'conflict', 'servers.add: web-2 is enrolled: set reenroll to issue a token that replaces its certificate');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/servers`);
		await page.getByRole('button', { name: 'Add server…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add server' });
		await dlg.getByLabel('Name').fill('web-2');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		await expect(dlg.getByRole('alert')).toContainText('already enrolled');
		await dlg.getByRole('alert').getByRole('link', { name: 'Re-enroll' }).click();
		await expect(dlg.getByLabel('Re-enroll')).toBeFocused();
	});

	test('revoke asks first and reports what happened', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await mockAction(page, 'servers.revoke', { name: 'web-2', disconnected: true });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/servers`);
		await page.getByRole('button', { name: 'Revoke web-2' }).click();
		const confirm = page.getByRole('dialog', { name: 'Revoke web-2?' });
		await confirm.getByRole('button', { name: 'Revoke web-2' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Revoked web-2. Its connection was closed.' })).toBeVisible();
	});
});
