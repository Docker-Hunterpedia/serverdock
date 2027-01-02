import type { Page } from '@playwright/test';
import { callAction, expect, expireStepUp, signIn, test, envBox, rowButton } from './fixtures';
import { mockAction, mockActionError, mockServiceDetail, serviceFixture } from './seed';
import type { Admin, TestServer } from './server';

// ADR 0052: the two-factor step of the sign-in counts for the whole session. These screens change things that once asked
// for a fresh code; none does now, although the sign-in's code is old.
test.use({ storageState: { cookies: [], origins: [] } });

const site = () => serviceFixture({ project: 'shop', name: 'api', state: 'running', image_ref: 'ghcr.io/x/api:1' });

/** Answers the action; `sent` collects what was asked. */
async function answers(page: Page, name: string, data: object) {
	const sent: unknown[] = [];
	await page.route(`**/api/v1/actions/${name}`, (route) => {
		sent.push(route.request().postDataJSON());
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return sent;
}

const code = (page: Page) => page.getByRole('dialog', { name: 'Confirm it is you' });

async function openEnv(page: Page, server: TestServer) {
	await mockServiceDetail(page, site(), []);
	await mockAction(page, 'services.env_get', { version: 1, vars: [{ name: 'DB_HOST', secret: false, value: 'db' }], applied: true, updated_at: '2026-01-01T00:00:00Z' });
	await mockAction(page, 'services.files_get', { version: 0, files: [] });
	await page.goto(`${server.baseURL}/services/shop/api/environment`);
}

test('saving variables does not ask for a code when the last one is old', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const sent = await answers(page, 'services.env_set', { version: 2, applied: false });
	expireStepUp(server);
	await openEnv(page, server);
	await envBox(page).fill('DB_HOST=db\nTYPED_HERE=1');
	await page.getByRole('button', { name: 'Save variables' }).click();
	await expect.poll(() => sent.length).toBe(1);
	await expect(code(page)).toHaveCount(0);
});

test('a session whose two-factor ended meanwhile is told so in the server\u2019s words, and what was typed stays', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockActionError(page, 'services.env_set', 403, 'mfa_required', 'a signed-in session is required');
	await openEnv(page, server);
	await envBox(page).fill('DB_HOST=db\nTYPED_HERE=1');
	await page.getByRole('button', { name: 'Save variables' }).click();
	await expect(page.locator('main')).toContainText('a signed-in session is required');
	await expect(envBox(page)).toHaveValue('DB_HOST=db\nTYPED_HERE=1');
	await expect(code(page)).toHaveCount(0);
});

for (const tab of ['', '/environment', '/settings']) {
	test(`a deploy with another tag does not ask for a code, on the tab ${tab || 'General'}`, async ({ page, server, admin }) => {
		await mockServiceDetail(page, site(), []);
		const sent = await answers(page, 'services.deploy', { service: 'shop/api', deploy: 2, status: 'queued' });
		await signIn(page, server, admin);
		expireStepUp(server);
		await page.goto(`${server.baseURL}/services/shop/api${tab}`);
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const form = page.getByRole('dialog', { name: 'Deploy shop/api' });
		await form.getByRole('textbox').fill('ghcr.io/x/api:2');
		await form.getByRole('button', { name: 'Deploy' }).click();
		await expect.poll(() => sent.length).toBe(1);
		await expect(code(page)).toHaveCount(0);
	});
}

test('changing the image on Settings does not ask for a code', async ({ page, server, admin }) => {
	await mockServiceDetail(page, site(), []);
	const sent = await answers(page, 'services.set_source', { service: site(), notice: 'Saved. Deploy to apply.' });
	await signIn(page, server, admin);
	expireStepUp(server);
	await page.goto(`${server.baseURL}/services/shop/api/settings?part=source`);
	await page.locator('#s-image').fill('ghcr.io/x/other:1');
	await page.locator('form:has(#s-image) button[type="submit"]').click();
	await expect(page.locator('main')).toContainText('Saved. Deploy to apply.');
	await expect(code(page)).toHaveCount(0);
	expect(sent).toHaveLength(1);
});

// The other places that once asked. `start` presses the control.
type Flow = {
	what: string;
	action: string;
	answer: object;
	start: (page: Page, server: TestServer, admin: Admin) => Promise<void>;
	done: (page: Page) => Promise<void>;
};

const status = (page: Page, text: string | RegExp) => expect(page.getByRole('status').filter({ hasText: text }).first()).toBeVisible();

