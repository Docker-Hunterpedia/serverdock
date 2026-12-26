import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockServiceDetail, seedService, serviceFixture } from './seed';

// Plan 0021 D15: the Auto-update section of Service > Settings (off, on, paused, not available) and the Housekeeping
// summary. What a policy may do and the guards at run time are Go tests; here the answers are mocked and the screens and
// the requests they send are asserted, in the eight projects, with zero axe violations.
test.use({ storageState: { cookies: [], origins: [] } });

const REF = 'shop/api';
const json = (body: unknown) => ({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: body }) });
const AT = '2026-12-10T03:02:00Z';
const OFF = { available: true, enabled: false, paused: false, levels: ['patch', 'minor'], level_hint: 'Patch: 1.2.3 to 1.2.4. Minor: also 1.3.0.', approved_repo: 'docker.io/acme/api' };
const ON = { ...OFF, enabled: true, level: 'patch', notify: 'quiet', window: { start: 180, end: 300, tz: 'UTC' }, last: { at: AT, from: '1.2.3', to: '1.2.4', outcome: 'succeeded', deploy: 4 } };
const PAUSED = { ...ON, paused: true, paused_reason: '1.2.5 did not pass its health check and was rolled back.', last: { at: AT, from: '1.2.4', to: '1.2.5', outcome: 'rolled_back', deploy: 5 }, candidate: { ref: 'acme/api:1.2.6', digest: 'sha256:' + 'a'.repeat(64), seen_at: AT } };

async function open(page: Page, baseURL: string, auto: unknown) {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', auto_update: auto }), []);
	await mockAction(page, 'system.docker', { available: true, engine: '28.0.1', api: '1.48', mem_total_mb: 1024, ncpu: 2, acknowledged: '28.0.1' });
	await page.goto(`${baseURL}/services/${REF}/settings?part=source`);
	await expect(page.getByRole('heading', { name: 'Auto-update', level: 2 })).toBeVisible();
}
const section = (page: Page) => page.getByTestId('auto-update');
function capture(page: Page, name: string) {
	const sent: Record<string, unknown>[] = [];
	void page.route(`**/api/v1/actions/${name}`, (r) => {
		sent.push(JSON.parse(r.request().postData() ?? '{}'));
		return r.fulfill(json({ service: REF, auto_update: name.endsWith('off') ? OFF : ON }));
	});
	return sent;
}

