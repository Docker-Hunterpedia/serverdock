import type { Page } from '@playwright/test';
import { expect, expireStepUp, nextCode, signIn, test } from './fixtures';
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
		await expect(form).toContainText('No code was entered, so nothing was deployed.');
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
