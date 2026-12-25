import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployFixture, deployGetFixture, mockAction, mockActionError, mockServiceDetail, serviceFixture } from './seed';

// Plan 0046: what a restored ServerDock holds, and an app that was moved to another server. All
// answers are mocked.
test.use({ storageState: { cookies: [], origins: [] } });

const held = (name: string) => serviceFixture({ project: 'shop', name, state: 'exited', restore_held: true });
const noSideways = (page: import('@playwright/test').Page) => expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test('a held app says why, what is held and what confirming starts, and confirms after a code', async ({ page, server, admin }) => {
	await mockServiceDetail(page, held('api'), [deployFixture({ number: 1 })]);
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/services.confirm_restored', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { confirmed: ['shop/api'] } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const hold = page.getByTestId('restore-hold');
	await expect(hold).toContainText('not running then. It may have been moved to another server since.');
	await expect(hold).toContainText('no scheduled job, no deploy by webhook or image hook, no automatic update');
	await noSideways(page);
	await expectNoAxeViolations(page, 'held app');
	await hold.getByRole('button', { name: 'Confirm: it may run here' }).click();
	const dialog = page.getByRole('dialog', { name: 'Let shop/api run here again?' });
	await expect(dialog).toContainText('A stopped app is started');
	await expect(dialog).toContainText('Make sure first that it does not run on another server now. Two copies would write different data.');
	expect(sent).toHaveLength(0);
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	expect(sent).toHaveLength(0);
	await hold.getByRole('button', { name: 'Confirm: it may run here' }).click();
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api' }), [deployFixture({ number: 1 })]);
	await dialog.getByRole('button', { name: 'Confirm' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Confirmed shop/api.' })).toHaveCount(1);
	await expect(hold).toHaveCount(0);
	expect(sent).toEqual([{ services: ['shop/api'] }]);
});

test('a refused confirmation is said, and the hold stays', async ({ page, server, admin }) => {
	await mockServiceDetail(page, held('api'), [deployFixture({ number: 1 })]);
	await mockActionError(page, 'services.confirm_restored', 409, 'conflict', 'the database is busy: try again');
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('button', { name: 'Confirm: it may run here' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Confirm' }).click();
	await expect(page.getByRole('alert').filter({ hasText: 'database is busy' })).toBeVisible();
	await expect(page.getByTestId('restore-hold')).toBeVisible();
});

test('the list names every held app and confirms them together; moved apps are marked', async ({ page, server, admin }) => {
	await mockAction(page, 'services.list', { services: [held('api'), held('worker'), serviceFixture({ project: 'shop', name: 'old', state: 'moved', active_deploy: null })] });
	const sent: unknown[] = [];
	await page.route('**/api/v1/actions/services.confirm_restored', (r) => {
		sent.push(r.request().postDataJSON());
		return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: { confirmed: ['shop/api', 'shop/worker'] } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services`);
	const hold = page.getByTestId('restore-hold');
	await expect(hold).toContainText('these 2 apps were not running then');
	await expect(hold.getByRole('listitem')).toHaveText(['shop/api', 'shop/worker']);
	await expect(page.getByText('2 held after a restore')).toBeVisible();
	await expect(page.getByText('1 moved')).toBeVisible();
	await expect(page.locator('.pill', { hasText: 'not deployed' })).toHaveCount(0);
	await noSideways(page);
	await expectNoAxeViolations(page, 'held and moved in the list');
	await hold.getByRole('button', { name: 'Confirm: they may run here' }).click();
	const both = page.getByRole('dialog', { name: 'Let 2 apps run here again?' });
	await expect(both).toContainText('Make sure first that none of them runs on another server now. Two copies would write different data.');
	await both.getByRole('button', { name: 'Confirm' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Confirmed 2 apps.' })).toHaveCount(1);
	expect(sent).toEqual([{ services: ['shop/api', 'shop/worker'] }]);
});

const live = [deployFixture({ number: 2, active: true, was_live: true }), deployFixture({ number: 1, was_live: true })];
const starts = /^(Deploy|Redeploy|Restart|Build now|Deploy now|Redeploy now)$|^Roll back/;

test('a moved app offers nothing that would start it here, and says where it does not run', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'old', state: 'moved', active_deploy: null, git: { url: 'https://example.com/r.git', branch: 'main' } }), [deployFixture({ number: 1, was_live: true })]);
	await mockAction(page, 'deploys.get', deployGetFixture({ deploy: { number: 1, status: 'succeeded', stage: 'done', was_live: true } }));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/old`);
	await expect(page.getByTestId('moved')).toContainText('cannot be deployed or restarted here');
	await expect(page.getByTestId('moved-card')).toBeVisible();
	await expect(page.getByRole('button', { name: starts })).toHaveCount(0);
	await expect(page.locator('.pill', { hasText: 'not deployed' })).toHaveCount(0);
	await noSideways(page);
	await expectNoAxeViolations(page, 'moved app');
	await page.goto(`${server.baseURL}/services/shop/old/deploys`);
	await expect(page.getByRole('link', { name: 'Details of deploy #1' })).toBeVisible();
	await expect(page.getByRole('button', { name: starts })).toHaveCount(0);
	await expect(page.getByRole('heading', { name: /Promote/ })).toHaveCount(0);
	await page.goto(`${server.baseURL}/services/shop/old/deploys/1`);
	await expect(page.getByRole('heading', { level: 1 })).toContainText('#1');
	await expect(page.getByRole('button', { name: starts })).toHaveCount(0);
});

test('a held app: a member is told that an administrator has to confirm it, and is offered no start', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	server.sql("UPDATE users SET scope = 'write'");
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', state: 'exited', restore_held: true }), live);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const hold = page.getByTestId('restore-hold');
	await expect(hold).toContainText('An administrator has to confirm this.');
	await expect(hold).not.toContainText('A deploy by hand');
	await expect(hold.getByRole('button')).toHaveCount(0);
	await expect(page.getByRole('button', { name: 'Refresh' })).toBeVisible();
	await expect(page.getByRole('button', { name: starts })).toHaveCount(0);
	await noSideways(page);
	await page.goto(`${server.baseURL}/services/shop/api/deploys`);
	await expect(page.getByRole('link', { name: 'Details of deploy #1' })).toBeVisible();
	await expect(page.getByRole('button', { name: starts })).toHaveCount(0);
});

test('on the other tabs a moved app offers nothing that would run it, and says why', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'old', state: 'moved', active_deploy: null, git: { url: 'https://example.com/r.git', branch: 'main' } }), []);
	await mockAction(page, 'cron.list', { jobs: [{ name: 'nightly', command: ['true'], schedule: '0 3 * * *', timezone: 'UTC' }], runs: [] });
	await signIn(page, server, admin);
	const reason = page.getByTestId('moved-reason').first();
	const gone = /^(Add job|Run now.*|Save commands|Run command|Save copies and workers|Open port|Expose on this port|Build now)$/;
	for (const path of ['jobs', 'builds', 'settings']) {
		await page.goto(`${server.baseURL}/services/shop/old/${path}`);
		await expect(reason).toHaveText('This app was moved to another server, so it cannot be changed to run here.');
		await expect(page.getByRole('button', { name: gone })).toHaveCount(0);
		await noSideways(page);
	}
});

test('the list of held apps fits a narrow screen with large text', async ({ page, server, admin }) => {
	await mockAction(page, 'services.list', { services: [held('api'), held('worker')] });
	await signIn(page, server, admin);
	await page.setViewportSize({ width: 320, height: 800 });
	await page.goto(`${server.baseURL}/services`);
	await expect(page.getByTestId('restore-hold')).toBeVisible();
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await expect(page.getByText('2 held after a restore')).toBeVisible();
	await noSideways(page);
});
