import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, test } from './fixtures';
import type { Admin, TestServer } from './server';

// Plan 0047 47-E4: Settings > Devices against the real server. The browser's push interfaces are stood in for, and no
// message is sent: "Send a test" is answered here.
test.use({ storageState: { cookies: [], origins: [] } });

type Browser = { permission?: 'default' | 'denied'; certificate?: boolean; unsupported?: boolean; iphone?: boolean };

async function standIn(page: Page, browser: Browser = {}) {
	await page.addInitScript((b: Browser) => {
		if (b.iphone) Object.defineProperty(navigator, 'userAgent', { value: 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) Safari/604.1' });
		if (b.unsupported) delete (window as { PushManager?: unknown }).PushManager;
		else Object.defineProperty(window, 'PushManager', { value: class {}, configurable: true });
		Object.defineProperty(window, 'Notification', { value: { permission: b.permission ?? 'default', requestPermission: async () => 'granted' }, configurable: true });
		const bytes = (s: string) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0)).buffer;
		const subscription = () => {
			const key = localStorage.getItem('stand-in');
			if (!key) return null;
			return {
				options: { applicationServerKey: bytes(key) },
				toJSON: () => ({
					endpoint: 'https://fcm.googleapis.com/fcm/send/stand-in',
					keys: { p256dh: 'BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4', auth: 'BTBZMqHH6r4Tts7J_aSIgg' }
				}),
				get endpoint() {
					return 'https://fcm.googleapis.com/fcm/send/stand-in';
				},
				unsubscribe: async () => (localStorage.removeItem('stand-in'), true)
			};
		};
		const registration = {
			pushManager: {
				getSubscription: async () => subscription(),
				subscribe: async (o: { applicationServerKey: Uint8Array }) => {
					localStorage.setItem('stand-in', btoa(String.fromCharCode(...o.applicationServerKey)));
					return subscription();
				}
			}
		};
		Object.defineProperty(navigator, 'serviceWorker', {
			configurable: true,
			value: {
				register: async () => {
					if (b.certificate) throw new DOMException('an SSL certificate error occurred', 'SecurityError');
					return registration;
				},
				ready: Promise.resolve(registration),
				getRegistration: async () => registration
			}
		});
	}, browser);
}

async function open(page: Page, server: TestServer, admin: Admin) {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/devices`);
	await expect(page.getByRole('heading', { level: 1, name: 'Devices' })).toBeAttached();
}
const noHScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const held = (page: Page) => page.evaluate(() => localStorage.getItem('stand-in') !== null);
const rows = (server: TestServer) => server.query<{ label: string; show_names: number }>('SELECT label, show_names FROM push_subscriptions');

test('switch on with a fresh code, show names, a test, remove', async ({ page, server, admin }) => {
	await standIn(page);
	await open(page, server, admin);
	const here = page.getByTestId('card-this-device');
	const list = page.getByTestId('card-devices');
	await expect(list).toContainText('No device gets your alerts yet.');
	await expectNoAxeViolations(page, 'devices, none');
	await noHScroll(page);
	await here.getByLabel('Name of this device').fill('My phone');

	// Without the code nothing is stored, and the browser lets its subscription go.
	await expireStepUp(server);
	await here.getByRole('button', { name: 'Switch on' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await step.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Cancelled. Nothing was changed.' })).toBeVisible();
	expect(await held(page)).toBe(false);
	expect(rows(server)).toEqual([]);

	await here.getByRole('button', { name: 'Switch on' }).click();
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Switch on' }).click();
	await expect(here).toContainText('This device gets your alerts.');
	await expect(list).toContainText('My phone (this device), through Google');
	expect(rows(server)).toEqual([{ label: 'My phone', show_names: 0 }]);
	await expectNoAxeViolations(page, 'devices, one');
	await noHScroll(page);

	await list.getByRole('checkbox', { name: /^Show app names/ }).check();
	await expect(page.getByRole('status').filter({ hasText: 'Messages to My phone name the app.' })).toBeVisible();
	expect(rows(server)).toEqual([{ label: 'My phone', show_names: 1 }]);

	await page.route('**/api/v1/actions/push.test', (route) => route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { outcome: 'rejected_key' } }) }));
	await list.getByRole('button', { name: 'Send a test to My phone' }).click();
	await expect(page.getByRole('alert')).toContainText("Check that the server's clock is right");

	await list.getByRole('button', { name: 'Remove My phone' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'Remove device' }).click();
	await expect(list).toContainText('No device gets your alerts yet.');
	await expect(here.getByRole('button', { name: 'Switch on' })).toBeVisible();
	expect(await held(page)).toBe(false);
});

test('a browser whose device the server removed is told', async ({ page, server, admin }) => {
	await standIn(page);
	await open(page, server, admin);
	const here = page.getByTestId('card-this-device');
	await here.getByRole('button', { name: 'Switch on' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(here.getByText('This device gets your alerts.').or(step)).toBeVisible();
	if (await step.isVisible()) {
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Switch on' }).click();
	}
	await expect(here).toContainText('This device gets your alerts.');
	server.sql('DELETE FROM push_subscriptions');
	await page.reload();
	await expect(here).toContainText('ServerDock no longer sends to this browser');
	await expectNoAxeViolations(page, 'devices, removed by the server');
});

for (const [name, browser, words] of [
	['blocked', { permission: 'denied' }, 'Notifications are blocked in your browser for this site.'],
	['unsupported', { unsupported: true }, 'This browser cannot receive alerts.'],
	['an iPhone outside the Home Screen', { iphone: true }, 'Add to Home Screen']
] as [string, Browser, string][]) {
	test(`this device: ${name}`, async ({ page, server, admin }) => {
		await standIn(page, browser);
		await open(page, server, admin);
		const here = page.getByTestId('card-this-device');
		await expect(here).toContainText(words);
		await expect(here.getByRole('button', { name: 'Switch on' })).toHaveCount(0);
		await expectNoAxeViolations(page, `devices, ${name}`);
		await noHScroll(page);
	});
}

test('this device: a certificate the browser does not trust', async ({ page, server, admin }) => {
	await standIn(page, { certificate: true });
	await open(page, server, admin);
	const here = page.getByTestId('card-this-device');
	await here.getByRole('button', { name: 'Switch on' }).click();
	await expect(page.getByRole('alert')).toContainText('does not trust the certificate');
	await expect(here.getByRole('link', { name: 'Set the domain of this panel' })).toBeVisible();
	expect(rows(server)).toEqual([]);
});

test('after a sign-in the server is told which subscription the browser holds, once per page', async ({ page, server, admin }) => {
	await standIn(page);
	await page.addInitScript(() => localStorage.setItem('stand-in', 'AAAA'));
	let confirms = 0;
	page.on('request', (r) => {
		if (r.url().endsWith('/api/v1/actions/push.confirm')) confirms++;
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/`);
	await expect.poll(() => confirms).toBe(1);
	// The page of devices and the shell around it share one call.
	await page.goto(`${server.baseURL}/settings/devices`);
	await expect(page.getByTestId('card-this-device')).toContainText('ServerDock no longer sends to this browser');
	expect(confirms).toBe(2);
});
