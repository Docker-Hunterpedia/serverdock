import type { Page } from '@playwright/test';
import { callAction, expect, expireStepUp, nextCode, signIn, test } from './fixtures';
import { mockAction, mockServiceDetail, serviceFixture } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0043, D: while a database is open from outside, changes that run something with its password want a fresh code.
// Every screen that can make one asks for it, in one dialog, and a declined code changes nothing.
test.use({ storageState: { cookies: [], origins: [] } });

const site = () => serviceFixture({ project: 'shop', name: 'api', state: 'running', image_ref: 'ghcr.io/x/api:1' });

/** The action wants a code at the first call; `sent` collects what was asked. */
async function wantsCode(page: Page, name: string, answer: object) {
	const sent: unknown[] = [];
	await page.route(`**/api/v1/actions/${name}`, (route) => {
		sent.push(route.request().postDataJSON());
		const ask = sent.length === 1;
		return route.fulfill({ status: ask ? 403 : 200, contentType: 'application/json', body: JSON.stringify(ask ? { error: { code: 'mfa_required', message: 'fresh two-factor confirmation required' } } : { audit: 'recorded', data: answer }) });
	});
	return sent;
}

const code = (page: Page) => page.getByRole('dialog', { name: 'Confirm it is you' });

async function enter(page: Page, server: TestServer, admin: Admin, verb: string) {
	await expect(code(page)).toHaveCount(1);
	expireStepUp(server);
	await code(page).getByRole('textbox').fill(nextCode(admin));
	await code(page).getByRole('button', { name: verb }).click();
}

test('saving variables asks for a code, and a declined code keeps what was typed', async ({ page, server, admin }) => {
	await mockServiceDetail(page, site(), []);
	await mockAction(page, 'services.env_get', { version: 1, vars: [{ name: 'DB_HOST', secret: false, value: 'db' }], applied: true, updated_at: '2026-01-01T00:00:00Z' });
	await mockAction(page, 'services.files_get', { version: 0, files: [] });
	const sent = await wantsCode(page, 'services.env_set', { version: 2, applied: false });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/environment`);
	await page.getByRole('button', { name: 'Add variable' }).click();
	const added = page.locator('main [id^="env-name-"]').last();
	await added.fill('TYPED_HERE');
	await page.getByRole('button', { name: 'Save variables' }).click();
	await expect(code(page)).toContainText('to save the variables of shop/api');
	await code(page).getByRole('button', { name: 'Cancel' }).click();
	await expect(page.locator('main .alerts [role="status"]').first()).toHaveText('Cancelled. Nothing was saved. What you typed is still here.');
	await expect(added).toHaveValue('TYPED_HERE');
	expect(sent).toHaveLength(1);
});

for (const tab of ['', '/environment', '/settings']) {
	test(`a deploy with another tag asks for a code, in one dialog, on the tab ${tab || 'General'}`, async ({ page, server, admin }) => {
		await mockServiceDetail(page, site(), []);
		const sent = await wantsCode(page, 'services.deploy', { service: 'shop/api', deploy: 2, status: 'queued' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/shop/api${tab}`);
		await page.getByRole('button', { name: 'Deploy', exact: true }).click();
		const form = page.getByRole('dialog', { name: 'Deploy shop/api' });
		await form.getByRole('textbox').fill('ghcr.io/x/api:2');
		await form.getByRole('button', { name: 'Deploy' }).click();
		await expect(code(page)).toContainText('to deploy another image of shop/api');
		await expect(code(page)).toHaveCount(1);
		// Its field is its own: two code dialogs on one page would share the label.
		await expect(code(page).getByLabel('Code from your authenticator')).toBeFocused();
		await expect(page.locator('#stepup-code')).toHaveCount(1);
		await code(page).getByRole('button', { name: 'Cancel' }).click();
		await expect(form.getByRole('status')).toHaveText('No code was entered, so nothing was deployed.');
		// Nothing is wrong with what was typed.
		await expect(form.getByRole('textbox')).not.toHaveAttribute('aria-invalid', 'true');
		await expect(form.getByRole('textbox')).toHaveValue('ghcr.io/x/api:2');
		expect(sent).toHaveLength(1);
	});
}

