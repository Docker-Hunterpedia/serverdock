import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0063 S4: the Uptime page. A test server has no Docker, so it cannot ask an address (its state stays unknown,
// which is what one test looks at); states and history are answered by the test.
test.use({ storageState: { cookies: [], origins: [] } });

const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
const bars = (bad: number[]) => Array.from({ length: 90 }, (_, i) => (bad.includes(i) ? 'd' : i < 6 ? '-' : 'u')).join('');
const check = (name: string, over: object = {}) => ({
	name, kind: 'http', address: `https://${name.toLowerCase().replace(/ /g, '-')}.example.com`, expected: '200-399', interval_s: 60, paused: false,
	state: 'up', state_since: ago(9000), ms: 182, certificate_days: 64, bars: bars([]), uptime_90d: 100, ...over
});
const CHECKS = [
	check('Shop', { service: 'shop/web', project: 'shop', state: 'down', ms: null, reason: 'timeout', reason_text: 'No answer in 10 seconds', bars: bars([89]), uptime_90d: 99.9 }),
	check('API', { certificate_days: 12, address: 'https://api.example.com/a-rather-long-path/that-has-to-wrap/on-a-narrow-screen-health' }),
	check('Database port', { kind: 'tcp', address: 'db1.example.com:5432', state: 'unknown', ms: null, reason: 'server_offline', reason_text: 'The asking server is not connected', certificate_days: undefined, uptime_90d: null, bars: '-'.repeat(90) })
];
const SLOTS = Array.from({ length: 48 }, (_, i) => ({ at: ago((48 - i) * 30), good: 30, failed: 0, ms_avg: i === 20 ? null : 180 + (i % 5) * 9, ms_max: 320 }));

// A state is a mark and a word in one badge. The table and the cards are both in the page; one of them is shown.
const badge = (page: Page, word: string) => page.locator('.badge').filter({ hasText: word, visible: true }).first();

async function fake(page: Page, failing: string[] = []) {
	await page.route(/\/api\/v1\/actions\/uptime\.(list|get)$/, (route) => {
		const name = route.request().url().split('.').pop();
		const asked = (route.request().postDataJSON() ?? {}).name;
		const data = name === 'list' ? { checks: CHECKS, servers_failing: failing }
			: { check: CHECKS.find((c) => c.name === asked) ?? CHECKS[0], slots: SLOTS, days: [], outages: [{ started: ago(12), seconds: 720, reason_text: 'No answer in 10 seconds' }] };
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
}

test.describe('Uptime', () => {
	test('states are words, a down check is said at the top, and the page fits', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // a test server has no Docker
		await fake(page, ['']);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/uptime`);
		await expect(page.getByRole('heading', { name: 'Uptime checks', level: 1 })).toBeVisible();
		await expect(page.getByText('Shop is down.')).toBeVisible();
		await expect(page.getByText('All checks from this server fail.')).toBeVisible();
		await expect(page.getByText('If this server is down, ServerDock cannot tell you')).toBeVisible();
		await expect(page.getByText('This server checks itself.')).toBeVisible();
		for (const word of ['Down', 'Up', 'Unknown']) await expect(badge(page, word)).toBeVisible();
		await expect(page.getByRole('img', { name: /^Shop: 1 day with an outage, data for 84 days of 90$/ })).toBeVisible();
		await expect(page.getByRole('img', { name: /^Database port: No data yet$/ })).toBeVisible();
		await expect(page.getByRole('img', { name: /^Answer time over 24 hours/ })).toBeVisible();
		await expect(page.getByText('Not ended, since')).toBeVisible();
		await expect(page.getByRole('link', { name: /Guide/ }).first()).toHaveAttribute('href', /\/docs\/guides\/uptime-checks\/$/);
		await noScroll(page);
		await expectNoAxeViolations(page, 'the uptime page');

		// Choosing another check moves the focus to its heading.
		await page.getByRole('button', { name: 'API', exact: true }).focus();
		await page.keyboard.press('Enter');
		await expect(page.getByRole('heading', { name: 'API', level: 2 })).toBeFocused();
	});

	test('add by keyboard, test, pause and remove, against the real actions', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/uptime`);
		await expect(page.getByText('No check yet.')).toBeVisible();
		await page.getByRole('button', { name: 'Add check…' }).focus();
		await page.keyboard.press('Enter');
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Add check' }).click();
		await expect(dlg.getByText('Give the check a name.')).toBeVisible();
		await expect(dlg.getByLabel('Name')).toBeFocused();
		await dlg.getByLabel('Name').fill('Shop');
		await dlg.getByLabel('Address', { exact: true }).fill('https://user:pw@shop.example.com');
		await dlg.getByRole('button', { name: 'Add check' }).click();
		await expect(dlg.getByRole('alert')).toContainText('no user name, password');
		await dlg.getByLabel('Address', { exact: true }).fill('https://shop.example.com/health');
		await expectNoAxeViolations(page, 'the add dialog');
		await dlg.getByRole('button', { name: 'Test now' }).click();
		await expect(dlg.getByRole('status')).toContainText('Nothing was saved.');
		await dlg.getByRole('button', { name: 'Add check' }).click();
		await expect(dlg).toBeHidden();
		await expect(page.getByText('Its state is unknown until the first answer.')).toBeVisible();
		await expect(badge(page, 'Unknown')).toBeVisible();
		await noScroll(page);

		const menu = page.getByRole('button', { name: 'Actions for Shop' });
		await menu.click();
		await page.getByRole('button', { name: 'Pause', exact: true }).click();
		await expect(badge(page, 'Paused')).toBeVisible();
		await menu.click();
		await page.getByRole('button', { name: 'Remove', exact: true }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Remove “Shop”' }).click();
		await expect(page.getByText('No check yet.')).toBeVisible();
	});

	test('an app shows the checks of its address', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page);
		await signIn(page, server, admin);
		await callAction(page, server, 'services.create', { project: 'shop', name: 'web', image_ref: 'nginx:1.27', container_port: 80 });
		await page.goto(`${server.baseURL}/services/shop/web`);
		const card = page.getByTestId('card-uptime');
		await expect(card.getByRole('link', { name: 'Shop' })).toHaveAttribute('href', '/uptime');
		await expect(card).toContainText('Down');
		await expect(card).toContainText('90 days: 99.90 %');
		await noScroll(page);
	});
});
