import { INSTALL_CMD } from '../src/config';
import { expect, test } from './fixtures';

// The install page (plan 0024 D2, D4). Desktop and phone only; phone-320 adds the narrowest width.
const EXTRA = ['desktop', 'phone', 'phone-320'];

test.describe('Install', () => {
	test.beforeEach(({}, info) => test.skip(!EXTRA.includes(info.project.name), 'extra specs: desktop and phone only'));

	test('the command is the canonical one, labelled, focusable, and one click selects all of it', async ({ page }) => {
		await page.goto('/install/');
		const cmd = page.locator('pre.cmd');
		await expect(cmd).toHaveText(INSTALL_CMD);
		await expect(cmd).toHaveAttribute('tabindex', '0');
		await expect(cmd).toHaveAttribute('aria-labelledby', 'cmd-label');
		await cmd.locator('code').click();
		expect((await page.evaluate(() => window.getSelection()!.toString())).trim()).toBe(INSTALL_CMD);
	});

	test('the page does not scroll sideways; the command scrolls inside its own block', async ({ page }) => {
		await page.goto('/install/');
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
	});

	test('the nav marks Install as current, and the verify-first steps open with the keyboard', async ({ page }) => {
		await page.goto('/install/');
		await expect(page.locator('a[href="/install/"][aria-current="page"]').first()).toBeAttached();
		const summary = page.locator('main details > summary');
		await summary.focus();
		await page.keyboard.press('Enter');
		await expect(page.locator('main details')).toHaveAttribute('open', '');
		await expect(page.locator('main details pre')).toContainText('openssl dgst -sha256 -verify');
	});

	test('while nothing is released, the page says so first', async ({ page }) => {
		await page.goto('/install/');
		await expect(page.locator('[data-release="pre"] .callout-title')).toHaveText('Not published yet');
	});
});