test.describe('Auto-update on Service > Settings', () => {
	test('off: the state is said in words; turning it on sends the level, the window and the notice; axe', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, OFF);
		await expect(section(page)).toContainText('Auto-update: off.');
		const sent = capture(page, 'services.auto_update_set');
		await section(page).getByRole('button', { name: 'Turn on auto-update…' }).click();
		await expect(section(page).getByRole('radio', { name: 'Patch updates', exact: true })).toBeFocused();
		await expect(section(page).getByLabel('From')).toBeDisabled();
		await expect(section(page).getByRole('radio', { name: 'Patch updates', exact: true })).toHaveAccessibleDescription(/Minor: also 1\.3\.0\. Never a new major version\./);
		await expectNoAxeViolations(page, 'settings, auto-update form');
		await section(page).getByRole('radio', { name: 'Minor and patch updates' }).check();
		await section(page).getByRole('radio', { name: 'Only between' }).check();
		await section(page).getByLabel('From').fill('03:00');
		await section(page).getByLabel('To').fill('05:00');
		await section(page).getByRole('checkbox', { name: 'Tell me when an update succeeds' }).check();
		await section(page).getByRole('button', { name: 'Save auto-update' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. Auto-update is on.' })).toBeFocused();
		expect(sent).toHaveLength(1);
		expect(sent[0]).toMatchObject({ service: REF, level: 'minor', notify: 'loud', window: { start: 180, end: 300 } });
		await expect(section(page)).toContainText('Auto-update: on.');
		await expectNoAxeViolations(page, 'settings, auto-update on');
	});

	test('a window with one time, or the same time twice, is refused before anything is sent; the fields say so', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, OFF);
		const sent = capture(page, 'services.auto_update_set');
		const turnOn = section(page).getByRole('button', { name: 'Turn on auto-update…' });
		await turnOn.click();
		await section(page).getByRole('radio', { name: 'Only between' }).check();
		await section(page).getByLabel('From').fill('03:00');
		await section(page).getByRole('button', { name: 'Save auto-update' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'Enter two different times' })).toBeFocused();
		await expect(section(page).getByLabel('From')).toHaveAttribute('aria-invalid', 'true');
		await expect(section(page).getByLabel('To')).toHaveAccessibleDescription(/Enter two different times/);
		await expectNoAxeViolations(page, 'settings, auto-update window error');
		await page.getByRole('alert').getByRole('link', { name: 'From and To' }).click();
		await expect(section(page).getByLabel('From')).toBeFocused();
		await section(page).getByLabel('To').fill('03:00');
		await expect(section(page).getByLabel('To')).not.toHaveAttribute('aria-invalid', 'true');
		await section(page).getByLabel('From').fill('03:00');
		await section(page).getByRole('button', { name: 'Save auto-update' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'Enter two different times' })).toBeVisible();
		expect(sent).toEqual([]);
	});

	test('Change… starts from the stored values; Any time clears the window; Cancel returns focus to the button', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, ON);
		const sent = capture(page, 'services.auto_update_set');
		const change = section(page).getByRole('button', { name: 'Change…' });
		await change.click();
		await expect(section(page).getByLabel('From')).toHaveValue('03:00');
		await expect(section(page).getByRole('radio', { name: 'Only between' })).toBeChecked();
		await section(page).getByRole('button', { name: 'Cancel' }).click();
		await expect(change).toBeFocused();
		await change.click();
		await section(page).getByRole('radio', { name: 'Any time' }).check();
		await section(page).getByRole('button', { name: 'Save auto-update' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved.' })).toBeFocused();
		expect(sent).toHaveLength(1);
		expect(sent[0]).not.toHaveProperty('window');
	});

	test('the step-up path: a missing code is said and the form stays with its values', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, OFF);
		await page.route('**/api/v1/actions/services.auto_update_set', (r) =>
			r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'the service has a bind mount' } }) })
		);
		await section(page).getByRole('button', { name: 'Turn on auto-update…' }).click();
		await section(page).getByRole('radio', { name: 'Minor and patch updates' }).check();
		await section(page).getByRole('button', { name: 'Save auto-update' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'Not changed:' })).toBeFocused();
		await expect(section(page).getByRole('radio', { name: 'Minor and patch updates' })).toBeChecked();
	});

	test('at 320 px the section does not scroll sideways', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 320, height: 800 });
		await open(page, server.baseURL, PAUSED);
		await section(page).getByRole('button', { name: 'Change…' }).click();
		expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
	});

	test('on: the policy, the window and the last result are words; Turn off sends no code', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, ON);
		await expect(section(page)).toContainText('Auto-update: on.');
		await expect(section(page)).toContainText('Patch updates, 03:00 to 05:00 UTC.');
		await expect(section(page)).toContainText('1.2.3 → 1.2.4 succeeded (2026-12-10 03:02 UTC)');
		await expectNoAxeViolations(page, 'settings, auto-update on');
		const sent = capture(page, 'services.auto_update_off');
		await section(page).getByRole('button', { name: 'Turn off auto-update' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Auto-update is off.' })).toBeVisible();
		expect(sent).toEqual([{ service: REF }]);
		await expect(section(page)).toContainText('Auto-update: off.');
	});

	test('paused: the reason is said, never by colour alone; Resume sends skip_failed', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, PAUSED);
		await expect(section(page)).toContainText('Auto-update: paused.');
		await expect(section(page)).toContainText('1.2.5 did not pass its health check and was rolled back.');
		await expect(section(page)).toContainText('1.2.4 → 1.2.5 rolled back');
		await expect(section(page)).toContainText('Waiting: acme/api:1.2.6.');
		await expectNoAxeViolations(page, 'settings, auto-update paused');
		const skip = section(page).getByRole('group', { name: 'Resume auto-update for shop/api' }).getByRole('checkbox', { name: "Don't try 1.2.5 again" });
		await expect(skip).toBeChecked();
		const sent = capture(page, 'services.auto_update_resume');
		await skip.uncheck();
		await section(page).getByRole('button', { name: 'Resume…' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Auto-update resumed.' })).toBeVisible();
		expect(sent).toEqual([{ service: REF, skip_failed: false }]);
	});

	test('paused by a guard: no skip box, a fixed sentence, Resume sends no skip_failed', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, { ...PAUSED, paused_reason: 'the update window closed before the update started', last: { at: AT, outcome: 'skipped' } });
		await expect(section(page).getByRole('checkbox', { name: /again/ })).toHaveCount(0);
		await expect(section(page)).toContainText('paused before any update started');
		const sent = capture(page, 'services.auto_update_resume');
		await section(page).getByRole('button', { name: 'Resume…' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Auto-update resumed.' })).toBeVisible();
		expect(sent).toEqual([{ service: REF }]);
	});

	test('not available: the reason is shown and nothing can be turned on', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, { available: false, enabled: false, paused: false, why_not: 'Auto-update needs a version tag such as 1.2.3, not latest.' });
		await expect(section(page)).toContainText('Auto-update: not available. Auto-update needs a version tag such as 1.2.3, not latest.');
		await expect(section(page).getByRole('button')).toHaveCount(0);
		await expectNoAxeViolations(page, 'settings, auto-update not available');
	});

	test('a refusal from the server is said once and focused; the form stays', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await open(page, server.baseURL, OFF);
		await page.route('**/api/v1/actions/services.auto_update_set', (r) =>
			r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'the service has a bind mount' } }) })
		);
		await section(page).getByRole('button', { name: 'Turn on auto-update…' }).click();
		await section(page).getByRole('button', { name: 'Save auto-update' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'Not changed:' })).toBeFocused();
		await expect(section(page).getByRole('button', { name: 'Save auto-update' })).toBeVisible();
	});
});

