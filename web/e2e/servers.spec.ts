import { countApiRequests, expect, expectNoAxeViolations, signIn, tab, test } from './fixtures';
import { mockAction, mockActionError, serviceFixture } from './seed';

// Plans 0028 (M10a) and 0031 (M10b, D12): the Servers page and a server's page. The test server runs without --agent-listen,
// so the real answer is "off"; every other state is mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const later = new Date(Date.now() + 3600_000).toISOString();
const year = new Date(Date.now() + 360 * 86400_000).toISOString();
const soon = new Date(Date.now() + 10 * 86400_000).toISOString();
const SEEN = '2026-12-13T10:05:00Z';

const local = { name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 2, services: 3, hub_version: '0.3.0', created_at: '2026-12-01T00:00:00Z' };
const remote = (over: Record<string, unknown>) => ({
	kind: 'remote',
	state: 'enrolled',
	status: 'connected',
	connected: true,
	connected_since: '2026-12-13T10:01:00Z',
	projects: 1,
	services: 2,
	agent_version: '0.3.0',
	hub_version: '0.3.0',
	cert_not_after: year,
	enrolled_at: '2026-12-13T10:00:00Z',
	enrolled_from: '203.0.113.7',
	last_seen_at: SEEN,
	created_at: '2026-12-13T09:00:00Z',
	...over
});

const list = {
	enabled: true,
	servers: [
		local,
		remote({ name: 'web-2' }),
		remote({ name: 'busy-1', status: 'syncing' }),
		remote({ name: 'gone-1', status: 'offline', connected: false, connected_since: undefined }),
		remote({ name: 'db-1', state: 'pending', status: 'pending', connected: false, token_expires_at: later, agent_version: undefined, cert_not_after: undefined, last_seen_at: undefined }),
		remote({ name: 'old-1', state: 'revoked', status: 'revoked', connected: false }),
		remote({ name: 'low-1', status: 'too_old', agent_version: '0.1.0', cert_not_after: soon, attention: 'the agent needs an upgrade (it can only send logs)' }),
		remote({ name: 'moved-1', status: 'instance_changed', attention: 'moved-1’s Docker identity changed.' }),
		remote({ name: 'fail-1', status: 'sync_failed', attention: 'asking the server for its facts: timed out' })
	]
};

const detail = (over: Record<string, unknown> = {}) => ({
	...remote({ name: 'web-2' }),
	docker_version: '27.3.1',
	docker_root_free_bytes: 12_400_000_000,
	clock_offset_s: 0.4,
	instance_id: 'inst-1234',
	app_subnet: '10.233.4.0/24',
	proxy_state: 'saved',
	caps: ['deploy', 'proxy'],
	apps: [{ service: 'shop/api' }, { service: 'shop/worker' }],
	...over
});

const remoteServices = [serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'connected' }), serviceFixture({ project: 'shop', name: 'worker', server: 'web-2', server_status: 'connected', state: 'exited' }), serviceFixture({ project: 'blog', name: 'web', server: 'local' })];

