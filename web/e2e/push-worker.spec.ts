import { chromium } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0047 47-E2: the service worker in a real browser. A browser registers one only on a certificate it trusts, so
// this file's browser is started to take the panel's own.
test.use({
	launchOptions: { args: ['--ignore-certificate-errors'], ...(process.env.E2E_CHROMIUM ? { executablePath: process.env.E2E_CHROMIUM } : {}) },
	storageState: { cookies: [], origins: [] }
});

// Before the browser starts: WebKit does not start with a flag it does not know.
test.skip(({ browserName }) => browserName !== chromium.name(), 'the certificate flag is Chromium');

test('it keeps three files and answers a page load with the offline page when the panel is gone', async ({ page, server, admin, allow5xx }) => {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await page.evaluate(async () => {
		await navigator.serviceWorker.register('/sw.js');
		await navigator.serviceWorker.ready;
	});
	const kept = () =>
		page.evaluate(async () => {
			const paths: string[] = [];
			for (const name of await caches.keys()) for (const r of await (await caches.open(name)).keys()) paths.push(new URL(r.url).pathname);
			return paths.sort();
		});
	await expect.poll(kept).toEqual(['/icon-192.png', '/offline.css', '/offline.html']);
	// Pages and API answers go through the worker and none is kept.
	await page.reload();
	await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
	expect(await kept()).toEqual(['/icon-192.png', '/offline.css', '/offline.html']);

	await page.waitForLoadState('networkidle');
	allow5xx(); // a call of the page that is under way may meet the stopping server
	await server.stop();
	await page.goto(`${server.baseURL}/services`);
	await expect(page.getByRole('heading', { level: 1, name: 'The panel cannot be reached' })).toBeVisible();
	await expect(page.getByText('This does not mean that your apps are down.')).toBeVisible();
	await expect(page.locator('img')).toHaveJSProperty('complete', true);
	expect(await page.locator('img').evaluate((i: HTMLImageElement) => i.naturalWidth)).toBeGreaterThan(0);
	await expectNoAxeViolations(page, 'the offline page');
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
});