test.describe('Housekeeping: Automatic updates', () => {
	test('the summary says how many services are on, how many wait for a human and when the next may start; axe', async ({ page, server, admin }) => {
		await mockAction(page, 'housekeeping.status', {
			auto_cleanup: true, update_check: true, last_run_ok: true, schedule: 'Once a day',
			auto_update: { policies: 3, paused: 1, due: 2, next_run_at: '2026-12-12T03:00:00Z' }
		});
		await mockAction(page, 'cleanup.preview', { images: [], images_bytes: 0, kept: 0, summary: 'Nothing.' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/housekeeping`);
		const card = page.getByTestId('automatic-updates');
		await expect(card).toContainText('Auto-update is on for 3 services; 1 of them is paused. Next may start 2026-12-12 03:00 UTC.');
		await expect(page.getByText('ServerDock updates an app by itself only when you turn on auto-update for it.')).toBeVisible();
		await expectNoAxeViolations(page, 'housekeeping, automatic updates');
	});
});

test('the Update card says whether the service updates itself and links to the setting', async ({ page, server, admin }) => {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
	await mockAction(page, 'updates.list', { services: [{ service: REF, state: 'available', image_ref: 'acme/api:1.2.3', checked_at: AT, detail: '', policy: { paused: false } }] });
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/services/${REF}`);
	const card = page.getByTestId('update-card');
	await expect(card.getByText('Auto-update is on for this service.')).toBeVisible();
	await expect(card.getByRole('link', { name: 'Auto-update setting' })).toHaveAttribute('href', `/services/${REF}/settings#h-autoupdate`);
});