test.describe('Servers', () => {
	test('remote servers off: the page says how to turn them on, and Add is disabled', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		await expect(page.getByRole('heading', { name: 'Servers', level: 1 })).toBeVisible();
		await expect(page.getByText('Where your apps run')).toBeVisible();
		await expect(page.getByTestId('servers-off')).toContainText('--agent-listen');
		await expect(page.locator('[data-row="local"]:visible')).toContainText('Connected');
		const add = page.getByRole('button', { name: 'Add server…' });
		await expect(add).toHaveAttribute('aria-disabled', 'true');
		await expect(add).toHaveAccessibleDescription(/does not accept other servers/);
		await add.click({ force: true }); // aria-disabled: Playwright would wait for it to be enabled
		await expect(page.getByRole('status').filter({ hasText: 'Remote servers are turned off' })).toBeVisible();
		await expect(page.getByRole('dialog')).toHaveCount(0);
		await expectNoAxeViolations(page, 'Servers, off');
	});

	test('every status is a word with its icon, this server is the first row, and nothing polls', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		const rows = page.locator('[data-row]:visible');
		await expect(rows).toHaveCount(9);
		await expect(rows.first()).toHaveAttribute('data-row', 'local');
		await expect(rows.first()).toContainText('This server');
		const expected: Record<string, string> = {
			'web-2': 'Connected',
			'busy-1': 'Checking',
			'gone-1': 'Offline',
			'db-1': 'Waiting to enroll',
			'old-1': 'Revoked',
			'low-1': 'Agent too old',
			'moved-1': 'Docker identity changed',
			'fail-1': 'Check failed'
		};
		for (const [n, word] of Object.entries(expected)) await expect(page.locator(`[data-row="${n}"]:visible`)).toContainText(word);
		await expect(page.locator('[data-row="low-1"]:visible')).toContainText('upgrade');
		await expect(page.locator('[data-row="low-1"]:visible')).toContainText('Expires in');
		await expect(page.locator('[data-row="gone-1"]:visible')).toContainText('2026-12-13 10:05 UTC');
		await expect(page.locator('[data-row="db-1"]:visible')).toContainText('Never');
		// the icons are decoration: every one is hidden from the accessibility tree
		expect(await page.locator('[data-testid="servers"] svg.status-icon:not([aria-hidden="true"])').count()).toBe(0);
		await expect(page.getByTestId('servers-empty')).toHaveCount(0);
		await expectNoAxeViolations(page, 'Servers, every status');
		const reqs = countApiRequests(page);
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
	});

	test('only this server: the empty state says how to add one', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', { enabled: true, servers: [local] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		await expect(page.getByTestId('servers-empty')).toContainText('Only this server so far');
		await expect(page.getByRole('link', { name: 'Read the guide (opens GitHub)' })).toBeVisible();
	});

	test('Add shows the command once and closing clears it', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await mockAction(page, 'registries.list', { registries: [] });
		await mockAction(page, 'servers.add', {
			name: 'cache-1',
			token: 'sde_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
			expires_at: later,
			ca_fingerprint: 'sha256:' + 'ab'.repeat(32),
			command: "umask 077\nT=$(mktemp) && cat > \"$T\" <<'EOF'\nsde_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA\nEOF\nserverdock agent enroll …",
			reenroll: false,
			server_url: 'wss://hub.example:7443/agent/connect'
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		await page.getByRole('button', { name: 'Add server…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add server' });
		await dlg.getByLabel('Name').fill('local');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		await expect(page.locator('#server-name-error')).toContainText('this server’s own name');
		await dlg.getByLabel('Name').fill('cache-1');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		const shown = page.getByRole('dialog', { name: 'Enroll cache-1' });
		await expect(shown.getByRole('heading', { name: 'Run this on cache-1' })).toBeFocused();
		// SSH first: a command for a Linux machine with serverdock, the token in a 0600 file, never on the command line.
		await expect(shown.getByRole('radio', { name: 'Over SSH' })).toBeChecked();
		await expect(shown.locator('pre')).toContainText('serverdock servers install --ssh USER@HOST');
		await expect(shown.locator('pre')).toContainText("--server 'wss://hub.example:7443/agent/connect'");
		await expect(shown.locator('pre')).not.toContainText('--proxy');
		// The placeholders are named in the hint (A5), and the command can be read as plain words (no "hub").
		await expect(shown).toContainText('USER@HOST');
		await expect(shown).toContainText('SHA256:...');
		await expect(shown.locator('p.hint').first()).not.toContainText(/\bhub\b/i); // the command itself holds the mock's address
		const edgeBox = shown.getByRole('checkbox', { name: 'It serves domains (an edge server)' });
		await expect(edgeBox).toHaveAttribute('aria-controls', 'enroll-cmd');
		await edgeBox.check();
		await expect(shown.locator('pre')).toContainText('--proxy');
		await expect(shown.getByRole('status')).toContainText('The command now includes --proxy.');
		await shown.getByRole('checkbox', { name: 'Show everything Docker holds there' }).check();
		await expect(shown.locator('pre')).toContainText('--proxy --docker-page=view');
		await expect(shown.getByRole('status')).toContainText('The command now includes --docker-page=view.');
		await expectNoAxeViolations(page, 'Servers, SSH command shown');
		await shown.getByRole('radio', { name: 'On the server itself' }).check();
		await expect(shown.locator('pre')).toContainText('serverdock agent enroll');
		await expect(shown).toContainText('start the agent with --proxy as well');
		await expectNoAxeViolations(page, 'Servers, token shown');
		// Escape does not throw the one-time command away; it says how to close.
		await page.keyboard.press('Escape');
		await expect(shown).toBeVisible();
		await expect(shown.getByRole('status')).toContainText('shown only once');
		await shown.getByRole('button', { name: 'I have copied it' }).click();
		await expect(page.getByText('sde_AAAA')).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'Add server…' })).toBeFocused();
	});

	test('an enrolled name without Re-enroll is refused and points at the checkbox', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await mockAction(page, 'registries.list', { registries: [] });
		await mockActionError(page, 'servers.add', 409, 'conflict', 'servers.add: web-2 is enrolled: set reenroll to issue a token that replaces its certificate');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		await page.getByRole('button', { name: 'Add server…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add server' });
		await dlg.getByLabel('Name').fill('web-2');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		await expect(dlg.getByRole('alert')).toContainText('already enrolled');
		await dlg.getByRole('alert').getByRole('link', { name: 'Re-enroll' }).click();
		await expect(dlg.getByLabel('Re-enroll')).toBeFocused();
	});

	test('the server page: facts, unknown values with their reason, and what needs attention', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail({ status: 'offline', connected: false, connected_since: undefined, clock_offset_s: null, docker_root_free_bytes: undefined, cert_not_after: soon }));
		await mockAction(page, 'services.list', { services: remoteServices });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await expect(page.getByRole('heading', { name: /^web-2/, level: 1 })).toBeVisible();
		const status = page.getByTestId('server-status');
		await expect(status).toContainText('Offline');
		await expect(status).toContainText('27.3.1');
		await expect(status).toContainText('Unknown: not read from it yet'); // free disk
		await expect(status).toContainText('Unknown: measured at each check while it is connected'); // clock
		await expect(status.getByTestId('cert-note')).toContainText('renews when the server is connected'); // the certificate ends in 10 days; it is offline
		await expect(status).toContainText('10.233.4.0/24');
		await expect(page.getByTestId('server-attention')).toContainText('web-2 is not connected: last seen 2026-12-13 10:05 UTC');
		await expect(page.getByTestId('server-attention')).toContainText('use Check now');
		const apps = page.getByTestId('server-apps');
		await expect(apps).toContainText('1 project, 2 services');
		await expect(apps.locator('[data-row="shop/worker"]:visible')).toContainText('Exited');
		await expect(apps.getByText('blog/web')).toHaveCount(0); // a service on this server only
		await expect(page.getByRole('status').filter({ hasText: 'web-2: Offline.' })).toBeVisible();
		await expectNoAxeViolations(page, 'Server page, offline');
	});

	test('Check now says what it found: synced, needs attention, or refused', async ({ page, server, admin }) => {
		let get = detail({ status: 'offline', connected: false });
		await page.route('**/api/v1/actions/servers.get', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: get }) }));
		await mockAction(page, 'services.list', { services: remoteServices });
		const answers: unknown[] = [
			{ status: 409, body: { error: { code: 'conflict', message: 'servers.sync: web-2 is offline' } } },
			{ status: 200, body: { audit: 'not_audited', data: { name: 'web-2', applied: false, synced: false, reason: 'the routes could not be applied; nothing was removed or started' } } },
			{ status: 200, body: { audit: 'not_audited', data: { name: 'web-2', applied: true, synced: true } } }
		];
		await page.route('**/api/v1/actions/servers.sync', (r) => {
			const a = answers.shift() as { status: number; body: unknown };
			if (a.status === 200) get = detail();
			return r.fulfill({ status: a.status, contentType: 'application/json', body: JSON.stringify(a.body) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		const check = page.getByRole('button', { name: 'Check now' });
		await expect(check).not.toHaveAttribute('aria-disabled', 'true');
		await check.focus();
		await page.keyboard.press('Enter'); // the keyboard path
		await expect(page.getByRole('alert').filter({ hasText: 'web-2 was not checked' })).toContainText('web-2 is offline');
		await check.click();
		const live = page.getByRole('status').filter({ hasText: 'Checked web-2' });
		await expect(live).toContainText('but it needs attention: the routes could not be applied');
		await expect(live).toContainText('Its routes were not applied.');
		await expect(live).not.toContainText('nothing needs attention');
		await check.click();
		await expect(page.getByRole('status').filter({ hasText: 'Checked web-2' })).toContainText('connected, its routes are applied and nothing needs attention');
		await expect(page.getByTestId('server-attention')).toHaveCount(0);
		await expect(page.getByTestId('server-status')).toContainText('Connected');
		await expect(check).toHaveText('Check now'); // the label never changes while it runs
	});

	test('Re-enroll names the registries it will clear', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail());
		await mockAction(page, 'services.list', { services: remoteServices });
		await mockAction(page, 'registries.list', {
			registries: [
				{ host: 'ghcr.io', has_secret: true, allow_private: false, servers: ['web-2', 'other'], updated_at: SEEN, username: 'u' },
				{ host: 'reg.example.com', has_secret: true, allow_private: false, servers: ['WEB-2'], updated_at: SEEN, username: 'u' },
				{ host: 'quay.io', has_secret: false, allow_private: false, servers: ['other'], updated_at: SEEN }
			]
		});
		await mockAction(page, 'servers.add', { name: 'web-2', token: 'sde_X', expires_at: later, ca_fingerprint: 'sha256:' + 'cd'.repeat(32), command: 'serverdock agent enroll …', reenroll: true });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		const open = page.getByRole('button', { name: 'Re-enroll web-2' });
		await open.click();
		const dlg = page.getByRole('dialog', { name: 'Re-enroll web-2' });
		await expect(dlg.getByLabel('Re-enroll')).toBeChecked();
		const clears = dlg.getByTestId('reenroll-clears');
		await expect(clears).toContainText('ghcr.io, reg.example.com');
		// said once through the dialog's status region when the registries loaded with the box ticked
		await expect(dlg.getByRole('status')).toContainText('It also stops using the credentials of these registries');
		await expect(clears).not.toContainText('quay.io');
		await expect(dlg.getByLabel('Re-enroll')).toHaveAccessibleDescription(/ghcr\.io/);
		// The dialog's button bar is sticky on a phone: a control it half covers is "partially obscured", and whether the box is
		// depends on the system font, so the audit runs with the box in the middle.
		await dlg.getByLabel('Re-enroll').evaluate((e) => e.scrollIntoView({ block: 'center' }));
		await expectNoAxeViolations(page, 'Re-enroll dialog');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		await expect(page.getByRole('dialog', { name: 'Enroll web-2' })).toContainText('replaces the server’s current certificate');
		await page.getByRole('button', { name: 'I have copied it' }).click();
		await expect(open).toBeFocused(); // focus returns to the trigger
		// a name no registry lists clears none
		await open.click();
		await page.getByRole('dialog', { name: 'Re-enroll web-2' }).getByLabel('Name').fill('nobody');
		await expect(page.getByTestId('reenroll-clears')).toContainText('No registry lists this server, so none is cleared.');
	});

	test('Re-enroll still warns when the registries cannot be read', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockAction(page, 'servers.get', detail());
		await mockAction(page, 'services.list', { services: remoteServices });
		await mockActionError(page, 'registries.list', 500, 'internal', 'boom');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await page.getByRole('button', { name: 'Re-enroll web-2' }).click();
		await expect(page.getByTestId('reenroll-clears')).toContainText('Could not read the registries');
	});

	test('Remove is offered for a revoked server only, wants its name, and names what went with it', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail());
		await mockAction(page, 'services.list', { services: [] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await expect(page.getByRole('button', { name: 'Revoke web-2' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Remove web-2' })).toHaveCount(0);

		await mockAction(page, 'servers.get', detail({ state: 'revoked', status: 'revoked', connected: false, apps: [] }));
		let calls = 0;
		await page.route('**/api/v1/actions/servers.remove', (r) => {
			// The first call has no fresh code.
			if (++calls === 1) return r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'fresh two-factor confirmation required' } }) });
			expect(r.request().headers()['sd-confirm']).toBe('web-2');
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { name: 'web-2', lost_tunnels: ['sd-old (cf-1)'] } }) });
		});
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: {} }) }));
		await page.reload();
		const open = page.getByRole('button', { name: 'Remove web-2' });
		await open.click();
		const dialog = page.getByRole('dialog', { name: 'Remove web-2?' });
		await expect(dialog).toContainText('Its containers, volumes and certificate keys stay on it.');
		await expectNoAxeViolations(page);
		await page.keyboard.press('Escape');
		await expect(open).toBeFocused();
		await expect(page.getByRole('status').filter({ hasText: 'web-2 was not removed.' })).toHaveCount(1);
		expect(calls).toBe(0);
		await open.click();
		await dialog.getByLabel('Type web-2 to confirm').fill('web-2');
		await dialog.getByRole('button', { name: 'Remove web-2' }).click();
		const code = page.getByRole('dialog').filter({ has: page.getByLabel(/code/i) });
		await code.getByLabel(/code/i).fill('123456');
		await code.getByRole('button', { name: 'Remove web-2' }).click();
		await expect(page.getByRole('heading', { level: 1, name: 'web-2 was removed' })).toBeVisible();
		await expect(page.getByText('sd-old (cf-1)')).toBeVisible();
		await expect(page.getByText('They may still exist at Cloudflare')).toBeVisible();
		await expectNoAxeViolations(page);
	});

	test('A late answer to a removal leaves the next server\'s page alone', async ({ page, server, admin }) => {
		await page.route('**/api/v1/actions/servers.get', (r) => {
			const name = (r.request().postDataJSON() as { name: string }).name;
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: detail({ name, state: 'revoked', status: 'revoked', connected: false, apps: [] }) }) });
		});
		await mockAction(page, 'services.list', { services: [] });
		let answer = () => {};
		const held = new Promise<void>((done) => (answer = done));
		await page.route('**/api/v1/actions/servers.remove', async (r) => {
			await held;
			await r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { name: 'web-2' } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-3`);
		await expect(page.getByRole('heading', { level: 1, name: 'web-3' })).toBeVisible();
		// A navigation inside the app, so that Back keeps the page's component.
		await page.evaluate(() => {
			const a = document.createElement('a');
			a.href = '/servers/web-2';
			document.body.append(a);
			a.click();
		});
		await page.getByRole('button', { name: 'Remove web-2' }).click();
		const dialog = page.getByRole('dialog', { name: 'Remove web-2?' });
		await dialog.getByLabel('Type web-2 to confirm').fill('web-2');
		await dialog.getByRole('button', { name: 'Remove web-2' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Removing web-2…' })).toHaveCount(1);
		await page.goBack();
		await expect(page.getByRole('heading', { level: 1, name: 'web-3' })).toBeVisible();
		const done = page.waitForResponse('**/api/v1/actions/servers.remove');
		answer();
		await done;
		await expect(page.getByRole('button', { name: 'Remove web-3' })).toBeEnabled();
		await expect(page.getByRole('heading', { level: 1, name: 'web-2 was removed' })).toHaveCount(0);
	});

	test('A refused removal says what is in the way', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail({ state: 'revoked', status: 'revoked', connected: false, apps: [] }));
		await mockAction(page, 'services.list', { services: [] });
		await mockActionError(page, 'servers.remove', 409, 'conflict', 'servers.remove: web-2 cannot be removed yet. Projects: shop (move or delete them).');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await page.getByRole('button', { name: 'Remove web-2' }).click();
		const dialog = page.getByRole('dialog', { name: 'Remove web-2?' });
		await dialog.getByLabel('Type web-2 to confirm').fill('web-2');
		await dialog.getByRole('button', { name: 'Remove web-2' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'web-2 was not removed' })).toContainText('Projects: shop (move or delete them)');
	});

	test('Revoke names the projects on the server and reports what happened', async ({ page, server, admin }) => {
		let revoked = false;
		await page.route('**/api/v1/actions/servers.get', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: revoked ? detail({ state: 'revoked', status: 'revoked', connected: false }) : detail() }) }));
		await mockAction(page, 'services.list', { services: remoteServices });
		await page.route('**/api/v1/actions/servers.revoke', (r) => {
			revoked = true;
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { name: 'web-2', disconnected: true } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await page.getByRole('button', { name: 'Revoke web-2' }).click();
		const confirm = page.getByRole('dialog', { name: 'Revoke web-2?' });
		await expect(confirm).toContainText('revoke the certificate at your own authority');
		await expect(confirm).toContainText('1 project with 2 services run on it. They keep running there, unmanaged');
		await confirm.getByRole('button', { name: 'Revoke web-2' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Revoked web-2. Its connection was closed.' })).toBeVisible();
		await expect(page.getByTestId('server-status')).toContainText('Revoked');
		await expect(page.getByRole('button', { name: 'Revoke web-2' })).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'New token for web-2' })).toBeVisible();
	});

	test('an unknown server says so, and this server has a page', async ({ page, server, admin }) => {
		await mockAction(page, 'services.list', { services: remoteServices });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/nope`);
		await expect(page.getByRole('heading', { name: 'Server not found', level: 1 })).toBeVisible();
		await page.goto(`${server.baseURL}/servers/local`);
		await expect(page.getByRole('heading', { name: /^This server/, level: 1 })).toBeVisible();
		await expect(page.getByTestId('server-status')).toContainText('Connected');
		await expect(page.getByRole('button', { name: 'Revoke' })).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'Check now' })).toHaveCount(0);
	});

	test('/settings/servers redirects before showing anything; from inside the panel focus lands on the new heading', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		// opened directly (a first load): no "moved" page is ever shown
		await page.goto(`${server.baseURL}/settings/servers`);
		await expect(page).toHaveURL(`${server.baseURL}/servers`);
		await expect(page.getByRole('heading', { name: 'Servers', level: 1 })).toBeVisible();
		await expect(page.getByText('Servers moved')).toHaveCount(0);
		// an old link inside the panel: a route change, so focus goes to the new h1, and Back skips the old address.
		// Settings is reached in the app, not by a fresh page load, which in WebKit cuts off code the router is
		// still preloading and reports "Importing a module script failed".
		await page.evaluate(() => {
			const a = document.createElement('a');
			a.href = '/settings';
			document.body.append(a);
			a.click();
		});
		await expect(page).toHaveURL(`${server.baseURL}/settings`);
		await expect(page.getByRole('heading', { name: 'Settings', level: 1 })).toBeVisible();
		await page.evaluate(() => {
			const a = document.createElement('a');
			a.href = '/settings/servers';
			document.body.append(a);
			a.click();
		});
		await expect(page).toHaveURL(`${server.baseURL}/servers`);
		await expect(page.getByRole('heading', { name: 'Servers', level: 1 })).toBeFocused();
		await page.goBack();
		await expect(page).toHaveURL(`${server.baseURL}/settings`);
		// let the Settings route finish loading, so the test does not end while its chunks are still in flight
		await expect(page.getByRole('heading', { name: 'Settings', level: 1 })).toBeVisible();
	});

	test('the sidebar link and the Settings card go to /servers', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings`);
		await expect(page.getByRole('link', { name: /^Servers/ }).first()).toHaveAttribute('href', '/servers');
	});

	test('the page can be used with the keyboard alone', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		const link = page.locator('[data-row="web-2"]:visible').getByRole('link', { name: 'web-2' });
		await link.focus();
		await tab(page); // moves on without a trap
		await link.focus();
		await page.keyboard.press('Enter');
		await expect(page).toHaveURL(/\/servers\/web-2$/);
	});

	test('Upgrade agent: the outage is named, the hub sends only the call, and the upgrading state is honest', async ({ page, server, admin }) => {
		let upgraded = false;
		let asked = 0;
		await page.route('**/api/v1/actions/servers.get', (r) =>
			r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: upgraded ? detail({ status: 'upgrading', connected: false, upgrading_until: later, caps: ['deploy/1', 'proxy/1', 'upgrade/1'], agent_version: '0.2.0', hub_version: '0.3.0' }) : detail({ caps: ['deploy/1', 'proxy/1', 'upgrade/1'], agent_version: '0.2.0', hub_version: '0.3.0', last_upgrade: { from: '0.1.0', to: '0.2.0', phase: 'rolled_back', reason: 'the new program failed to start 3 times', at: '2026-12-12T10:00:00Z' }, attention: 'the last agent upgrade to 0.2.0 was rolled back: the new program failed to start 3 times' }) }) })
		);
		await page.route('**/api/v1/actions/servers.upgrade_agent', (r) => {
			asked++;
			upgraded = true;
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'audited', data: { name: 'web-2', from: '0.2.0', to: '0.3.0', upgrading_until: later, accepted: true } }) });
		});
		await mockAction(page, 'services.list', { services: remoteServices });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await expect(page.getByRole('heading', { name: 'web-2', level: 1 })).toBeVisible();
		const st = page.getByTestId('server-status');
		await expect(st).toContainText('Role');
		await expect(st).toContainText('Edge server: serves its own domains');
		await expect(st).toContainText('Last upgrade');
		await expect(st).toContainText('put back to the old version');
		await expect(st).not.toContainText(/\bhub\b/i);
		await expect(page.getByTestId('server-attention')).toContainText('was rolled back');
		await expectNoAxeViolations(page, 'Server, last upgrade');
		await page.getByRole('button', { name: 'Upgrade agent on web-2' }).click();
		const dlg = page.getByRole('alertdialog').or(page.getByRole('dialog')).filter({ hasText: 'Upgrade the agent on web-2?' });
		await expect(dlg).toContainText('its sites are unreachable for those seconds');
		await expect(dlg).toContainText('Deploys and changes on web-2 wait while the agent downloads');
		await expect(dlg).toContainText('unless the old version is below the security floor');
		await expect(dlg).not.toContainText(/\bhub\b/i);
		await expectNoAxeViolations(page, 'Server, upgrade dialog');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		expect(asked).toBe(0);
		await expect(page.getByRole('status').filter({ hasText: 'was not upgraded' })).toBeVisible();
		await page.getByRole('button', { name: 'Upgrade agent on web-2' }).click();
		await dlg.getByRole('button', { name: 'Upgrade web-2' }).click();
		const done = page.getByRole('status').filter({ hasText: 'Upgrade accepted: 0.2.0 to 0.3.0. Use Refresh to see how it went.' });
		await expect(done).toBeVisible();
		expect(asked).toBe(1);
		// Focus goes to the status after the upgrade, so a screen reader hears it (A1).
		await expect(done).toBeFocused();
		await expect(page.locator('body')).not.toContainText(/\bhub\b/i);
		// The state is "Upgrading agent" in words, with what it means; no Upgrade button while it runs.
		await expect(page.getByRole('heading', { name: /web-2/, level: 1 })).toContainText('Upgrading agent');
		await expect(page.getByTestId('server-attention')).toContainText('upgrading itself');
		await expect(page.getByTestId('server-attention')).toContainText('until');
		await expect(page.getByRole('button', { name: 'Upgrade agent on web-2' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'Server, upgrading');
		// Refresh says what changed, not only "Updated." (A3).
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Updated: no change in its status.' })).toBeVisible();
	});

	test('Upgrade agent is not offered for a current or an older agent', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail({ caps: ['deploy/1', 'upgrade/1'] })); // agent 0.3.0 = hub 0.3.0
		await mockAction(page, 'services.list', { services: remoteServices });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await expect(page.getByTestId('server-status')).toContainText('Worker: runs apps, no domains');
		await expect(page.getByRole('button', { name: /Upgrade agent/ })).toHaveCount(0);
	});

	test('Upgrade agent: an answer that never came is not called accepted, and a server that does not know its address says so', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail({ caps: ['deploy/1', 'upgrade/1'], agent_version: '0.2.0', hub_version: '0.3.0' }));
		await mockAction(page, 'services.list', { services: remoteServices });
		await mockAction(page, 'servers.upgrade_agent', { name: 'web-2', from: '0.2.0', to: '0.3.0', upgrading_until: later, accepted: false, note: 'The request was sent, but the agent did not answer.' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await page.getByRole('button', { name: 'Upgrade agent on web-2' }).click();
		await page.getByRole('alertdialog').or(page.getByRole('dialog')).getByRole('button', { name: 'Upgrade web-2' }).click();
		const msg = page.getByRole('status').filter({ hasText: 'the outcome is not known yet' });
		await expect(msg).toBeVisible();
		await expect(msg).not.toContainText('accepted');
		await expectNoAxeViolations(page, 'Server, upgrade outcome unknown');
	});

	test('Renew certificate: a paused renewal says why, and a refusal is shown as the hub worded it', async ({ page, server, admin }) => {
		const days = 20;
		const exp = new Date(Date.now() + days * 86400e3).toISOString();
		await mockAction(page, 'servers.get', detail({ caps: ['deploy/1', 'identity/1'], cert_not_after: exp, cert_days_left: days, renewed_at: '2026-11-01T10:00:00Z', address_changed_at: '2026-12-10T08:00:00Z', renewal: { state: 'paused', reason: 'two live connections used the same certificate', until: later } }));
		await mockAction(page, 'services.list', { services: remoteServices });
		await mockActionError(page, 'servers.renew', 409, 'conflict', 'renewal of web-2 is paused until 2026-12-14 10:00 UTC: two live connections used the same certificate');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		const note = page.getByTestId('cert-note');
		await expect(note).toContainText('Renewal is paused');
		await expect(note).toContainText('two live connections used the same certificate');
		await expect(page.getByTestId('server-status')).toContainText('Last renewed 2026-11-01 10:00 UTC');
		await expect(page.getByTestId('server-status')).toContainText('connected from a new address');
		await page.getByRole('button', { name: 'Renew certificate of web-2' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'renewal of web-2 is paused' })).toBeVisible();
		await expectNoAxeViolations(page, 'Server, renewal paused');
	});

	test('Renew certificate: success is only said after the action answered, and an expired certificate offers only re-enroll', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.get', detail({ caps: ['deploy/1', 'identity/1'], cert_not_after: soon, cert_days_left: 10 }));
		await mockAction(page, 'services.list', { services: remoteServices });
		await mockAction(page, 'servers.renew', { name: 'web-2', installed: true });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/web-2`);
		await page.getByRole('button', { name: 'Renew certificate of web-2' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'A new certificate was installed on web-2. It starts using it the next time it connects.' })).toBeVisible();
		await page.unroute('**/api/v1/actions/servers.get');
		await mockAction(page, 'servers.get', detail({ caps: ['deploy/1', 'identity/1'], cert_not_after: '2020-01-01T00:00:00Z', cert_days_left: -5 }));
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('cert-note')).toContainText('Re-enroll it with a new token');
		await expect(page.getByRole('button', { name: /Renew certificate/ })).toHaveCount(0);
	});

	test('SSH install command: without the address of this server the hint says what to replace', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', list);
		await mockAction(page, 'registries.list', { registries: [] });
		await mockAction(page, 'servers.add', { name: 'cache-1', token: 'sde_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA', expires_at: later, ca_fingerprint: 'sha256:' + 'ab'.repeat(32), command: 'serverdock agent enroll …', reenroll: false, server_url: '' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers`);
		await page.getByRole('button', { name: 'Add server…' }).click();
		const dlg = page.getByRole('dialog', { name: 'Add server' });
		await dlg.getByLabel('Name').fill('cache-1');
		await dlg.getByRole('button', { name: 'Make token…' }).click();
		const shown = page.getByRole('dialog', { name: 'Enroll cache-1' });
		await expect(shown.locator('pre')).toContainText('HUB_ADDRESS');
		await expect(shown).toContainText('This server does not know its own address: replace HUB_ADDRESS');
		await expectNoAxeViolations(page, 'Servers, SSH command without an address');
	});
});
