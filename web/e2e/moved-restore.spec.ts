import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockServiceDetail, serviceFixture } from './seed';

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
	await expect(dialog).toContainText('Two copies would write different data.');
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
	await page.getByRole('dialog', { name: 'Let 2 apps run here again?' }).getByRole('button', { name: 'Confirm' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Confirmed 2 apps.' })).toHaveCount(1);
	expect(sent).toEqual([{ services: ['shop/api', 'shop/worker'] }]);
});

test('a moved app offers no deploy and no restart, and says where it does not run', async ({ page, server, admin }) => {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'old', state: 'moved', active_deploy: null }), [deployFixture({ number: 1, active: false })]);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/old`);
	await expect(page.getByTestId('moved')).toContainText('cannot be deployed or restarted here');
	await expect(page.getByTestId('moved-card')).toBeVisible();
	for (const name of ['Deploy', 'Redeploy', 'Restart']) await expect(page.getByRole('button', { name, exact: true })).toHaveCount(0);
	await expect(page.locator('.pill', { hasText: 'not deployed' })).toHaveCount(0);
	await noSideways(page);
	await expectNoAxeViolations(page, 'moved app');
});
