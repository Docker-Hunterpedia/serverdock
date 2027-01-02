import { expect, expectNoAxeViolations, signIn, test, rowButton } from './fixtures';
import { mockAction, mockActionError } from './seed';

// Plan 0031 (M10b, D12): Settings > Registries gets "Servers allowed to use these credentials". Answers are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-13T10:05:00Z';
const enrolled = (name: string, over: Record<string, unknown> = {}) => ({ name, kind: 'remote', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0, created_at: AT, ...over });
const servers = { enabled: true, servers: [{ name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0, created_at: AT }, enrolled('web-2'), enrolled('web-3'), enrolled('db-1', { state: 'pending', status: 'pending', connected: false })] };
const registries = {
	registries: [
		{ host: 'ghcr.io', has_secret: true, allow_private: false, servers: ['web-2'], updated_at: AT, username: 'ci' },
		{ host: 'quay.io', has_secret: false, allow_private: false, servers: [], updated_at: AT }
	]
};

test.describe('Settings > Registries: servers', () => {
	test('the column says where the credentials go, and the dialog changes it', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', servers);
		await mockAction(page, 'registries.list', registries);
		const bodies: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/registries.set_servers', (r) => {
			bodies.push(JSON.parse(r.request().postData() ?? '{}'));
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { host: 'ghcr.io', servers: ['web-2', 'web-3'] } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/registries`);
		await expect(page.locator('[data-registry="ghcr.io"]:visible')).toContainText(/[Tt]his server, web-2/);
		await expect(page.locator('[data-registry="quay.io"]:visible')).toContainText(/[Tt]his server only/);
		await rowButton(page, page.getByRole('button', { name: 'Servers for ghcr.io' }), 'ghcr.io', 'Servers').press();
		const dlg = page.getByRole('dialog', { name: 'Servers allowed to use ghcr.io' });
		const group = dlg.getByRole('group', { name: 'Servers allowed to use these credentials' });
		const here = group.getByLabel('This server');
		await expect(here).toBeChecked();
		await expect(here).toBeDisabled();
		await expect(group.getByLabel('web-2')).toBeChecked();
		await expect(group.getByLabel('web-3')).not.toBeChecked();
		await expect(group.getByLabel('db-1')).toHaveCount(0); // a server that has not enrolled is not offered
		await expectNoAxeViolations(page, 'Registry servers dialog');
		await group.getByLabel('web-3').check();
		await dlg.getByRole('button', { name: 'Save servers' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. The credentials for ghcr.io may be sent to this server and web-2, web-3.' })).toBeVisible();
		expect(bodies).toEqual([{ host: 'ghcr.io', servers: ['web-2', 'web-3'] }]);
		await expect(page.locator('[data-registry="ghcr.io"]:visible')).toContainText(/[Tt]his server, web-2, web-3/);
	});

	test('a refusal is said and nothing is shown as saved; Escape leaves the list as it was', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', servers);
		await mockAction(page, 'registries.list', registries);
		await mockActionError(page, 'registries.set_servers', 409, 'conflict', 'server web-3 is not enrolled');
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/registries`);
		const quay = rowButton(page, page.getByRole('button', { name: 'Servers for quay.io' }), 'quay.io', 'Servers');
		await quay.press();
		const dlg = page.getByRole('dialog', { name: 'Servers allowed to use quay.io' });
		await dlg.getByLabel('web-3').check();
		await dlg.getByRole('button', { name: 'Save servers' }).click();
		await expect(dlg.getByRole('alert')).toContainText('Not saved: server web-3 is not enrolled');
		await expect(page.locator('[data-registry="quay.io"]:visible')).toContainText(/[Tt]his server only/);
		await page.keyboard.press('Escape');
		await expect(dlg).toHaveCount(0);
		await expect(quay.opener).toBeFocused();
		await expect(page.locator('[data-registry="quay.io"]:visible')).toContainText(/[Tt]his server only/);
	});

	test('with no server enrolled the control is not shown', async ({ page, server, admin }) => {
		await mockAction(page, 'servers.list', { enabled: true, servers: [servers.servers[0]] });
		await mockAction(page, 'registries.list', { registries: [registries.registries[1]] });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/registries`);
		await expect(page.locator('[data-registry="quay.io"]:visible')).toContainText(/[Tt]his server only/);
		await expect(page.getByRole('button', { name: /^Servers for/ })).toHaveCount(0);
	});
});
