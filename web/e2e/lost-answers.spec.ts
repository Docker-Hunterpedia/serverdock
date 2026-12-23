import { expect, signIn, test } from './fixtures';
import { mockAction, serviceFixture } from './seed';

// A change whose answer is lost may have been made: no page says that it was not (plan 0039 E).
test.use({ storageState: { cookies: [], origins: [] } });

const UNSURE = 'The request may or may not have gone through';

test('A settings form: the limits are not reported as unsaved', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/builds`);
	await page.getByLabel('Memory (MB)').fill('2048');
	await page.route('**/api/v1/actions/builds.settings_set', (r) => r.abort());
	await page.getByRole('button', { name: 'Save limits' }).click();
	const alert = page.getByRole('alert').filter({ hasText: UNSURE });
	await expect(alert).toBeFocused();
	await expect(alert).not.toContainText('Not saved');
});

test('A server: a revocation is not reported as not made', async ({ page, server, admin }) => {
	const web = { name: 'web-2', kind: 'remote', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0, created_at: '2026-12-13T09:00:00Z', caps: [], apps: [] };
	await signIn(page, server, admin);
	await mockAction(page, 'servers.get', web);
	await mockAction(page, 'services.list', { services: [serviceFixture({ project: 'blog', name: 'web', server: 'local' })] });
	await page.route('**/api/v1/actions/servers.revoke', (r) => r.abort());
	await page.goto(`${server.baseURL}/servers/web-2`);
	await page.getByRole('button', { name: 'Revoke web-2' }).click();
	await page.getByRole('dialog', { name: 'Revoke web-2?' }).getByRole('button', { name: 'Revoke web-2' }).click();
	const alert = page.getByRole('alert').filter({ hasText: UNSURE });
	await expect(alert).toContainText('use Refresh to see its status');
	await expect(alert).not.toContainText('was not revoked');
});
