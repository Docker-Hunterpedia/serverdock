import { expect, expectNoAxeViolations, nextCode, signIn, test } from './fixtures';
import { mockAction } from './domains-helpers';
import { seedService } from './seed';

// Plan 0011 steps 2 to 4 (M8): Settings > Notifications, Settings > Housekeeping, the service's Logs tab and the
// Image updates card. The server's own answers (sends, cleanup rules, search, the WebSocket gate) are tested in Go;
// here the actions are faked and the UI is what is under test.
test.use({ storageState: { cookies: [], origins: [] } });

/** No sideways page scroll at any width (320 px included). */
const noSideScroll = async (page: import('@playwright/test').Page) =>
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

const CH = {
	name: 'ops',
	kind: 'webhook',
	enabled: true,
	settings: { host: 'hooks.example.com' },
	has_secret: true,
	updated_at: '2026-12-10T10:00:00Z'
};
const ALERT = {
	kind: 'deploy_failed',
	service: 'shop/api',
	title: 'Deploy failed: shop/api',
	detail: 'Deploy #3 of shop/api failed at the health stage.',
	first_at: '2026-12-10T09:00:00Z',
	last_at: '2026-12-10T09:30:00Z',
	count: 3,
	needs_action: true,
	handled: false,
	last_sent_at: '2026-12-10T09:00:00Z',
	suppressed: 2
};

test('notifications: channels, add a webhook, send a test, recent alerts; axe', async ({ page, server, admin }) => {
	let channels: unknown[] = [];
	let setBody: Record<string, unknown> | undefined;
	await page.route('**/api/v1/actions/notify.list', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { channels } }) }));
	await mockAction(page, 'alerts.recent', { alerts: [ALERT] });
	await page.route('**/api/v1/actions/notify.set', (r) => {
		setBody = r.request().postDataJSON();
		channels = [CH];
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { channel: CH, notice: 'Saved. Use Send test to check it.' } }) });
	});
	await mockAction(page, 'notify.test', { name: 'ops', delivered: false, error: 'the webhook answered HTTP 401' });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	await expect(page.getByRole('heading', { level: 1, name: 'Notifications' })).toBeVisible();
	await expect(page.getByText('No channels yet.')).toBeVisible();
	const recent = page.getByTestId('recent-alerts');
	await expect(recent.getByText('Deploy failed: shop/api').filter({ visible: true }).first()).toBeVisible();
	await expect(recent.getByText('2 more not sent (at most one an hour)').filter({ visible: true }).first()).toBeVisible();
	await expectNoAxeViolations(page, 'notifications, empty');

	await page.getByRole('button', { name: 'Add channel' }).click();
	const add = page.getByRole('dialog', { name: 'Add a channel' });
	await expect(add).toBeVisible();
	await add.getByRole('button', { name: 'Add channel' }).click(); // submit with nothing typed
	await expect(add.getByRole('alert').filter({ hasText: 'problems. Nothing was saved.' })).toBeFocused();
	expect(setBody).toBeUndefined();
	await add.getByLabel('Name', { exact: true }).fill('ops');
	await add.getByLabel('Webhook URL').fill('https://hooks.example.com/x/secret');
	await add.getByLabel('Signing key').fill('a-long-signing-key-1234');
	await expectNoAxeViolations(page, 'notifications, add form');
	await add.getByRole('button', { name: 'Add channel' }).click();
	await expect(page.getByText('Added ops.')).toBeVisible();
	expect(setBody).toMatchObject({ name: 'ops', kind: 'webhook', url: 'https://hooks.example.com/x/secret', signing_key: 'a-long-signing-key-1234' });
	const table = page.getByTestId('channels');
	await expect(table.getByText('POST to hooks.example.com').filter({ visible: true }).first()).toBeVisible();
	// The secret is never shown back.
	await expect(page.getByText('a-long-signing-key-1234')).toHaveCount(0);
	await table.getByRole('button', { name: 'Send test to ops' }).filter({ visible: true }).first().click();
	await expect(page.getByRole('alert').filter({ hasText: 'The test to ops was not delivered: the webhook answered HTTP 401' })).toBeVisible();
	await expectNoAxeViolations(page, 'notifications, with a channel');
	await noSideScroll(page);
});

