import { countApiRequests, expect, expectNoAxeViolations, signIn, test, inAppMenu } from './fixtures';
import { mockAction, mockServiceDetail, serviceFixture } from './seed';

// Plan 0031 (M10b, D12): where a service runs. New service's server choice, the banner and disabled deploy on a service whose
// server is not connected, the server badges on the Services list, and the Overview's Needs attention. All answers are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const SEEN = '2026-12-13T10:05:00Z';
const row = (name: string, over: Record<string, unknown> = {}) => ({
	name,
	kind: 'remote',
	state: 'enrolled',
	status: 'connected',
	connected: true,
	projects: 1,
	services: 1,
	last_seen_at: SEEN,
	created_at: SEEN,
	...over
});
const localRow = { name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 1, services: 1, created_at: SEEN };
const servers = (...r: ReturnType<typeof row>[]) => ({ enabled: true, servers: [localRow, ...r] });

test.describe('New service: the server choice', () => {
	test('a new project name chooses a server; an existing project shows its own, read-only', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', servers(row('web-2'), row('web-3', { status: 'offline', connected: false }), row('db-1', { state: 'pending', status: 'pending' }), row('old-1', { state: 'revoked', status: 'revoked' })));
		await mockAction(page, 'projects.list', { projects: [{ name: 'shop', created_at: SEEN, services: 1 }, { name: 'blog', created_at: SEEN, services: 1 }, { name: 'empty', created_at: SEEN, services: 0 }] });
		await mockAction(page, 'services.list', { services: [serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'connected' }), serviceFixture({ project: 'blog', name: 'web', server: 'local' })] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		const select = page.locator('select#f-server');
		await expect(select).toBeVisible();
		await expect(select.locator('option')).toHaveText(['This server', 'web-2 (Connected)', 'web-3 (Offline)']); // a pending or revoked server is not offered
		await expect(page.getByText('A project’s server is fixed. If all its services are deleted, the name can be used again on another server.')).toBeVisible();
		await page.getByText('Advanced', { exact: true }).click();
		await expect(page.getByLabel('Public port (optional)')).toBeVisible();
		await select.selectOption('web-3');
		await expect(page.locator('#f-server-hint')).toContainText('web-3 is offline. Deploys and changes are refused until it connects.');
		await select.selectOption('web-2');
		// the settings a remote server does not take are hidden, with one line saying why
		await expect(page.getByLabel('Public port (optional)')).toHaveCount(0);
		await expect(page.getByLabel('Domain (optional)')).toHaveCount(0);
		await expect(page.getByTestId('remote-hides')).toContainText('Bind mounts are not available there either');
		await expectNoAxeViolations(page, 'New service, remote chosen');
		// an existing project: its server, read-only
		await page.getByLabel('Project', { exact: true }).fill('shop');
		await expect(select).toHaveCount(0);
		await expect(page.getByLabel('Server', { exact: true })).toHaveValue('web-2');
		await expect(page.getByLabel('Server', { exact: true })).toHaveAttribute('readonly', '');
		await page.getByLabel('Project', { exact: true }).fill('blog');
		await expect(page.getByLabel('Server', { exact: true })).toHaveValue('This server');
		await expect(page.getByLabel('Public port (optional)')).toBeVisible();
		// an empty project can be put on another server: the name is new again
		await page.getByLabel('Project', { exact: true }).fill('empty');
		await expect(select).toBeVisible();
	});

	test('no enrolled server: the form is the old one', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', servers());
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		await page.getByText('Advanced', { exact: true }).click();
		await expect(page.getByLabel('Public port (optional)')).toBeVisible();
		await expect(page.getByLabel('Server', { exact: true })).toHaveCount(0);
		await expect(page.getByText('A project’s server is fixed')).toHaveCount(0);
	});

	test('the chosen server is sent, and a 409 says where the project is and how to use the name again', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', servers(row('web-2'), row('web-3')));
		await mockAction(page, 'projects.list', { projects: [] });
		await mockAction(page, 'services.list', { services: [] });
		const bodies: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/services.create', (r) => {
			bodies.push(JSON.parse(r.request().postData() ?? '{}'));
			return r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'project shop is on web-3; choose web-3 or another project name' } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/new`);
		await page.getByLabel('Project', { exact: true }).fill('shop');
		await page.getByLabel('Name', { exact: true }).fill('api');
		await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
		await page.getByLabel('Server', { exact: true }).selectOption('web-2');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect(page.locator('#f-project-error')).toContainText('project shop is on web-3; choose web-3 or another project name');
		await expect(page.locator('#f-project-error')).toContainText('If all its services are deleted, the name can be used again on another server.');
		await expect(page.getByRole('alert').first()).toContainText('The service was not created');
		expect(bodies).toHaveLength(1);
		expect(bodies[0].server).toBe('web-2');
		expect(bodies[0]).not.toHaveProperty('public_port');
		expect(bodies[0]).not.toHaveProperty('domain');
		// this server is the default: no server is named
		await page.getByLabel('Server', { exact: true }).selectOption('local');
		await page.getByRole('button', { name: 'Create and deploy' }).click();
		await expect.poll(() => bodies.length).toBe(2);
		expect(bodies[1]).not.toHaveProperty('server');
	});
});

test('an existing project: a refusal about the server is shown on the read-only Server field, and the summary link goes there', async ({ page, server, admin }) => {
	await mockAction(page, 'servers.list', servers(row('web-2')));
	await mockAction(page, 'projects.list', { projects: [{ name: 'shop', created_at: SEEN, services: 1 }] });
	await mockAction(page, 'services.list', { services: [serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'connected' })] });
	await page.route('**/api/v1/actions/services.create', (r) =>
		r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'server web-2 is not enrolled (its state is revoked)' } }) })
	);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/new`);
	await page.getByLabel('Project', { exact: true }).fill('shop');
	await page.getByLabel('Name', { exact: true }).fill('worker');
	await page.getByLabel('Image', { exact: true }).fill('nginx:1.27');
	await page.getByRole('button', { name: 'Create and deploy' }).click();
	const field = page.locator('#f-server-fixed');
	await expect(page.locator('#f-server-fixed-error')).toContainText('server web-2 is not enrolled');
	await expect(field).toHaveAttribute('aria-invalid', 'true');
	await expect(field).toHaveAccessibleDescription(/server web-2 is not enrolled/);
	const link = page.getByRole('alert').getByRole('link', { name: /^Server:/ });
	await expect(link).toHaveAttribute('href', '#f-server-fixed');
	await link.click();
	await expect(field).toBeFocused();
	await expectNoAxeViolations(page, 'New service, server refusal on the fixed field');
});

