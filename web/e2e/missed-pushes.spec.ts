import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockServiceDetail, serviceFixture } from './seed';

// Plan 0066: what the look after a start found, outside the line itself (that is in service-detail.spec.ts).
test.use({ storageState: { cookies: [], origins: [] } });

const git = { repo_url: 'https://github.com/acme/api.git', branch: 'main', auto_deploy: true };
const found = { checked_at: '2026-12-30T10:02:00Z', host: 'github.com', branch: 'main', commit: 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678', running: 'f0e1d2c3b4a5968778695a4b3c2d1e0f12345678' };
const api = (over: Record<string, unknown>) => serviceFixture({ project: 'shop', name: 'api', git, ...over });
const live = [deployFixture({ number: 1, active: true, was_live: true })];

test('the Overview counts the apps and the Services list marks them', async ({ page, server, admin }) => {
	const text = '1 app has a newer commit that was not built here. 1 app could not be checked for newer commits.';
	await mockAction(page, 'system.maintenance', {
		backup: { passphrase_set: true, daily_on: true, local_only: false, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false },
		update: { current: '0.3.0', check_on: true, newer: false, stale_file: false, releases_url: 'https://example.com/releases', self_update: true },
		attention: [{ code: 'missed_pushes', severity: 'info', dismiss_key: 'missed_pushes:2026-12-30T10:00:00Z', link: '/services', text }]
	});
	await mockAction(page, 'services.list', { services: [api({ push_check: found }), serviceFixture({ project: 'shop', name: 'web', push_check: { checked_at: found.checked_at, host: 'github.com', branch: 'main', problem: 'no_answer' } })] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	const attention = page.getByTestId('needs-attention');
	await expect(attention).toContainText(text);
	await expect(attention.getByRole('button', { name: `Dismiss: ${text}` })).toBeVisible();
	await attention.getByRole('link', { name: 'Open Services' }).click();
	await expect(page.getByTestId('svc-push-check').filter({ visible: true })).toHaveText([/Newer commit/, /Commits not checked/]);
	await expectNoAxeViolations(page, 'services with newer commits');
});

test('a stopped app: the question of the line says that it also starts it, and focus stays after the deploy', async ({ page, server, admin }) => {
	await mockServiceDetail(page, api({ state: 'stopped', stop: { by_admin: false, at: found.checked_at }, push_check: found }), live);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	// Queued: the next read has no line any more.
	await page.route('**/api/v1/actions/builds.start', async (r) => {
		await mockAction(page, 'services.get', api({}));
		await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { build: 2, status: 'queued' } }) });
	});
	await page.getByTestId('newer-commit').getByRole('button', { name: 'Deploy the newer commit' }).click();
	const ask = page.getByRole('dialog', { name: 'Build and deploy shop/api?' });
	await expect(ask).toContainText('Running now: commit f0e1d2c.');
	await expect(ask).toContainText('It is stopped: this also starts it.');
	await ask.getByRole('button', { name: 'Build and deploy' }).click();
	await expect(page.getByTestId('newer-commit')).toHaveCount(0);
	await expect(page.locator('main .alerts [role="status"]').first()).toBeFocused();
});

test('an app left by a failed move gets no Deploy button on the line', async ({ page, server, admin }) => {
	await mockServiceDetail(page, api({ move_left: 'from a move that failed, will be removed', push_check: found }), live);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.getByTestId('newer-commit')).toBeVisible();
	await expect(page.getByTestId('newer-commit').getByRole('button')).toHaveCount(0);
});

test('"Build now" on a warned repository asks first', async ({ page, server, admin }) => {
	await mockServiceDetail(page, api({ push_check: { checked_at: found.checked_at, host: 'github.com', branch: 'main', warning: 'other', warning_at: found.checked_at } }), live);
	await mockAction(page, 'builds.list', { builds: [] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/builds`);
	await page.getByRole('button', { name: 'Build now' }).click();
	await expect(page.getByRole('dialog', { name: 'Build and deploy shop/api?' })).toContainText('Its name may belong to somebody else now.');
});

test('the project\'s card menu asks with the warning, and the Services list says to check the source', async ({ page, server, admin }) => {
	const warned = api({ push_check: { checked_at: found.checked_at, host: 'github.com', branch: 'main', warning: 'other', warning_at: found.checked_at } });
	await mockAction(page, 'services.list', { services: [warned] });
	await mockAction(page, 'services.get', warned);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services`);
	await expect(page.getByTestId('svc-push-check').filter({ visible: true })).toHaveText([/Check the source/]);
	await page.goto(`${server.baseURL}/projects/shop/grid`);
	await page.getByRole('button', { name: 'Actions for api' }).click();
	await page.getByRole('menuitem', { name: 'Deploy' }).click();
	await expect(page.getByRole('dialog', { name: 'Build and deploy shop/api?' })).toContainText('Its name may belong to somebody else now.');
});