/** A git service with nothing live, made for real; a server without Docker is enough. */
async function gitService(page: Page, server: TestServer) {
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
}
const buildQueued = (page: Page) => status(page, /Build #1 queued/);
const local = { name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0, created_at: '2026-12-01T00:00:00Z' };

const flows: Flow[] = [
	{
		what: 'Build now on the Builds tab',
		action: 'builds.start',
		answer: { build: 1, status: 'queued' },
		start: async (page, server) => {
			await gitService(page, server);
			await page.goto(`${server.baseURL}/services/shop/web/builds`);
			await page.getByRole('button', { name: 'Build now' }).click();
		},
		done: buildQueued
	},
	{
		what: 'Build and deploy in the service header',
		action: 'builds.start',
		answer: { build: 1, status: 'queued' },
		start: async (page, server) => {
			await gitService(page, server);
			await page.goto(`${server.baseURL}/services/shop/web`);
			await page.getByRole('button', { name: 'Deploy', exact: true }).click();
			await page.getByRole('dialog', { name: 'Build and deploy shop/web?' }).getByRole('button', { name: 'Build and deploy' }).click();
		},
		done: buildQueued
	},
	{
		what: 'Deploy now after saving variables',
		action: 'builds.start',
		answer: { build: 1, status: 'queued' },
		start: async (page, server) => {
			await gitService(page, server);
			await mockAction(page, 'services.env_set', { version: 1, applied: false });
			await page.goto(`${server.baseURL}/services/shop/web/environment`);
			await envBox(page).fill('A=1');
			await page.getByRole('button', { name: 'Save variables' }).click();
			await page.getByRole('button', { name: 'Deploy now' }).click();
		},
		done: buildQueued
	},
	{
		what: 'the folder of a static site',
		action: 'services.set_static',
		answer: { notice: 'Saved. Deploy to apply.' },
		start: async (page, server) => {
			await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'published', static: { dir: '/site', spa: false }, active_deploy: 1 }), []);
			await page.goto(`${server.baseURL}/services/shop/api/settings`);
			await page.locator('#s-dir').fill('/other');
			await page.getByRole('button', { name: 'Save settings' }).click();
		},
		done: (page) => status(page, 'Saved. Deploy to apply.')
	},
	{
		what: 'Switch to an image on the Builds tab',
		action: 'services.set_source',
		answer: {},
		start: async (page, server) => {
			await gitService(page, server);
			await page.goto(`${server.baseURL}/services/shop/web/builds`);
			await page.getByRole('button', { name: 'Switch to an image' }).click();
			const form = page.getByRole('dialog', { name: 'Switch shop/web to an image' });
			await form.getByRole('textbox').fill('nginx:1.27');
			await form.getByRole('button', { name: 'Switch to this image' }).click();
		},
		done: (page) => status(page, 'shop/web now deploys nginx:1.27.')
	},
	{
		what: 'Add server',
		action: 'servers.add',
		answer: { name: 'cache-1', token: 'sde_AAAA', expires_at: '2030-01-01T00:00:00Z', ca_fingerprint: 'sha256:ab', command: 'serverdock agent enroll', reenroll: false, server_url: 'wss://hub.example:7443/agent/connect' },
		start: async (page, server) => {
			await mockAction(page, 'servers.list', { enabled: true, servers: [local] });
			await mockAction(page, 'registries.list', { registries: [] });
			await page.goto(`${server.baseURL}/servers`);
			await page.getByRole('button', { name: 'Add server…' }).click();
			const dlg = page.getByRole('dialog', { name: 'Add server' });
			await dlg.getByLabel('Name').fill('cache-1');
			await dlg.getByRole('button', { name: 'Make token…' }).click();
		},
		done: (page) => expect(page.getByRole('heading', { name: 'Run this on cache-1' })).toBeVisible()
	},
	{
		what: 'the servers of a registry',
		action: 'registries.set_servers',
		answer: { host: 'ghcr.io', servers: ['web-2'] },
		start: async (page, server) => {
			await mockAction(page, 'servers.list', { enabled: true, servers: [local, { ...local, name: 'web-2', kind: 'remote' }] });
			await mockAction(page, 'registries.list', { registries: [{ host: 'ghcr.io', has_secret: true, allow_private: false, servers: [], updated_at: '2026-12-13T10:05:00Z', username: 'ci' }] });
			await page.goto(`${server.baseURL}/settings/registries`);
			await rowButton(page, page.getByRole('button', { name: 'Servers for ghcr.io' }), 'ghcr.io', 'Servers').press();
			const dlg = page.getByRole('dialog', { name: 'Servers allowed to use ghcr.io' });
			await dlg.getByLabel('web-2').check();
			await dlg.getByRole('button', { name: 'Save servers' }).click();
		},
		done: (page) => status(page, 'Saved. The credentials for ghcr.io')
	}
];

for (const f of flows) {
	test(`${f.what} does not ask for a code when the last one is old`, async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const sent = await answers(page, f.action, f.answer);
		expireStepUp(server);
		await f.start(page, server, admin);
		await f.done(page);
		await expect(code(page)).toHaveCount(0);
		expect(sent).toHaveLength(1);
	});
}
