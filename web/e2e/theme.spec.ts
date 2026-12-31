import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, test, target } from './fixtures';

// Plan 0020 D3 and D4: the theme switch, its no-flash script under the CSP, and the /settings redirect.

const token = (page: Page, name: string) => page.evaluate((n) => getComputedStyle(document.documentElement).getPropertyValue(n).trim(), name);
const LIGHT_BG = '#fff'; // the built CSS writes #ffffff and #000000 short
const DARK_BG = '#000';

/** The theme is in the account menu at the end of the top bar. */
const openAccount = (page: Page) => page.getByRole('banner').getByRole('button', { name: 'Account menu' }).click();
const group = (page: Page) => page.getByRole('group', { name: 'Theme' });

test.describe('theme switch', () => {
	test.beforeEach(async ({ page }) => {
		// Record the attribute at DOMContentLoaded: a dark frame before the script would show here.
		await page.addInitScript(() => {
			(window as unknown as { __seen: (string | undefined)[] }).__seen = [];
			document.addEventListener('DOMContentLoaded', () => (window as unknown as { __seen: (string | undefined)[] }).__seen.push(document.documentElement.dataset.theme));
		});
	});

	test('System follows the emulated colour scheme; Light and Dark force one and survive a reload with no wrong frame', async ({ page }, info) => {
		test.skip(info.project.name === 'forced-colors', 'forced colours replace the tokens');
		await page.emulateMedia({ colorScheme: 'dark' });
		await page.goto('/');
		await openAccount(page);
		await expect(group(page).getByRole('radio', { name: 'System' })).toBeChecked();
		expect(await token(page, '--bg')).toBe(DARK_BG);

		await group(page).locator('label').filter({ has: page.getByRole('radio', { name: 'Light', exact: true }) }).click();
		await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
		expect(await token(page, '--bg')).toBe(LIGHT_BG);
		expect(await page.evaluate(() => localStorage.getItem('sd-theme'))).toBe('light');

		await page.reload();
		expect(await page.evaluate(() => (window as unknown as { __seen: string[] }).__seen)).toEqual(['light']);
		expect(await token(page, '--bg')).toBe(LIGHT_BG);
		await openAccount(page);
		await expect(group(page).getByRole('radio', { name: 'Light' })).toBeChecked();
		await expectNoAxeViolations(page, 'Overview, Light on a dark system');

		await page.emulateMedia({ colorScheme: 'light' });
		await group(page).locator('label').filter({ has: page.getByRole('radio', { name: 'Dark', exact: true }) }).click();
		await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
		expect(await token(page, '--bg')).toBe(DARK_BG);
		await page.reload();
		expect(await page.evaluate(() => (window as unknown as { __seen: string[] }).__seen)).toEqual(['dark']);
		expect(await token(page, '--bg')).toBe(DARK_BG);
		await expect(page.getByRole('heading', { level: 1 })).toBeVisible(); // the page has rendered after the reload
		await expectNoAxeViolations(page, 'Overview, Dark on a light system');

		await openAccount(page);
		await group(page).locator('label').filter({ has: page.getByRole('radio', { name: 'System', exact: true }) }).click();
		await expect(page.locator('html')).not.toHaveAttribute('data-theme', /.+/);
		expect(await page.evaluate(() => localStorage.getItem('sd-theme'))).toBeNull();
		expect(await token(page, '--bg')).toBe(LIGHT_BG);
		await page.reload();
		expect(await page.evaluate(() => (window as unknown as { __seen: unknown[] }).__seen)).toEqual([undefined]);
	});

	test('blocked storage: the choice applies to the page and nothing throws', async ({ page }, info) => {
		test.skip(info.project.name === 'forced-colors', 'forced colours replace the tokens');
		const errors: string[] = [];
		page.on('pageerror', (e) => errors.push(e.message));
		await page.addInitScript(() => {
			const boom = () => {
				throw new DOMException('blocked', 'SecurityError');
			};
			Storage.prototype.getItem = boom;
			Storage.prototype.setItem = boom;
			Storage.prototype.removeItem = boom;
		});
		await page.emulateMedia({ colorScheme: 'light' });
		await page.goto('/');
		await openAccount(page);
		await group(page).locator('label').filter({ has: page.getByRole('radio', { name: 'Dark', exact: true }) }).click();
		expect(await token(page, '--bg')).toBe(DARK_BG);
		expect(errors).toEqual([]);
	});

	test('blocked storage: the signed-out and sign-in screens work and nothing throws', async ({ page }) => {
		const errors: string[] = [];
		page.on('pageerror', (e) => errors.push(e.message));
		page.on('console', (m) => m.type() === 'error' && m.text().includes('SecurityError') && errors.push(m.text()));
		await page.addInitScript(() => {
			const boom = () => {
				throw new DOMException('blocked', 'SecurityError');
			};
			Storage.prototype.getItem = boom;
			Storage.prototype.setItem = boom;
			Storage.prototype.removeItem = boom;
		});
		await page.context().clearCookies();
		await page.goto('/signed-out?reason=signed_out');
		await expect(page.getByText('You signed out.')).toBeVisible();
		await page.goto('/login');
		await expect(page.getByLabel('Username')).toBeVisible();
		expect(errors).toEqual([]);
	});

	test('keyboard: arrow keys move through the three choices; each is 44 px; the group is named', async ({ page }) => {
		await page.goto('/');
		await openAccount(page);
		const radios = group(page).getByRole('radio');
		await expect(radios).toHaveCount(3);
		await radios.first().focus();
		await page.keyboard.press('ArrowRight');
		await expect(group(page).getByRole('radio', { name: 'Light' })).toBeChecked();
		await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
		await page.keyboard.press('ArrowRight');
		await expect(group(page).getByRole('radio', { name: 'Dark' })).toBeChecked();
		for (const label of await group(page).locator('label').all()) {
			const box = await label.boundingBox();
			expect(box!.height).toBeGreaterThanOrEqual(target(page) - 0.5);
			expect(box!.width).toBeGreaterThanOrEqual(target(page) - 0.5);
		}
	});

	test('forced colours: the chosen part keeps a visible border', async ({ page }, info) => {
		test.skip(info.project.name !== 'forced-colors', 'forced colours only');
		await page.goto('/');
		await openAccount(page);
		const on = group(page).locator('label.on');
		expect(await on.evaluate((el) => getComputedStyle(el).borderTopWidth)).toBe('2px');
	});
});