// Real-host findings B5 / U14: the Sent column says what became of each alert's last send, in sentence case, and a
// channel says when it was last tried and last delivered.
test('notifications: the Sent column says what became of each alert, and channels their last send', async ({ page, server, admin }) => {
	const at = { needs_action: true, handled: false, first_at: '2026-12-11T10:00:00Z', last_at: '2026-12-11T10:53:00Z', count: 1, suppressed: 0 };
	await mockAction(page, 'notify.list', {
		channels: [
			{ ...CH, name: 'tg', kind: 'telegram', settings: { chat_id: '-100123' }, last_attempt_at: '2026-12-11T10:53:00Z', last_sent_at: '2026-12-11T10:53:00Z' },
			{ ...CH, name: 'ops', last_attempt_at: '2026-12-11T10:40:00Z', last_sent_at: '2026-12-10T08:00:00Z', last_error: 'the webhook answered HTTP 500' },
			{ ...CH, name: 'spare' }
		]
	});
	await mockAction(page, 'alerts.recent', {
		alerts: [
			{ ...at, kind: 'deploy_failed', title: 'Deploy failed: shop/api', send_state: 'sent', last_sent_at: '2026-12-11T10:53:00Z', sent_to: ['tg'], send_error: 'ops: the webhook answered HTTP 500' },
			{ ...at, kind: 'disk_low', title: 'Disk space low', send_state: 'no_channels' },
			{ ...at, kind: 'cert_expiring', title: 'Certificate expiring', send_state: 'failed', send_error: 'ops: the webhook answered HTTP 500', last_sent_at: '2026-12-10T08:00:00Z' },
			{ ...at, kind: 'high_cpu', title: 'High CPU', send_state: 'capped' },
			{ ...at, kind: 'high_memory', title: 'High memory' }
		]
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	const recent = page.getByTestId('recent-alerts');
	const row = (title: string) => recent.locator('[data-row]:visible').filter({ hasText: title });
	await expect(row('Deploy failed: shop/api')).toContainText('Sent 2026-12-11 10:53 UTC to tg');
	await expect(row('Deploy failed: shop/api')).toContainText('Not delivered to ops: the webhook answered HTTP 500');
	await expect(row('Disk space low')).toContainText('Not sent: no channel covers it');
	await expect(row('Certificate expiring')).toContainText('Failed: ops: the webhook answered HTTP 500');
	await expect(row('Certificate expiring')).toContainText('Last sent 2026-12-10 08:00 UTC.');
	await expect(row('High CPU')).toContainText('Not sent: the limit of 30 alerts an hour was reached');
	await expect(row('High memory')).toContainText('Not sent');
	await expect(recent.getByText('not sent', { exact: true })).toHaveCount(0); // sentence case only
	const channels = page.getByTestId('channels');
	const ch = (name: string) => channels.locator('[data-row]:visible').filter({ hasText: name });
	await expect(ch('tg')).toContainText('Delivered 2026-12-11 10:53 UTC');
	await expect(ch('ops')).toContainText('Failed 2026-12-11 10:40 UTC');
	await expect(ch('ops')).toContainText('Last delivered 2026-12-10 08:00 UTC');
	await expect(ch('spare')).toContainText('Never');
	await expectNoAxeViolations(page, 'notifications, delivery outcomes');
	await noSideScroll(page);
});

const PREVIEW = {
	images: [{ id: 'sha256:' + 'a'.repeat(64), refs: ['shop/api:v1'], size: 52428800, created: '2026-11-01T10:00:00Z' }],
	images_bytes: 52428800,
	kept: 4,
	summary: '1 old image, up to 50 MiB would be removed.'
};
const DISK_UNREAD = { sampled_at: '2026-12-11T10:53:00Z', complete: true, rows: [], other: { unknown_reason: 'Not worked out: the disk could not be read' } };
const HK = { auto_cleanup: true, update_check: true, auto_update: { policies: 0, paused: 0, due: 0 }, last_run_ok: true, schedule: 'Once a day, about an hour after the server starts and then every 24 hours' };

test('housekeeping: preview, clean up with a typed confirmation, settings; axe', async ({ page, server, admin }) => {
	let confirm: string | null = null;
	let setBody: Record<string, unknown> | undefined;
	await mockAction(page, 'housekeeping.status', HK);
	await mockAction(page, 'cleanup.preview', PREVIEW);
	await mockAction(page, 'housekeeping.disk', DISK_UNREAD);
	await page.route('**/api/v1/actions/cleanup.run', (r) => {
		confirm = r.request().headers()['sd-confirm'] ?? null;
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { ...PREVIEW, summary: '1 image removed (up to 50 MiB).' } }) });
	});
	await page.route('**/api/v1/actions/housekeeping.set', (r) => {
		setBody = r.request().postDataJSON();
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { ...HK, auto_cleanup: false } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/housekeeping`);
	const card = page.getByTestId('cleanup');
	await expect(card.getByTestId('cleanup-summary')).toHaveText(PREVIEW.summary);
	await expect(card.getByText('shop/api:v1').filter({ visible: true }).first()).toBeVisible();
	await expect(card.getByText('50 MiB').filter({ visible: true }).first()).toBeVisible();
	await expectNoAxeViolations(page, 'housekeeping');
	await noSideScroll(page);
	await card.getByRole('button', { name: 'Clean up now' }).click();
	const dlg = page.getByRole('dialog', { name: 'Clean up the disk now?' });
	await expect(dlg).toBeVisible();
	await expectNoAxeViolations(page, 'housekeeping, confirm dialog');
	await dlg.getByLabel('Type images to confirm').fill('images');
	await dlg.getByRole('button', { name: 'Clean up' }).click();
	await expect(page.getByText('Done: 1 image removed (up to 50 MiB).')).toBeVisible();
	expect(confirm).toBe('images');
	await page.getByLabel('Clean up the disk automatically').uncheck();
	await page.getByRole('button', { name: 'Save', exact: true }).click();
	await expect(page.getByText('Saved. Automatic cleanup is off; the update check is on.')).toBeVisible();
	expect(setBody).toEqual({ auto_cleanup: false, update_check: true });
});

test('housekeeping: a preview that cannot be read says unknown, never 0', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	await mockAction(page, 'housekeeping.status', HK);
	await mockAction(page, 'housekeeping.disk', DISK_UNREAD);
	await mockAction(page, 'cleanup.preview', { error: { code: 'unavailable', message: 'the image list could not be read from Docker', request_id: 'r' } }, 503);
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/housekeeping`);
	await expect(page.getByText('Unknown: the preview could not be read. the image list could not be read from Docker')).toBeVisible();
	await expect(page.getByRole('button', { name: 'Clean up now' })).toHaveCount(0);
});

