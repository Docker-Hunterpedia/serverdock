import type { Page } from '@playwright/test';
import { callAction, expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0063 S8: status pages, against the real actions. A test server has no embedded proxy, so a page cannot get a
// domain or be published there; publishing is answered by the test where it is looked at.
test.use({ storageState: { cookies: [], origins: [] } });

const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('Status pages', () => {
	test('make a page by keyboard, preview it in a sandbox, write an incident and plan work', async ({ page, server, admin, allow5xx }) => {
		allow5xx(); // a test server has no Docker
		await signIn(page, server, admin);
		await callAction(page, server, 'uptime.create', { name: 'shop-web-internal', kind: 'http', address: 'https://shop.example.com/health?token=t0ken-sentinel', interval_s: 60 });
		const broken: string[] = [];
		page.on('console', (m) => {
			if (/Content Security Policy/i.test(m.text())) broken.push(m.text());
		});
		await page.goto(`${server.baseURL}/status-pages`);
		await expect(page.getByRole('heading', { name: 'Status pages', level: 1 })).toBeVisible();
		await expect(page.getByText('No status page yet.')).toBeVisible();
		await expect(page.getByRole('link', { name: /Guide/ }).first()).toHaveAttribute('href', /\/docs\/guides\/status-page\/$/);

		await page.getByRole('button', { name: 'New status page…' }).focus();
		await page.keyboard.press('Enter');
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Make the page' }).click();
		await expect(dlg.getByText('Give the page a title.')).toBeVisible();
		await dlg.getByLabel('Title').fill('Example status');
		await dlg.getByRole('button', { name: 'Make the page' }).click();
		await expect(dlg).toBeHidden();
		await expect(page.getByText('Made the page.')).toBeVisible();

		await page.getByLabel('Show shop-web-internal on the page').check();
		await page.getByLabel('Name visitors read').fill('Web shop <b>&');
		await page.getByRole('button', { name: 'Save the page' }).click();
		await expect(page.getByText('Saved.', { exact: true })).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the status page editor');

		await page.getByRole('button', { name: 'Preview' }).click();
		const frame = page.locator('iframe[title="Preview of the status page"]');
		await expect(frame).toHaveAttribute('sandbox', '');
		const inside = page.frameLocator('iframe[title="Preview of the status page"]');
		await expect(inside.getByRole('heading', { name: 'Example status', level: 1 })).toBeVisible();
		await expect(inside.getByRole('heading', { name: 'Web shop <b>&', level: 3 })).toBeVisible();
		await expect(inside.getByText('Some states are not known')).toBeVisible();
		await expect(inside.locator('body')).not.toContainText('shop.example.com');
		await expect(inside.locator('body')).not.toContainText('shop-web-internal');
		// The panel's policy allows the page's one style sheet: it is applied.
		expect(await inside.locator('main').evaluate((e) => getComputedStyle(e).maxWidth)).toBe('704px');
		expect(broken).toEqual([]);

		await page.getByRole('button', { name: 'Write an incident…' }).click();
		await dlg.getByLabel('Title').fill('Slow checkout');
		await dlg.getByLabel('Web shop <b>&').check();
		await dlg.getByLabel('Message for visitors').fill('We are looking into it.');
		await expectNoAxeViolations(page, 'the incident dialog');
		await dlg.getByRole('button', { name: 'Save the message' }).click();
		await expect(page.getByText('Wrote the incident.')).toBeVisible();
		await page.getByRole('button', { name: 'Add a message to Slow checkout' }).click();
		await dlg.getByLabel('Stage').selectOption('resolved');
		await dlg.getByLabel('Message for visitors').fill('Fixed.');
		await dlg.getByRole('button', { name: 'Save the message' }).click();
		await expect(page.getByText('Added the message.')).toBeVisible();

		await page.getByRole('button', { name: 'Plan work…' }).click();
		const soon = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString().slice(0, 16);
		await dlg.getByLabel('Title').fill('Database upgrade');
		await dlg.getByLabel('Starts (your time)').fill(soon(48));
		await dlg.getByLabel('Ends (your time)').fill(soon(49));
		await dlg.getByLabel('Web shop <b>&').check();
		await dlg.getByRole('button', { name: 'Plan the work' }).click();
		await expect(page.getByText('Planned the work.')).toBeVisible();
		await noScroll(page);

		await page.getByRole('button', { name: 'Remove the page…' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Remove “Example status”' }).click();
		await expect(page.getByText('No status page yet.')).toBeVisible();
	});

	test('publishing lists what everybody will see, and a new item is confirmed', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const one = { id: 1, title: 'Example status', zone: 'UTC', published: false, indexable: false, domain: 'status.example.com',
			checks: [{ check: 'shop', name: 'Web shop', state: 'up', address: 'https://shop.example.com' }], public: ['Web shop'] };
		const sent: { name: string; body: Record<string, unknown> }[] = [];
		await page.route(/\/api\/v1\/actions\/status_pages\.\w+$/, (route) => {
			const name = route.request().url().split('.').pop() as string;
			const body = route.request().postDataJSON() ?? {};
			if (name === 'publish') one.published = body.published;
			if (name === 'publish' || name === 'save') sent.push({ name, body });
			const data = name === 'list' ? { pages: [one], checks: [{ name: 'shop', address: 'https://shop.example.com' }] } : name === 'get' ? one : { id: 1 };
			return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/status-pages`);
		await page.getByRole('button', { name: 'Example status' }).click();
		await expect(page.getByRole('heading', { name: 'Example status', level: 2 })).toBeFocused();
		await page.getByRole('button', { name: 'Publish…' }).click();
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText('Anyone on the internet');
		await expect(dlg).toContainText('Web shop');
		await dlg.getByRole('button', { name: 'Publish “Example status”' }).click();
		await expect(page.getByRole('button', { name: 'Unpublish' })).toBeVisible();
		expect(sent[0]).toEqual({ name: 'publish', body: { id: 1, published: true, public: ['Web shop'] } });

		await page.getByLabel(/Also show its address/).check();
		await page.getByRole('button', { name: 'Save the page' }).click();
		await expect(dlg).toContainText('Web shop: https://shop.example.com');
		await dlg.getByRole('button', { name: 'Cancel' }).click();
		expect(sent).toHaveLength(1);
		await page.getByRole('button', { name: 'Save the page' }).click();
		await dlg.getByRole('button', { name: 'Save and make public' }).click();
		await expect.poll(() => sent.length).toBe(2);
		expect(sent[1].body.public).toEqual(['Web shop: https://shop.example.com']);
		await noScroll(page);
	});
});