test.describe('CSP and the theme script', () => {
	test('index.html has two inline scripts, the CSP lists two hashes, and nothing is blocked in light, dark or System', async ({ page, request }) => {
		const res = await request.get('/');
		const html = await res.text();
		const inline = [...html.matchAll(/<script(?![^>]*\ssrc=)[^>]*>/gi)].length;
		const csp = res.headers()['content-security-policy'] ?? '';
		const hashes = csp.match(/'sha256-[^']+'/g) ?? [];
		expect(inline).toBe(2);
		expect(hashes).toHaveLength(2);
		for (const theme of ['light', 'dark', null]) {
			await page.addInitScript((t) => {
				const w = window as unknown as { __csp: string[] };
				w.__csp = [];
				document.addEventListener('securitypolicyviolation', (e) => w.__csp.push(e.violatedDirective));
				try {
					if (t) localStorage.setItem('sd-theme', t);
					else localStorage.removeItem('sd-theme');
				} catch {
					/* ignore */
				}
			}, theme);
			await page.goto('/');
			await expect(page.getByRole('heading', { level: 1, name: 'Your projects' })).toBeVisible();
			expect(await page.evaluate(() => (window as unknown as { __csp: string[] }).__csp)).toEqual([]);
			if (theme) await expect(page.locator('html')).toHaveAttribute('data-theme', theme);
		}
	});
});

test.describe('/settings', () => {
	test('opens the Settings home and Back does not loop', async ({ page }) => {
		await page.goto('/');
		await expect(page.getByRole('heading', { level: 1, name: 'Your projects' })).toBeVisible();
		await page.goto('/settings');
		await expect(page).toHaveURL(/\/settings$/);
		await expect(page.getByRole('heading', { level: 1, name: 'Settings' })).toBeVisible();
		// (The root layout moves focus to the h1 on in-app navigation only, never on a first load.)
		await page.goBack();
		await expect(page).toHaveURL(/\/$/);
		await expect(page.getByRole('heading', { level: 1, name: 'Your projects' })).toBeVisible();
	});
});
