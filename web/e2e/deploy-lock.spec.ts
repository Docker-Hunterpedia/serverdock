import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test, inAppMenu } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockServiceDetail, mockServices, serviceFixture } from './seed';

// Plan 0074: the deploy lock on a service's page, in the list and on the project's page. A test server has no Docker, so
// the service and the two actions are answered here; what the lock refuses is tested in Go.
test.use({ storageState: { cookies: [], origins: [] } });

const live = [deployFixture({ number: 2, active: true, was_live: true }), deployFixture({ number: 1, was_live: true, rollback: 'available' })];
const lock = { at: '2026-11-20T14:02:00.000Z', by: 'anna', by_admin: true, reason: 'No deploys before the fair' };
const open = serviceFixture({ project: 'shop', name: 'api', active_deploy: 2 });
const locked = serviceFixture({ project: 'shop', name: 'api', active_deploy: 2, lock, refused_push: { at: '2026-11-21T09:00:00.000Z', commit: 'a1b2c3d4e5f6', reason: 'locked' } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

const sent = (page: Page, name: string) => page.waitForRequest((r) => r.url().endsWith(`/api/v1/actions/${name}`));

const asMember = (page: Page) =>
	page.route('**/api/v1/auth/session', async (route) => {
		const res = await route.fetch();
		await route.fulfill({ response: res, json: { ...(await res.json()), role: 'member', may: ['services.list', 'services.get', 'services.redeploy', 'services.rollback', 'services.lock_deploys', 'services.unlock_deploys', 'deploys.list', 'system.info'] } });
	});

test('Locking asks for a reason, by keyboard, and says what was cancelled and what still runs', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const running = { number: 3, kind: 'deploy', status: 'running', created_at: lock.at };
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', last_deploy: running }), live);
	await mockAction(page, 'services.lock_deploys', { service: 'shop/api', cancelled_deploys: [4], running_deploy: 3 });
	await page.goto(`${server.baseURL}/services/shop/api`);
	const more = page.getByRole('button', { name: 'More for shop/api' });
	await more.focus();
	await page.keyboard.press('Enter');
	const entry = page.getByRole('button', { name: 'Lock deploys…' }).first();
	await entry.focus();
	await page.keyboard.press('Enter');
	const dlg = page.getByRole('dialog', { name: 'Lock deploys of shop/api?' });
	await expect(dlg.getByRole('link', { name: 'Open running deploy #3 to cancel it' })).toHaveAttribute('href', '/services/shop/api/deploys/3');
	await expect(dlg.getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/deploy-lock\/$/);
	const field = dlg.getByLabel('Reason');
	await expect(field).toHaveAccessibleDescription(/Everybody who can see this app reads this, and so do AI clients you connected\. No passwords\./);
	await sound(page, 'the question before a lock');
	// An empty reason is not sent.
	await field.focus();
	await page.keyboard.press('Enter');
	await expect(field).toHaveAccessibleDescription(/Enter a reason\./);
	await page.keyboard.type('No deploys before the fair');
	const request = sent(page, 'services.lock_deploys');
	await page.keyboard.press('Enter');
	expect((await request).postDataJSON()).toEqual({ service: 'shop/api', reason: 'No deploys before the fair' });
	const said = page.getByRole('status').filter({ hasText: 'shop/api is locked. Cancelled: deploy #4. Deploy #3 still runs and finishes.' });
	await expect(said).toBeFocused();
});

test('A reason the server refuses stays in the dialog', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, open, live);
	await mockActionError(page, 'services.lock_deploys', 422, 'invalid_input', 'reason: use at most 200 characters');
	await page.goto(`${server.baseURL}/services/shop/api`);
	await page.getByRole('button', { name: 'More for shop/api' }).click();
	await page.getByRole('button', { name: 'Lock deploys…' }).first().click();
	const dlg = page.getByRole('dialog');
	await dlg.getByLabel('Reason').fill('x'.repeat(201));
	await dlg.getByRole('button', { name: 'Lock deploys' }).click();
	await expect(dlg.getByLabel('Reason')).toHaveAccessibleDescription(/200 characters/);
	await expect(dlg.getByLabel('Reason')).toHaveValue('x'.repeat(201));
});