test.describe('a service on another server', () => {
	test('offline: a banner with the reason, deploy buttons disabled with that reason, metrics not available', async ({ page, server, admin }) => {
		const svc = serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'offline', metrics: 'not_available', state: 'unknown' });
		await mockServiceDetail(page, svc);
		await mockAction(page, 'servers.get', { ...row('web-2', { status: 'offline', connected: false }), apps: [], projects: 1, services: 1 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api`);
		await expect(page.getByTestId('on-server')).toContainText('on web-2');
		const banner = page.getByTestId('server-banner');
		await expect(banner).toContainText('web-2 is offline. Deploys and changes are refused until it connects.');
		await expect(banner).toContainText('was last seen 2026-12-13 10:05 UTC');
		await expect(banner).toContainText('not what is running now');
		for (const n of ['Deploy', 'Restart', 'Redeploy'] as const) {
			const b = n === 'Redeploy' ? await inAppMenu(page, n) : page.getByRole('button', { name: n, exact: true });
			await expect(b).toHaveAttribute('aria-disabled', 'true');
			await expect(b).toHaveAccessibleDescription('web-2 is offline. Deploys and changes are refused until it connects.'); // the refusal only, not the whole banner
		}
		await page.keyboard.press('Escape');
		await page.getByRole('button', { name: 'Deploy', exact: true }).click({ force: true });
		await expect(page.getByRole('alert').filter({ hasText: 'web-2 is offline' })).toBeVisible();
		await expect(page.getByTestId('card-running')).toContainText('Nothing is running'); // no live version in the fixture
		await expectNoAxeViolations(page, 'Service on an offline server');
	});

	test('connected: no banner, deploy works as for any service, CPU and memory say not available', async ({ page, server, admin }) => {
		const svc = serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'connected', metrics: 'not_available', active_deploy: 1 });
		await mockServiceDetail(page, svc, []);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api`);
		await expect(page.getByTestId('on-server')).toContainText('on web-2');
		await expect(page.getByTestId('server-banner')).toHaveCount(0);
		await expect(page.getByRole('button', { name: 'Deploy', exact: true })).not.toHaveAttribute('aria-disabled', 'true');
	});

	test('a service on this server shows no server words and its metrics as before', async ({ page, server, admin }) => {
		await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', server: 'local' }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api`);
		await expect(page.getByRole('heading', { name: 'api', level: 1 })).toBeVisible();
		await expect(page.getByTestId('on-server')).toHaveCount(0);
		await expect(page.getByTestId('server-banner')).toHaveCount(0);
		await expect(page.getByTestId('metrics-na')).toHaveCount(0);
	});

	test('the Services list names the server and, when it is not connected, says the state may be out of date', async ({ page, server, admin }) => {
		await mockAction(page, 'services.list', {
			services: [serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'offline' }), serviceFixture({ project: 'blog', name: 'web', server: 'local' })]
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services`);
		const remote = page.locator('[data-row="shop/api"]:visible');
		await expect(remote.getByTestId('svc-server')).toContainText('on web-2 · Offline: its state may be out of date');
		await expect(page.locator('[data-row="blog/web"]:visible').getByTestId('svc-server')).toHaveCount(0);
		await expect(page.locator('details[data-project="shop"] summary')).toContainText('on web-2');
		await expectNoAxeViolations(page, 'Services, one on another server');
	});

	test('the Overview has one entry per server that needs attention, not one per service on it', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', servers(row('web-2', { status: 'offline', connected: false }), row('web-3', { status: 'too_old', attention: 'the agent needs an upgrade (it can only send logs)' }), row('web-4'), row('old-1', { state: 'revoked', status: 'revoked' }), row('busy-1', { status: 'syncing' })));
		await mockAction(page, 'services.list', {
			services: [serviceFixture({ project: 'shop', name: 'api', server: 'web-2', server_status: 'offline', state: 'unknown' }), serviceFixture({ project: 'shop', name: 'worker', server: 'web-2', server_status: 'offline', state: 'unknown' }), serviceFixture({ project: 'old', name: 'app', server: 'old-1', server_status: 'revoked', state: 'unknown' }), serviceFixture({ project: 'busy', name: 'app', server: 'busy-1', server_status: 'syncing', state: 'unknown' })]
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const list = page.getByTestId('needs-attention');
		await expect(list.locator('li[data-kind="server"]')).toHaveCount(4); // offline, too old, revoked, being checked
		await expect(list).toContainText('Server busy-1 is being checked');
		await expect(list).not.toContainText('old/app'); // a server's entry stands for each of its services, whatever its status
		await expect(list).toContainText('Server web-2 is offline: not connected, so nothing can be deployed or changed on it');
		await expect(list).toContainText('Server web-3 is agent too old: the agent needs an upgrade');
		await expect(list.getByRole('link', { name: 'Open web-2' })).toHaveAttribute('href', '/servers/web-2');
		await expect(list).not.toContainText('web-4');
		await expect(list.locator('li[data-kind="server"]').filter({ hasText: 'Server old-1 was revoked: its apps keep running unmanaged' })).toHaveCount(1);
		await expect(list).not.toContainText('shop/api'); // the server's entry stands for its services
		const reqs = countApiRequests(page);
		await page.waitForTimeout(2500);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
	});
});