function seedLive(server: Parameters<typeof seedService>[0]) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
}

test('logs: nothing is read until Start; live lines arrive; search; axe', async ({ page, server, admin }) => {
	seedLive(server);
	let opened = 0;
	await page.routeWebSocket(/\/logs\/live/, (ws) => {
		opened++;
		ws.send('GET / 200\nGET /health 200\n');
		setTimeout(() => ws.send('a third line\n'), 100);
	});
	let searchBody: Record<string, unknown> | undefined;
	await page.route('**/api/v1/actions/logs.search', (r) => {
		searchBody = r.request().postDataJSON();
		return r.fulfill({
			contentType: 'application/json',
			body: JSON.stringify({ data: { matches: [{ service: 'shop/api', line: 'ERROR db down' }], services: [{ service: 'shop/api', searched: 120 }], truncated: false } })
		});
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api/logs`);
	await expect(page.getByRole('heading', { level: 2, name: 'Live output' })).toBeVisible();
	await expect(page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Logs' })).toHaveAttribute('aria-current', 'true');
	await expect(page.getByRole('navigation', { name: 'Logs pages' }).getByRole('link', { name: 'Logs' })).toHaveAttribute('aria-current', 'page');
	await page.waitForTimeout(500);
	expect(opened, 'no stream before Start').toBe(0);
	await expectNoAxeViolations(page, 'logs, idle');
	await expect(page.getByLabel('Follow the newest line')).toBeChecked();
	await page.getByRole('button', { name: 'Start live output' }).click();
	// One button: its words switch and focus stays on it.
	await expect(page.getByTestId('live-toggle')).toHaveText('Stop live output');
	await expect(page.getByTestId('live-toggle')).toBeFocused();
	const out = page.getByTestId('live-output');
	await expect(out).toHaveAttribute('role', 'group');
	await expect(out).toContainText('GET /health 200');
	await expect(out).toContainText('a third line');
	await expect(page.getByTestId('live-status')).toContainText('Showing the live output of shop/api');
	await page.getByRole('button', { name: 'Stop live output' }).click();
	await expect(page.getByTestId('live-status')).toHaveText('Stopped. Nothing is read now.');
	await expect(page.getByTestId('live-toggle')).toBeFocused();
	await page.getByTestId('live-skip').focus();
	await page.keyboard.press('Enter');
	await expect(page.locator('#live-after')).toBeFocused();
	await page.getByLabel('Look for').fill('error');
	await page.getByRole('button', { name: 'Search', exact: true }).click();
	await expect(page.getByTestId('search-status')).toHaveText('1 matching line in 1 service.');
	await expect(page.getByTestId('log-search').getByText('ERROR db down').filter({ visible: true }).first()).toBeVisible();
	expect(searchBody).toMatchObject({ query: 'error', literal: true, tail: 1000, services: ['shop/api'] });
	await expectNoAxeViolations(page, 'logs, with output and results');
	await noSideScroll(page);
});

test('image updates: an available update is said in words; Check now asks again', async ({ page, server, admin }) => {
	seedLive(server);
	await mockAction(page, 'updates.list', {
		services: [{ service: 'shop/api', image_ref: 'shop/api:v1', state: 'available', checked_at: '2026-12-10T08:00:00Z', detail: 'the tag now points at a newer image; redeploy to use it (ServerDock never updates by itself)' }]
	});
	let checks = 0;
	await page.route('**/api/v1/actions/updates.check', (r) => {
		checks++;
		return r.fulfill({ contentType: 'application/json', body: JSON.stringify({ data: { services: [{ service: 'shop/api', image_ref: 'shop/api:v1', state: 'up_to_date', checked_at: '2026-12-10T12:00:00Z', detail: '' }] } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/shop/api`);
	const card = page.getByTestId('update-card');
	await expect(card.getByText('Update available')).toBeVisible();
	await expectNoAxeViolations(page, 'service page with an update');
	await card.getByRole('button', { name: 'Check now' }).click();
	await expect(card.getByText('Checked: Up to date.')).toBeVisible();
	expect(checks).toBe(1);
});

// Plan 0018 N-3, N-4: channel writes need a fresh two-factor code; a removal says it first announces itself.
test('notifications: saving asks for a fresh code, says it may take 10 s, and a 409 reloads; digest and ShieldDock words', async ({ page, server, admin }) => {
	let sets = 0;
	const at = { needs_action: false, handled: true, first_at: '2026-12-11T10:00:00Z', last_at: '2026-12-11T10:53:00Z', count: 1, suppressed: 0 };
	await mockAction(page, 'notify.list', { channels: [CH] });
	await mockAction(page, 'alerts.recent', { alerts: [{ ...at, kind: 'shield', title: 'ShieldDock: healed', send_state: 'digest' }] });
	const refusal = (status: number, code: string, message: string) => ({ status, contentType: 'application/json', body: JSON.stringify({ error: { code, message } }) });
	await page.route('**/api/v1/actions/notify.set', (r) => (++sets === 1 ? r.fulfill(refusal(403, 'mfa_required', 'A fresh code is needed.')) : r.fulfill(refusal(409, 'conflict', 'the channel was changed meanwhile: reload the page and try again'))));
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	await expect(page.getByTestId('recent-alerts').getByText('Held for the daily digest').filter({ visible: true }).first()).toBeVisible();
	await expect(page.getByTestId('recent-alerts').getByText('ShieldDock').filter({ visible: true }).first()).toBeVisible();
	const table = page.getByTestId('channels');
	await table.getByRole('button', { name: 'Edit ops' }).filter({ visible: true }).first().click();
	await page.getByRole('button', { name: 'Save changes' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to change the channel ops');
	await expect(page.getByRole('status').filter({ hasText: '10 seconds' })).toBeVisible();
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Confirm' }).click();
	const edit = page.getByRole('dialog', { name: 'Edit ops' });
	await expect(edit.getByRole('alert')).toContainText('changed meanwhile');
	await expect(edit.getByRole('alert')).toContainText('Nothing was changed.');
});

test('notifications: deleting a channel asks for a fresh code and says it may take 10 s', async ({ page, server, admin }) => {
	let deletes = 0;
	await mockAction(page, 'notify.list', { channels: [CH] });
	await mockAction(page, 'alerts.recent', { alerts: [] });
	await page.route('**/api/v1/actions/notify.delete', (r) => {
		deletes++;
		return deletes === 1 ? r.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'mfa_required', message: 'A fresh code is needed.' } }) }) : r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { name: 'ops' } }) });
	});
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/notifications`);
	const table = page.getByTestId('channels');
	await table.getByRole('button', { name: 'Delete ops' }).filter({ visible: true }).first().click();
	await page.getByRole('dialog').getByRole('button', { name: 'Delete ops' }).click();
	const step = page.getByRole('dialog', { name: 'Confirm it is you' });
	await expect(step).toContainText('to delete the channel ops');
	await expect(page.getByRole('status').filter({ hasText: '10 seconds' })).toBeVisible();
	await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
	await step.getByRole('button', { name: 'Confirm' }).click();
	await expect(page.getByRole('status').filter({ hasText: 'Deleted ops.' })).toBeVisible();
	await expectNoAxeViolations(page, 'notifications, after a delete');
	await noSideScroll(page);
});