test('A locked service says who, since when and why, and Deploy is read with that reason', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, locked, live);
	await mockAction(page, 'services.unlock_deploys', { service: 'shop/api' });
	await page.goto(`${server.baseURL}/services/shop/api`);
	const banner = page.getByTestId('locked');
	await expect(banner).toContainText("Locked since 20 November by anna: 'No deploys before the fair'. New versions are refused. Restart, Stop and Start work.");
	await expect(banner.getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/deploy-lock\/$/);
	for (const button of [page.getByRole('button', { name: 'Deploy', exact: true }), await inAppMenu(page, 'Redeploy')]) {
		await expect(button).toHaveAttribute('aria-disabled', 'true');
		await expect(button).toHaveAccessibleDescription(/Locked since 20 November/);
	}
	await page.keyboard.press('Escape');
	await page.getByRole('button', { name: 'Deploy', exact: true }).focus();
	await page.keyboard.press('Enter');
	await expect(page.getByRole('alert').filter({ hasText: 'This service is locked. The lock has to be lifted first.' })).toBeVisible();
	await expect(page.getByRole('dialog')).toHaveCount(0);
	await expect(page.getByTestId('refused-push')).toContainText('a1b2c3d');
	await expect(page.getByTestId('refused-push')).toContainText('because the service is locked.');
	await sound(page, 'a locked service');
	await banner.getByRole('button', { name: 'Lift the lock' }).click();
	const dlg = page.getByRole('dialog', { name: 'Lift the lock of shop/api?' });
	await expect(dlg).toContainText('Nothing is deployed now. New versions can go live again.');
	await expect(dlg).toContainText('The push of a1b2c3d was not deployed; use Deploy for the newest commit.');
	await sound(page, 'the question before a lock is lifted');
	const request = sent(page, 'services.unlock_deploys');
	await dlg.getByRole('button', { name: 'Lift the lock' }).click();
	expect((await request).postDataJSON()).toEqual({ service: 'shop/api' });
	await expect(page.getByRole('status').filter({ hasText: 'The lock is lifted. Nothing was deployed.' })).toBeFocused();
});

test("A member reads why an administrator's lock is not theirs to lift, and cannot roll back", async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await asMember(page);
	await mockServiceDetail(page, locked, live);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const banner = page.getByTestId('locked');
	await expect(banner).toContainText('An administrator locked this service; ask one to lift it.');
	await expect(page.getByRole('button', { name: 'Lift the lock' })).toHaveCount(0);
	// Here Redeploy is all there is for the "⋯", so it stands as itself, named for the app.
	await expect(page.getByRole('button', { name: /^Redeploy ?: shop\/api$/ })).toHaveAccessibleDescription(/ask one to lift it/);
	await sound(page, "an administrator's lock, as a member");
	await page.goto(`${server.baseURL}/services/shop/api/deploys`);
	await expect(page.getByRole('button', { name: 'Roll back to #1' })).toHaveCount(0);
	await expect(page.getByText('Needs an administrator').filter({ visible: true }).first()).toBeVisible();
});

test("A member lifts a member's lock, and an unlocked service offers to lock", async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await asMember(page);
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', lock: { ...lock, by_admin: false } }), live);
	await page.goto(`${server.baseURL}/services/shop/api`);
	await expect(page.getByTestId('locked').getByRole('button', { name: 'Lift the lock' })).toBeVisible();
	await mockServiceDetail(page, open, live);
	await page.reload();
	await page.getByRole('button', { name: 'More for shop/api' }).click();
	await expect(page.getByRole('button', { name: 'Lock deploys…' })).toBeVisible();
});

test("An administrator's rollback of a locked service says that the lock stays", async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServiceDetail(page, locked, live);
	await page.goto(`${server.baseURL}/services/shop/api/deploys`);
	await page.getByRole('button', { name: 'Roll back to #1' }).click();
	await expect(page.getByRole('dialog')).toContainText('This service is locked. Your rollback goes live, and the lock stays on.');
});

test('The list of services and the project mark a locked service with the word Locked', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockServices(page, [locked]);
	await page.goto(`${server.baseURL}/services`);
	await expect(page.getByTestId('svc-locked').filter({ visible: true })).toHaveText('Locked');
	await sound(page, 'the list with a locked service');
	await page.goto(`${server.baseURL}/projects/shop`);
	await expect(page.locator('[data-service="api"]')).toContainText('Locked');
	await sound(page, 'a project with a locked service');
});
