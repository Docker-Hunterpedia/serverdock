import { expect, signIn, test } from './fixtures';
import { mockAction, mockServices, serviceFixture } from './seed';

// Plan 0020 item 13: a control you can use shows a pointer; one that is off does not.
test.use({ storageState: { cookies: [], origins: [] } });

const cursor = (l: import('@playwright/test').Locator) => l.evaluate((el) => getComputedStyle(el).cursor);

test('usable controls show a pointer, disabled ones do not', async ({ page, server, admin }, testInfo) => {
	test.skip(testInfo.project.name !== 'desktop', 'one project is enough');
	await mockServices(page, [serviceFixture({ project: 'shop', name: 'web' })]);
	await signIn(page, server, admin);

	await page.goto(`${server.baseURL}/databases/new`);
	const engine = page.getByRole('radio', { name: 'PostgreSQL' });
	expect(await cursor(engine)).toBe('pointer');
	expect(await cursor(page.locator('label.eng').first())).toBe('pointer');
	const start = page.getByRole('checkbox', { name: /Start it now/ });
	expect(await cursor(start)).toBe('pointer');
	expect(await cursor(page.locator('label.chk', { hasText: 'Start it now' }))).toBe('pointer');

	await page.goto(`${server.baseURL}/services`);
	expect(await cursor(page.locator('details[data-project="shop"] summary'))).toBe('pointer');

	await page.goto(`${server.baseURL}/settings/security/tokens`);
	await page.getByRole('button', { name: /Create a token/ }).click();
	await expect(page.getByRole('dialog')).toBeVisible();
	expect(await cursor(page.locator('select').first())).toBe('pointer');
	await page.keyboard.press('Escape');

	// the theme switch, in the account menu
	await page.getByRole('button', { name: 'Account menu' }).click();
	expect(await cursor(page.getByRole('radio', { name: 'Dark' }))).toBe('pointer');

	// an aria-disabled button and a disabled input
	await page.goto(`${server.baseURL}/databases/new`);
	await page.evaluate(() => {
		const b = document.createElement('button');
		b.id = 'x-ad';
		b.setAttribute('aria-disabled', 'true');
		b.textContent = 'x';
		const i = document.createElement('input');
		i.id = 'x-dis';
		i.disabled = true;
		document.body.append(b, i);
	});
	expect(await cursor(page.locator('#x-ad'))).toBe('not-allowed');
	expect(await cursor(page.locator('#x-dis'))).toBe('not-allowed');
	void mockAction;
});