test('changing the image on Settings asks for a code and then saves', async ({ page, server, admin }) => {
	await mockServiceDetail(page, site(), []);
	const sent = await wantsCode(page, 'services.set_source', { service: site(), notice: 'Saved. Deploy to apply.' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/settings`);
	await page.locator('#s-image').fill('ghcr.io/x/other:1');
	await page.locator('form:has(#s-image) button[type="submit"]').click();
	await expect(code(page)).toContainText('to change the image of shop/api');
	await enter(page, server, admin, 'Save image');
	await expect(page.locator('main')).toContainText('Saved. Deploy to apply.');
	expect(sent).toHaveLength(2);
});

test('a wrong code in the dialog of the layout is explained, keeps the dialog, and the right one goes on', async ({ page, server, admin }) => {
	await mockServiceDetail(page, site(), []);
	const sent = await wantsCode(page, 'services.deploy', { service: 'shop/api', deploy: 2, status: 'queued' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('button', { name: 'Deploy', exact: true }).click();
	await page.getByRole('dialog', { name: 'Deploy shop/api' }).getByRole('button', { name: 'Deploy' }).click();
	const field = code(page).getByLabel('Code from your authenticator');
	await field.fill('000000');
	await code(page).getByRole('button', { name: 'Deploy' }).click();
	await expect(field).toHaveAttribute('aria-invalid', 'true');
	await expect(field).toBeFocused();
	await expect(code(page)).toContainText(/That code is wrong/);
	await enter(page, server, admin, 'Deploy');
	await expect(code(page)).toHaveCount(0);
	expect(sent).toHaveLength(2);
});

// The other places that may be asked for a code, each once accepted and once declined. `start` presses the control.
type Flow = {
	what: string;
	action: string;
	answer: object;
	why: string;
	verb: string;
	start: (page: Page, server: TestServer, admin: Admin) => Promise<void>;
	done: (page: Page) => Promise<void>;
	declined: (page: Page) => Promise<void>;
};

const status = (page: Page, text: string | RegExp) => expect(page.getByRole('status').filter({ hasText: text }).first()).toBeVisible();

/** A git service with nothing live, made for real; a server without Docker is enough. */
async function gitService(page: Page, server: TestServer) {
	await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: '', container_port: 8080, git: { repo_url: 'https://github.com/example/app', branch: 'main' }, deploy: false });
}
const nothingChanged = (page: Page) => status(page, 'Cancelled. Nothing was changed.');
const buildQueued = (page: Page) => status(page, /Build #1 queued/);
const local = { name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0, created_at: '2026-12-01T00:00:00Z' };

const flows: Flow[] = [
	{
		what: 'Build now on the Builds tab',
		action: 'builds.start',
		answer: { build: 1, status: 'queued' },
		why: 'to build and deploy shop/web',
		verb: 'Build and deploy',
		start: async (page, server) => {
			await gitService(page, server);
			await page.goto(`${server.baseURL}/services/shop/web/builds`);
			await page.getByRole('button', { name: 'Build now' }).click();
		},
		done: buildQueued,
		declined: nothingChanged
	},
	{
		what: 'Build and deploy in the service header',
		action: 'builds.start',
		answer: { build: 1, status: 'queued' },
		why: 'to build and deploy shop/web',
		verb: 'Build and deploy',
		start: async (page, server) => {
			await gitService(page, server);
			await page.goto(`${server.baseURL}/services/shop/web`);
			await page.getByRole('button', { name: 'Deploy', exact: true }).click();
			await page.getByRole('dialog', { name: 'Build and deploy shop/web?' }).getByRole('button', { name: 'Build and deploy' }).click();
		},
		done: buildQueued,
		declined: nothingChanged
	},
	{
		what: 'Deploy now after saving variables',
		action: 'builds.start',
		answer: { build: 1, status: 'queued' },
		why: 'to build and deploy shop/web',
		verb: 'Build and deploy',
		start: async (page, server) => {
			await gitService(page, server);
			await mockAction(page, 'services.env_set', { version: 1, applied: false });
			await page.goto(`${server.baseURL}/services/shop/web/environment`);
			await page.getByRole('button', { name: 'Add variable' }).click();
			await page.locator('main [id^="env-name-"]').last().fill('A');
			await page.getByRole('button', { name: 'Save variables' }).click();
			await page.getByRole('button', { name: 'Deploy now' }).click();
		},
		done: buildQueued,
		declined: nothingChanged
	},
	{
		what: 'the folder of a static site',
		action: 'services.set_static',
		answer: { notice: 'Saved. Deploy to apply.' },
		why: 'to change what shop/api publishes',
		verb: 'Save settings',
		start: async (page, server) => {
			await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'published', static: { dir: '/site', spa: false }, active_deploy: 1 }), []);
			await page.goto(`${server.baseURL}/services/shop/api/settings`);
			await page.locator('#s-dir').fill('/other');
			await page.getByRole('button', { name: 'Save settings' }).click();
		},
		done: (page) => status(page, 'Saved. Deploy to apply.'),
		declined: async (page) => {
			await status(page, 'Cancelled. Nothing was saved. What you typed is still here.');
			await expect(page.locator('#s-dir')).toHaveValue('/other');
		}
	},
	{
		what: 'Switch to an image on the Builds tab',
		action: 'services.set_source',
		answer: {},
		why: 'to switch shop/web to another image',
		verb: 'Switch',
		start: async (page, server) => {
			await gitService(page, server);
			await page.goto(`${server.baseURL}/services/shop/web/builds`);
			await page.getByRole('button', { name: 'Switch to an image' }).click();
			const form = page.getByRole('dialog', { name: 'Switch shop/web to an image' });
			await form.getByRole('textbox').fill('nginx:1.27');
			await form.getByRole('button', { name: 'Switch to this image' }).click();
		},
		done: (page) => status(page, 'shop/web now deploys nginx:1.27.'),
		declined: async (page) => {
			const form = page.getByRole('dialog', { name: 'Switch shop/web to an image' });
			await expect(form.getByRole('status')).toHaveText('No code was entered, so nothing was switched.');
			await expect(form.getByRole('textbox')).not.toHaveAttribute('aria-invalid', 'true');
			await expect(form.getByRole('textbox')).toHaveValue('nginx:1.27');
		}
	},
	{
		what: 'Add server',
		action: 'servers.add',
		answer: { name: 'cache-1', token: 'sde_AAAA', expires_at: '2030-01-01T00:00:00Z', ca_fingerprint: 'sha256:ab', command: 'serverdock agent enroll', reenroll: false, server_url: 'wss://hub.example:7443/agent/connect' },
		why: 'to make an enrollment token for cache-1',
		verb: 'Make the token',
		start: async (page, server) => {
			await mockAction(page, 'servers.list', { enabled: true, servers: [local] });
			await mockAction(page, 'registries.list', { registries: [] });
			await page.goto(`${server.baseURL}/servers`);
			await page.getByRole('button', { name: 'Add server…' }).click();
			const dlg = page.getByRole('dialog', { name: 'Add server' });
			await dlg.getByLabel('Name').fill('cache-1');
			await dlg.getByRole('button', { name: 'Make token…' }).click();
		},
		done: (page) => expect(page.getByRole('heading', { name: 'Run this on cache-1' })).toBeVisible(),
		declined: async (page) => {
			const dlg = page.getByRole('dialog', { name: 'Add server' });
			await expect(dlg.getByRole('status')).toHaveText('Cancelled. No token was made.');
			await expect(dlg.getByLabel('Name')).toHaveValue('cache-1');
		}
	},
	{
		what: 'the servers of a registry',
		action: 'registries.set_servers',
		answer: { host: 'ghcr.io', servers: ['web-2'] },
		why: 'to change where the credentials for ghcr.io may be sent',
		verb: 'Save',
		start: async (page, server) => {
			await mockAction(page, 'servers.list', { enabled: true, servers: [local, { ...local, name: 'web-2', kind: 'remote' }] });
			await mockAction(page, 'registries.list', { registries: [{ host: 'ghcr.io', has_secret: true, allow_private: false, servers: [], updated_at: '2026-12-13T10:05:00Z', username: 'ci' }] });
			await page.goto(`${server.baseURL}/settings/registries`);
			await page.getByRole('button', { name: 'Servers for ghcr.io' }).click();
			const dlg = page.getByRole('dialog', { name: 'Servers allowed to use ghcr.io' });
			await dlg.getByLabel('web-2').check();
			await dlg.getByRole('button', { name: 'Save servers' }).click();
		},
		done: (page) => status(page, 'Saved. The credentials for ghcr.io'),
		declined: (page) => expect(page.getByRole('dialog', { name: 'Servers allowed to use ghcr.io' }).getByRole('alert')).toContainText('Cancelled. Nothing was changed.')
	}
];

for (const f of flows) {
	for (const accept of [true, false]) {
		test(`${f.what} asks for a code, ${accept ? 'and goes on with it' : 'and a declined code changes nothing'}`, async ({ page, server, admin }) => {
			await signIn(page, server, admin);
			const sent = await wantsCode(page, f.action, f.answer);
			await f.start(page, server, admin);
			await expect(code(page)).toContainText(f.why);
			await expect(page.locator('#stepup-code')).toHaveCount(1);
			if (accept) {
				await enter(page, server, admin, f.verb);
				await f.done(page);
				expect(sent).toHaveLength(2);
			} else {
				await code(page).getByRole('button', { name: 'Cancel' }).click();
				await f.declined(page);
				expect(sent).toHaveLength(1);
			}
		});
	}
}
