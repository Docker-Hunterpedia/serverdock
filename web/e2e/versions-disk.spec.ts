import type { Page } from '@playwright/test';
import { expectDialogStart, countApiRequests, expect, expectNoAxeViolations, expireStepUp, isPhone, nextCode, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockServiceDetail, seedHistory, serviceFixture } from './seed';

// Plan 0019 batch 3: the Versions kept setting, the service page's Kept versions card and its delete flows, the Deploys
// table's rollback states, and the Housekeeping page's Disk use card with Empty build cache. The server's own rules
// (the keep window, the busy rule, what is deletable) are Go tests; here the answers are mocked and the screens are
// asserted, in the eight projects, with zero axe violations.
test.use({ storageState: { cookies: [], origins: [] } });

const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
const json = (body: unknown, status = 200) => ({ status, contentType: 'application/json', body: JSON.stringify(body) });
const refusal = (status: number, code: string, message: string) => json({ error: { code, message, request_id: 'r' } }, status);
const settingsAlert = (page: Page) => page.locator('section[aria-labelledby="h-fields"]').getByRole('alert');
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
const MiB = 1 << 20;
const GiB = 1 << 30;

// ---- the service page ----------------------------------------------------------------------------------------------

const id = (c: string) => `sha256:${c.repeat(64)}`;
const NOTE = 'Sizes include layers shared with other images, so deleting frees at most this much.';
const WHY_LIVE = 'Live versions and versions a deploy is using are never deleted.';
const WHY_SHARED = "Also used by shop/web: delete it there, or lower that service's setting.";
const WHY_BUSY = 'A deploy, restart or delete is queued or running on this server: versions can be deleted when it ends.';
const version = (over: Record<string, unknown>) => ({ refs: [], deploys: [], state: 'kept', deletable: true, if_deleted: 'pull_again', rollback: 'ready', ...over });
const V14 = version({ image_id: id('1'), refs: ['ghcr.io/acme/api:2.4.0'], deploys: [14], size: 318 * MiB, state: 'live', deletable: false, why_not: WHY_LIVE, rollback: undefined });
const V12 = version({ image_id: id('2'), refs: ['ghcr.io/acme/api:2.3.1'], deploys: [12, 11], size: 312 * MiB });
const V10 = version({ image_id: id('3'), refs: ['serverdock.invalid/s7:b31'], deploys: [10], size: 296 * MiB, if_deleted: 'unavailable' });
const V9 = version({ image_id: id('4'), refs: ['nginx:1.27-alpine'], deploys: [9], state: 'kept_elsewhere', shared_with: ['shop/web'], deletable: false, why_not: WHY_SHARED });
const V7 = version({ image_id: id('5'), refs: ['ghcr.io/acme/api:2.2.0'], deploys: [7], size: 305 * MiB, state: 'over_limit' });
const V5 = version({ image_id: id('6'), refs: ['serverdock.invalid/s7:b22'], deploys: [5], size: 290 * MiB, state: 'over_limit', if_deleted: 'unavailable' });
const versions = (vs: unknown[], over: Record<string, unknown> = {}) => ({ service: 'shop/api', keep_versions: 3, note: NOTE, total_bytes: 1.9 * GiB, live_image_id: id('1'), versions: vs, ...over });
const ALL = versions([V14, V12, V10, V9, V7, V5]);

const detail = () => serviceFixture({ project: 'shop', name: 'api', active_deploy: 14, keep_versions: 3 });
const history = () => [
	deployFixture({ number: 14, active: true, was_live: true, image_ref: 'ghcr.io/acme/api:2.4.0' }),
	deployFixture({ number: 12, was_live: true, image_ref: 'ghcr.io/acme/api:2.3.1', rollback: 'ready' }),
	deployFixture({ number: 7, was_live: true, image_ref: 'ghcr.io/acme/api:2.2.0', image_removed: true, rollback: 'pull_again' }),
	deployFixture({ number: 5, was_live: true, image_ref: 'serverdock.invalid/s7:b22', image_removed: true, rollback: 'unavailable' })
];
const GIT = { url: 'https://github.com/acme/api.git', branch: 'main' };
async function openService(page: Page, baseURL: string, git = GIT) {
	await mockServiceDetail(page, { ...detail(), git }, history());
	await page.goto(`${baseURL}/services/shop/api/deploys`);
	await expect(page.getByRole('heading', { level: 2, name: 'Kept versions' })).toBeVisible();
}
const row = (page: Page, image: string) => page.locator(`[data-row="${image}"]:visible`);
const card = (page: Page) => page.getByTestId('kept-versions');

test.describe('Versions kept', () => {
	test('the Settings field saves keep_versions; lowering asks for a fresh code and is read back', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		expireStepUp(server);
		await page.goto(`${server.baseURL}/services/shop/api/settings`);
		const field = page.getByLabel('Versions kept for rollback');
		await expect(field).toHaveValue('10');
		await expect(field).toHaveAccessibleDescription(/1 to 10\. The live version is always kept\. Lowering this removes older images at the next cleanup; versions built from git cannot be pulled again\./);
		await field.fill('11');
		await page.getByRole('button', { name: 'Save settings' }).click();
		await expect(settingsAlert(page)).toContainText('Enter a whole number from 1 to 10.');
		await expect(field).toHaveAttribute('aria-invalid', 'true');
		await field.fill('3');
		await page.getByRole('button', { name: 'Save settings' }).click();
		const step = dialog(page, 'Confirm it is you');
		await expect(step).toBeVisible();
		await expect(step).toContainText('to lower the versions kept of shop/api');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved' }).first()).toBeVisible();
		expect(server.query<{ keep_versions: number }>(`SELECT keep_versions FROM services WHERE name = 'api'`)[0].keep_versions).toBe(3);
		await expect(field).toHaveValue('3');
		await expectNoAxeViolations(page, 'settings, versions kept saved');
	});

	test('a refusal from the server (a write token lowering it) shows its message; raising sends no step-up', async ({ page, server, admin }) => {
		seedHistory(server);
		await signIn(page, server, admin);
		const bodies: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/services.update', (r) => {
			bodies.push(r.request().postDataJSON());
			return r.fulfill(refusal(403, 'forbidden', 'lowering versions kept removes rollback images at the next cleanup: it needs an admin token or a signed-in session'));
		});
		await page.goto(`${server.baseURL}/services/shop/api/settings`);
		await page.getByLabel('Versions kept for rollback').fill('2');
		await page.getByRole('button', { name: 'Save settings' }).click();
		await expect(settingsAlert(page)).toContainText('lowering versions kept removes rollback images at the next cleanup');
		expect(bodies[0]).toMatchObject({ service: 'shop/api', keep_versions: 2 });
		await expect(dialog(page, 'Confirm it is you')).toBeHidden();
	});
});

test.describe('Kept versions card', () => {
	test('every state, with a word and a glyph; sizes are "up to"; an unknown size is never 0; no sideways scroll', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		const c = card(page);
		await expect(c.getByTestId('kv-summary')).toHaveText('Keeps the live version and up to 3 others · 6 on this server · up to 1.9 GiB');
		await expect(row(page, V14.image_id)).toContainText('● Live');
		await expect(row(page, V12.image_id)).toContainText('○ Kept');
		await expect(row(page, V12.image_id)).toContainText('also #11');
		await expect(row(page, V12.image_id)).toContainText('Pulls again from ghcr.io');
		await expect(row(page, V10.image_id)).toContainText('Not possible once deleted (built here)');
		await expect(row(page, V10.image_id)).toContainText('built here from git');
		await expect(row(page, V9.image_id)).toContainText('○ Kept by shop/web');
		await expect(row(page, V9.image_id)).toContainText('Also used by shop/web');
		await expect(row(page, V9.image_id)).toContainText('◌ Unknown');
		await expect(row(page, V9.image_id)).not.toContainText('0 bytes');
		await expect(row(page, V7.image_id)).toContainText('Removed at the next cleanup');
		await expect(row(page, V7.image_id).locator('[data-icon="high"]').first()).toBeVisible();
		await expect(c.getByRole('button', { name: 'Delete all but live (up to 1.2 GiB)' })).toBeVisible();
		await expect(c).toContainText(NOTE);
		if (isPhone(page)) {
			// The cards: one per version, the columns are labelled dt/dd pairs.
			await expect(c.getByRole('list', { name: /Images of shop\/api/ }).getByRole('listitem')).toHaveCount(6);
			await expect(row(page, V12.image_id).locator('dt')).toHaveText(['Image', 'Size', 'State', 'Rollback', 'Actions']);
		} else {
			await expect(c.getByRole('columnheader')).toHaveText(['Version', 'Image', 'Size', 'State', 'Rollback', 'Actions']);
		}
		await noScroll(page);
		await expectNoAxeViolations(page, 'kept versions, every state');
	});

	test('a version that cannot be deleted: Delete is aria-disabled, described by the reason, and sends no request', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		let removes = 0;
		await page.route('**/api/v1/actions/services.remove_versions', (r) => {
			removes++;
			return r.fulfill(json({ data: {} }));
		});
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		const del = row(page, V9.image_id).getByRole('button', { name: 'Delete version #9' });
		await expect(del).toHaveAttribute('aria-disabled', 'true');
		await expect(del).toHaveAccessibleDescription(WHY_SHARED);
		const live = row(page, V14.image_id).getByRole('button', { name: 'Delete version #14' });
		await expect(live).toHaveAccessibleDescription(WHY_LIVE);
		await del.click({ force: true });
		await live.click({ force: true });
		await expect(dialog(page, /Delete/)).toBeHidden();
		expect(removes).toBe(0);
	});

	test('a deploy is running: every Delete says why, and Delete all but live is off', async ({ page, server, admin }) => {
		const busy = (v: Record<string, unknown>) => ({ ...v, deletable: false, why_not: WHY_BUSY });
		await mockAction(page, 'services.versions', versions([busy({ ...V12, state: 'in_use' }), V14, busy(V7)]));
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		await expect(page.getByTestId('kv-busy')).toContainText(WHY_BUSY);
		const del = row(page, V7.image_id).getByRole('button', { name: 'Delete version #7' });
		await expect(del).toHaveAccessibleDescription(WHY_BUSY);
		await expect(card(page).getByRole('button', { name: /^Delete all but live/ })).toHaveAttribute('aria-disabled', 'true');
		await expectNoAxeViolations(page, 'kept versions, busy');
	});

	test('Delete all but live sends the versions that were listed; another set is read and asked about again', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		let reads = 0;
		await page.route('**/api/v1/actions/services.versions', (r) => r.fulfill(json({ data: reads++ === 0 ? ALL : versions([V14, V12]) })));
		const sent: unknown[] = [];
		await page.route('**/api/v1/actions/services.remove_versions', (r) => {
			sent.push(r.request().postDataJSON());
			return r.fulfill(refusal(409, 'versions_changed', 'The versions that can be deleted are not the ones you were shown'));
		});
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		await card(page).getByRole('button', { name: /^Delete all but live/ }).click();
		const d = dialog(page, 'Delete every version of shop/api except the live one?');
		await d.getByLabel('Type shop/api to confirm').fill('shop/api');
		await d.getByRole('button', { name: 'Delete 4 versions' }).click();
		await expect(d).toContainText('are not the ones you were shown');
		await expect(d.getByRole('button', { name: 'Delete 1 version' })).toBeVisible();
		expect(sent).toEqual([{ service: 'shop/api', all_but_live: true, image_ids: [V12.image_id, V10.image_id, V7.image_id, V5.image_id] }]);
	});

	test('Delete one: the dialog names the version, a git-built one warns, step-up is asked, confirm is the reference, the result is said after the answer and the card reloads', async ({ page, server, admin }) => {
		let reads = 0;
		await page.route('**/api/v1/actions/services.versions', (r) => r.fulfill(json({ data: reads++ === 0 ? ALL : versions([V14, V12, V9, V7, V5]) })));
		const calls: { confirm: string | undefined; body: Record<string, unknown> }[] = [];
		let release: () => void = () => undefined;
		const gate = new Promise<void>((resolve) => (release = resolve));
		await page.route('**/api/v1/actions/services.remove_versions', async (r) => {
			calls.push({ confirm: r.request().headers()['sd-confirm'], body: r.request().postDataJSON() });
			if (calls.length === 1) return r.fulfill(refusal(403, 'mfa_required', 'A fresh code is needed.'));
			await gate;
			return r.fulfill(json({ audit: 'audited', data: { service: 'shop/api', freed_bytes: 296 * MiB, summary: '1 version removed (up to 296 MiB).', versions: [{ image_id: V10.image_id, deploys: [10], outcome: 'removed', size: 296 * MiB }] } }));
		});
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill(json({})));
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		const opener = row(page, V10.image_id).getByRole('button', { name: 'Delete version #10' });
		await opener.click();
		const d = dialog(page, 'Delete version #10 of shop/api?');
		await expectDialogStart(d);
		await expect(d).toContainText('Image 333333333333…, up to 296 MiB.');
		await expect(d).toContainText('#10 was built here: it can no longer be rolled back to. To run this code again, build it again from git.');
		await expect(d).toContainText('Recorded in the audit log.');
		await expectNoAxeViolations(page, 'delete one version, dialog');
		await d.getByRole('button', { name: 'Delete version #10' }).click();
		const step = dialog(page, 'Confirm it is you');
		await expect(step).toBeVisible();
		await expectNoAxeViolations(page, 'delete one version, step-up');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Delete' }).click();
		// Not done yet: the request waits. The page says it was sent, never that it worked.
		await expect(page.getByRole('status').filter({ hasText: 'Delete request sent, waiting for the answer…' })).toBeVisible();
		await expect(page.getByText(/Done:/)).toHaveCount(0);
		await expect(row(page, V10.image_id)).toHaveCount(1);
		release();
		await expect(page.getByRole('status').filter({ hasText: 'Done: 1 version removed (up to 296 MiB).' })).toBeVisible();
		await expect(row(page, V10.image_id)).toHaveCount(0);
		expect(calls.map((c) => c.confirm)).toEqual(['shop/api', 'shop/api']);
		expect(calls[1].body).toEqual({ service: 'shop/api', image_ids: [V10.image_id] });
		await expect(card(page).getByRole('button', { name: 'Refresh kept versions' })).toBeFocused();
		await expectNoAxeViolations(page, 'delete one version, done');
	});

	test('an app without a Git source: a built version names `serverdock up`, not git', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		await signIn(page, server, admin);
		await mockServiceDetail(page, detail(), history());
		await page.goto(`${server.baseURL}/services/shop/api/deploys`);
		await expect(row(page, V10.image_id)).toContainText('built here from an upload');
		await row(page, V10.image_id).getByRole('button', { name: 'Delete version #10' }).click();
		const d = dialog(page, 'Delete version #10 of shop/api?');
		await expect(d).toContainText('To run this code again, run serverdock up again.');
		await expect(d).not.toContainText('from git');
	});

	test('Delete one of a registry image says it is pulled again; Cancel deletes nothing and returns focus', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		const reqs = countApiRequests(page);
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		reqs.reset();
		const opener = row(page, V12.image_id).getByRole('button', { name: 'Delete version #12' });
		await opener.click();
		const d = dialog(page, 'Delete version #12 of shop/api?');
		await expect(d).toContainText('Rolling back to #12 will pull it again from ghcr.io by digest.');
		await expect(d).not.toContainText('can no longer be rolled back');
		await d.getByRole('button', { name: 'Cancel' }).click();
		await expect(d).toBeHidden();
		await expect(opener).toBeFocused();
		await expect(page.getByRole('status').filter({ hasText: 'Cancelled. Nothing was deleted.' })).toBeVisible();
		expect(reqs.seen.filter((p) => p.includes('remove_versions') || p.includes('reauth'))).toEqual([]);
	});

	test('a lost connection says the delete may or may not have happened', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		await page.route('**/api/v1/actions/services.remove_versions', (r) => r.abort('failed'));
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		await row(page, V12.image_id).getByRole('button', { name: 'Delete version #12' }).click();
		await dialog(page, 'Delete version #12 of shop/api?').getByRole('button', { name: 'Delete version #12' }).click();
		await expect(page.getByRole('alert')).toContainText('The delete may or may not have happened: use Refresh to check.');
		await expect(page.getByText(/Done:/)).toHaveCount(0);
	});

	test('Delete all but live: the reference must be typed exactly; the count, size and unrollbackable versions show; a partial result is honest', async ({ page, server, admin }) => {
		let reads = 0;
		await page.route('**/api/v1/actions/services.versions', (r) => r.fulfill(json({ data: reads++ === 0 ? ALL : versions([V14, V9, V7]) })));
		const calls: { confirm: string | undefined; body: Record<string, unknown> }[] = [];
		await page.route('**/api/v1/actions/services.remove_versions', (r) => {
			calls.push({ confirm: r.request().headers()['sd-confirm'], body: r.request().postDataJSON() });
			if (calls.length === 1) return r.fulfill(refusal(403, 'mfa_required', 'A fresh code is needed.'));
			return r.fulfill(json({ audit: 'audited', data: { service: 'shop/api', freed_bytes: 600 * MiB, summary: '3 versions removed (up to 600 MiB); 1 kept: Docker refused it.', versions: [] } }));
		});
		await page.route('**/api/v1/auth/reauth', (r) => r.fulfill(json({})));
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		await card(page).getByRole('button', { name: /^Delete all but live/ }).click();
		const d = dialog(page, 'Delete every version of shop/api except the live one?');
		await expect(d).toContainText('4 versions, up to 1.2 GiB.');
		await expect(d).toContainText('2 were built here or have no recorded digest');
		await expect(d).toContainText('#10, #5');
		await expect(d).toContainText('#9: Also used by shop/web');
		const field = d.getByLabel('Type shop/api to confirm');
		await field.fill('shop/ap');
		await d.getByRole('button', { name: 'Delete 4 versions' }).click({ force: true });
		await expect(d).toContainText('Type shop/api exactly as shown, then choose Delete 4 versions.');
		await expect(d).toBeVisible();
		expect(calls).toHaveLength(0);
		await expectNoAxeViolations(page, 'delete all but live, wrong reference');
		await field.fill('shop/api');
		await d.getByRole('button', { name: 'Delete 4 versions' }).click();
		const step = dialog(page, 'Confirm it is you');
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Delete' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Done: 3 versions removed (up to 600 MiB); 1 kept: Docker refused it.' })).toBeVisible();
		expect(calls.map((c) => c.confirm)).toEqual(['shop/api', 'shop/api']);
		expect(calls[1].body).toEqual({ service: 'shop/api', all_but_live: true, image_ids: [V12.image_id, V10.image_id, V7.image_id, V5.image_id] });
		await expect(card(page).getByTestId('kv-summary')).toContainText('3 on this server');
	});

	test('a refusal (409 busy) is shown as an alert, never as success', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		await page.route('**/api/v1/actions/services.remove_versions', (r) => r.fulfill(refusal(409, 'conflict', WHY_BUSY)));
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		await row(page, V12.image_id).getByRole('button', { name: 'Delete version #12' }).click();
		await dialog(page, 'Delete version #12 of shop/api?').getByRole('button', { name: 'Delete version #12' }).click();
		await expect(page.getByRole('alert')).toContainText(WHY_BUSY);
		await expect(page.getByText(/Done:/)).toHaveCount(0);
	});

	test('the card could not be read: status unknown, never an empty list', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockActionError(page, 'services.versions', 503, 'unavailable', 'the image list could not be read from Docker');
		await signIn(page, server, admin);
		await mockServiceDetail(page, detail(), history());
		await page.goto(`${server.baseURL}/services/shop/api/deploys`);
		await expect(card(page)).toContainText('Status unknown: the kept versions could not be read. the image list could not be read from Docker');
		await expect(card(page).getByRole('button', { name: /Delete/ })).toHaveCount(0);
	});

	test('the Deploys table: an unavailable rollback replaces the button; a pull-again rollback keeps it and says so; "image deleted" shows', async ({ page, server, admin }) => {
		await mockAction(page, 'services.versions', ALL);
		await mockAction(page, 'deploys.get', { deploy: history()[2], stages: [], config: { env_version: 0 } });
		await mockAction(page, 'services.env_get', { version: 0, lost: false, vars: [] });
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		const deploys = page.locator('section[aria-labelledby="deploys-title"]');
		const r5 = deploys.locator('[data-row="5"]:visible');
		await expect(r5).toContainText("Image deleted: can't roll back");
		await expect(r5).toContainText('image deleted');
		await expect(r5.getByRole('button', { name: /Roll back/ })).toHaveCount(0);
		const r7 = deploys.locator('[data-row="7"]:visible');
		await expect(r7).toContainText('image deleted');
		await expect(r7.getByRole('button', { name: 'Roll back to #7' })).toBeVisible();
		await expect(deploys.locator('[data-row="12"]:visible')).not.toContainText('image deleted');
		await r7.getByRole('button', { name: 'Roll back to #7' }).click();
		const d = dialog(page, 'Roll back shop/api to #7?');
		await expect(d).toContainText('Its image was deleted from this server. It will be pulled again from ghcr.io by digest; this fails if the registry no longer has it, and the live version keeps serving.');
		await expectNoAxeViolations(page, 'rollback dialog, pull again');
	});
});

// ---- Housekeeping: Disk use ----------------------------------------------------------------------------------------

const row$ = (key: string, over: Record<string, unknown> = {}) => ({ key, ...over });
const DISK_88 = {
	sampled_at: '2026-12-11T10:53:00Z',
	complete: true,
	disk: { total_bytes: 22.9 * GiB, used_bytes: 20.2 * GiB, free_bytes: 2.7 * GiB, reserved_bytes: 1.1 * GiB },
	rows: [
		row$('data', { bytes: 119 * MiB }),
		row$('backups', { of: 'data', bytes: 41 * MiB }),
		row$('build_cache', { bytes: 1.4 * GiB, reclaimable: 1.4 * GiB }),
		row$('app_images_kept', { bytes: 2.6 * GiB, about: true }),
		row$('app_images_not_kept', { bytes: 610 * MiB, about: true, reclaimable: 610 * MiB }),
		row$('other_images', { bytes: 4.8 * GiB, about: true }),
		row$('other_images_unused', { of: 'other_images', bytes: 2.1 * GiB, about: true }),
		row$('containers', { bytes: 380 * MiB }),
		row$('containers_stopped', { of: 'containers', bytes: 12 * MiB }),
		row$('app_volumes', { bytes: 2.6 * GiB }),
		row$('other_volumes', { bytes: 1.1 * GiB }),
		row$('other_volumes_unused', { of: 'other_volumes', bytes: 300 * MiB }),
		row$('docker_build_cache', { bytes: 900 * MiB }),
		row$('docker_build_cache_reclaimable', { of: 'docker_build_cache', bytes: 700 * MiB }),
		row$('journal', { bytes: 1 * GiB })
	],
	other: { bytes: 4.7 * GiB }
};
const HK = { auto_cleanup: true, update_check: true, auto_update: { policies: 0, paused: 0, due: 0 }, last_run_ok: true, schedule: 'Once a day, about an hour after the server starts and then every 24 hours' };
const PREVIEW = { images: [{ id: id('a'), refs: ['shop/api:v1'], size: 610 * MiB, created: '2026-11-01T10:00:00Z' }], images_bytes: 610 * MiB, kept: 4, summary: '1 old image, up to 610 MiB would be removed.' };
const EMPTY_PREVIEW = { images: [], images_bytes: 0, kept: 4, summary: 'No old images to remove.' };

async function openHousekeeping(page: Page, baseURL: string, disk: unknown, preview: unknown = PREVIEW) {
	await mockAction(page, 'housekeeping.status', HK);
	await mockAction(page, 'cleanup.preview', preview);
	await mockAction(page, 'housekeeping.disk', disk);
	await page.goto(`${baseURL}/settings/housekeeping`);
	await expect(page.getByTestId('disk-use').getByRole('heading', { level: 2, name: 'Disk use' })).toBeVisible();
}
const du = (page: Page) => page.getByTestId('disk-use');
const drow = (page: Page, key: string) => du(page).locator(`[data-row="${key}"]`);

test.describe('Disk use', () => {
	test('the 88 % host: top line, bar, the three groups with subtotals, and every row', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, DISK_88);
		await expect(du(page).getByTestId('disk-top')).toContainText('88 % used');
		await expect(du(page).getByTestId('disk-top')).toContainText('2.7 GiB free of 22.9 GiB');
		await expect(du(page).getByTestId('disk-top')).not.toContainText('High');
		await expect(du(page).getByRole('img', { name: /2\.0 GiB ServerDock can free.*not ServerDock's.*2\.7 GiB free/ })).toBeVisible();
		await expect(du(page)).toContainText('Also 1.1 GiB is reserved for the system and not counted as free.');
		const groups = du(page).locator('section.group');
		await expect(groups.nth(0)).toContainText('ServerDock can free');
		await expect(groups.nth(0)).toContainText('2.0 GiB');
		await expect(groups.nth(1)).toContainText("ServerDock's own data, kept");
		await expect(groups.nth(2)).toContainText("Not ServerDock's: shown only");
		await expect(groups.nth(2)).toContainText("ServerDock's cleanup never removes these.");
		await expect(drow(page, 'data')).toContainText('Includes state backups, 41 MiB');
		await expect(drow(page, 'other_images')).toContainText('about 4.8 GiB');
		await expect(drow(page, 'other_images')).toContainText('about 2.1 GiB not used by any container');
		await expect(drow(page, 'other_images').locator('code')).toHaveText('docker image ls');
		await expect(drow(page, 'journal').locator('code')).toHaveText('journalctl --disk-usage');
		await expect(drow(page, 'other')).toContainText('4.7 GiB');
		await expect(drow(page, 'other').locator('code')).toHaveText('sudo du -xh / --max-depth=1');
		await expect(du(page).getByTestId('disk-incomplete')).toHaveCount(0);
		await noScroll(page);
		await expectNoAxeViolations(page, 'housekeeping, disk use at 88 %');
	});

	test('only ServerDock\'s own rows have a button; the foreign rows have a hint with a command and none', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, DISK_88);
		await expect(du(page).getByRole('button')).toHaveText(['Refresh disk use', 'Clean up now (old images)', 'Empty build cache']);
		for (const key of ['other_images', 'other_volumes', 'containers', 'docker_build_cache', 'journal', 'other', 'data', 'app_images_kept', 'app_volumes']) {
			await expect(drow(page, key).getByRole('button')).toHaveCount(0);
		}
		await expect(drow(page, 'other_volumes')).toContainText('check:');
	});

	test('90 % reads "High" with the high icon; a capped walk reads "at least", the remainder "at most"; an unreadable journal and Other say so, never 0', async ({ page, server, admin }) => {
		const disk = {
			...DISK_88,
			disk: { total_bytes: 22.9 * GiB, used_bytes: 21.1 * GiB, free_bytes: 1.8 * GiB, reserved_bytes: 0 },
			rows: DISK_88.rows.map((r) => (r.key === 'data' ? { ...r, bytes: 4.8 * GiB, at_least: true } : r.key === 'journal' ? { key: 'journal', unknown_reason: 'not readable by ServerDock' } : r)),
			other: { bytes: 16.3 * GiB, at_most: true, note: "ServerDock's data was not fully counted; includes the system journal" }
		};
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, disk);
		await expect(du(page).getByTestId('disk-top')).toContainText('92 % used');
		await expect(du(page).getByTestId('disk-top')).toContainText('High');
		await expect(du(page).getByTestId('disk-top').locator('[data-icon="high"]')).toHaveCount(1);
		await expect(drow(page, 'data')).toContainText('at least 4.8 GiB');
		await expect(drow(page, 'journal')).toContainText('◌ Not readable by ServerDock');
		await expect(drow(page, 'other')).toContainText('at most 16.3 GiB');
		await expect(drow(page, 'other')).toContainText("ServerDock's data was not fully counted");
		await expect(du(page).locator('section.group').nth(1)).toContainText('at least');
		expect(await du(page).innerText()).not.toMatch(/\b0 bytes\b/);
		await expectNoAxeViolations(page, 'housekeeping, disk use at 92 %');
	});

	test('"Other" that cannot be worked out is "◌ Not worked out" with the reason; unknown rows are "◌ Unknown"; an incomplete answer says "Still reading"', async ({ page, server, admin }) => {
		const disk = {
			...DISK_88,
			complete: false,
			rows: DISK_88.rows.map((r) => (r.key === 'docker_build_cache' ? { key: r.key, unknown_reason: 'Docker did not answer' } : r)),
			other: { unknown_reason: "Not worked out: Docker's data may share this disk (btrfs subvolumes)" }
		};
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, disk);
		await expect(drow(page, 'other')).toContainText('◌ Not worked out');
		await expect(drow(page, 'other')).toContainText("Docker's data may share this disk (btrfs subvolumes).");
		await expect(drow(page, 'docker_build_cache')).toContainText('◌ Unknown');
		await expect(drow(page, 'docker_build_cache')).toContainText('Docker did not answer.');
		await expect(du(page).getByTestId('disk-incomplete')).toContainText('Still reading');
		await expectNoAxeViolations(page, 'housekeeping, disk use not worked out');
	});

	test('Docker on another disk: its rows move to "On another disk" and leave the groups', async ({ page, server, admin }) => {
		const moved = ['build_cache', 'app_images_kept', 'app_images_not_kept', 'other_images', 'containers', 'other_volumes', 'docker_build_cache'];
		const disk = { ...DISK_88, rows: DISK_88.rows.map((r) => (moved.includes(r.key) || moved.includes(r.of ?? '') ? { ...r, on_other_disk: true } : r)) };
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, disk);
		const other = du(page).getByTestId('disk-elsewhere');
		await expect(other).toContainText("On another disk (Docker's data root)");
		await expect(other.locator('[data-row="build_cache"]').getByRole('button', { name: 'Empty build cache' })).toBeVisible();
		await expect(other.locator('[data-row="other_images"]')).toBeVisible();
		await expect(du(page).locator('section.group').nth(0).locator('[data-row]')).toHaveCount(0);
		await expectNoAxeViolations(page, 'housekeeping, Docker on another disk');
	});

	test('reading: "Reading disk use…" first; a read that fails says unknown and keeps no 0', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockAction(page, 'housekeeping.status', HK);
		await mockAction(page, 'cleanup.preview', PREVIEW);
		let release: () => void = () => undefined;
		const gate = new Promise<void>((resolve) => (release = resolve));
		await page.route('**/api/v1/actions/housekeeping.disk', async (r) => {
			await gate;
			return r.fulfill(refusal(503, 'unavailable', 'Docker did not answer'));
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/housekeeping`);
		await expect(du(page)).toContainText('Reading disk use… (this can take a few seconds)');
		release();
		await expect(du(page)).toContainText('Unknown: disk use could not be read. Docker did not answer');
		await expect(du(page).getByRole('img')).toHaveCount(0);
	});

	test('Empty build cache: the confirm names the size; nothing is claimed before the answer; the card reloads', async ({ page, server, admin }) => {
		let reads = 0;
		await mockAction(page, 'housekeeping.status', HK);
		await mockAction(page, 'cleanup.preview', PREVIEW);
		await page.route('**/api/v1/actions/housekeeping.disk', (r) => r.fulfill(json({ data: reads++ === 0 ? DISK_88 : { ...DISK_88, rows: DISK_88.rows.map((x) => (x.key === 'build_cache' ? { ...x, bytes: 0, reclaimable: 0 } : x)) } })));
		let release: () => void = () => undefined;
		const gate = new Promise<void>((resolve) => (release = resolve));
		let confirm: string | undefined;
		await page.route('**/api/v1/actions/builds.clear_cache', async (r) => {
			confirm = r.request().headers()['sd-confirm'];
			await gate;
			return r.fulfill(json({ audit: 'audited', data: { removed: true, summary: "ServerDock's build cache was emptied (about 1.4 GiB freed).", was_bytes: 1.4 * GiB } }));
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/housekeeping`);
		const opener = du(page).getByRole('button', { name: 'Empty build cache' });
		await opener.click();
		const d = dialog(page, /Empty ServerDock's build cache \(about 1\.4 GiB\)\?/);
		await expectDialogStart(d);
		await expect(d).toContainText('The next git build downloads and builds everything again, so it takes longer. Nothing else changes.');
		await expectNoAxeViolations(page, 'empty build cache, dialog');
		await d.getByRole('button', { name: 'Empty build cache' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Emptying the build cache…' })).toBeVisible();
		await expect(page.getByText(/Done:/)).toHaveCount(0);
		release();
		await expect(page.getByRole('status').filter({ hasText: "Done: ServerDock's build cache was emptied (about 1.4 GiB freed). Disk use was read again." })).toBeVisible();
		expect(reads).toBe(2);
		expect(confirm).toBeUndefined();
		await expect(drow(page, 'build_cache')).toContainText('There is no build cache to empty.');
		await expect(drow(page, 'build_cache').getByRole('button')).toHaveCount(0);
	});

	test('Empty build cache: Cancel changes nothing; a build running (409) and a volume in use (409) are alerts, never success', async ({ page, server, admin }) => {
		await mockAction(page, 'housekeeping.status', HK);
		await mockAction(page, 'cleanup.preview', PREVIEW);
		await mockAction(page, 'housekeeping.disk', DISK_88);
		const answers = [
			refusal(409, 'conflict', 'a build is running; try again when it ends'),
			refusal(409, 'conflict', 'Docker kept the build cache volume: a container still uses it. Nothing was removed.')
		];
		let n = 0;
		await page.route('**/api/v1/actions/builds.clear_cache', (r) => r.fulfill(answers[n++]));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/housekeeping`);
		const opener = du(page).getByRole('button', { name: 'Empty build cache' });
		await opener.click();
		await dialog(page, /Empty ServerDock's build cache/).getByRole('button', { name: 'Cancel' }).click();
		await expect(opener).toBeFocused();
		await expect(page.getByRole('status').filter({ hasText: 'Cancelled. The build cache was not emptied.' })).toBeVisible();
		expect(n).toBe(0);
		for (const msg of ['a build is running; try again when it ends', 'Docker kept the build cache volume: a container still uses it. Nothing was removed.']) {
			await opener.click();
			await dialog(page, /Empty ServerDock's build cache/).getByRole('button', { name: 'Empty build cache' }).click();
			await expect(page.getByRole('alert')).toContainText(`Not emptied: ${msg}`);
			await expect(page.getByText(/Done:/)).toHaveCount(0);
		}
		await expectNoAxeViolations(page, 'empty build cache, refused');
	});

	test('the cleanup card: nothing to remove, and from 80 % a pointer to Disk use that moves focus there; no build-cache sentence', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, DISK_88, EMPTY_PREVIEW);
		const cleanup = page.getByTestId('cleanup');
		await expect(cleanup.getByTestId('cleanup-summary')).toHaveText('Nothing ServerDock can remove right now.');
		await expect(cleanup.getByTestId('cleanup-full')).toContainText("The disk is 88 % full. Disk use above shows what fills it; most of it is not ServerDock's to remove.");
		await cleanup.getByRole('link', { name: 'Disk use' }).click();
		await expect(page.locator('#disk-use-title')).toBeFocused();
		await expect(cleanup).not.toContainText(/build cache/i);
		await expectNoAxeViolations(page, 'housekeeping, nothing to remove');
	});

	test('below 80 % there is no pointer; Clean up now in the Disk use card opens the same confirmation', async ({ page, server, admin }) => {
		const disk = { ...DISK_88, disk: { total_bytes: 22.9 * GiB, used_bytes: 8 * GiB, free_bytes: 14 * GiB, reserved_bytes: 0 } };
		await signIn(page, server, admin);
		await openHousekeeping(page, server.baseURL, disk);
		await expect(page.getByTestId('cleanup-full')).toHaveCount(0);
		await du(page).getByRole('button', { name: 'Clean up now (old images)' }).click();
		await expect(dialog(page, 'Clean up the disk now?')).toContainText('the versions each service keeps (its Versions kept setting)');
	});

	test('idle: neither page asks the server again over 30 seconds', async ({ page, server, admin }) => {
		test.setTimeout(90_000);
		await mockAction(page, 'services.versions', ALL);
		const reqs = countApiRequests(page);
		await signIn(page, server, admin);
		await openService(page, server.baseURL);
		await page.waitForTimeout(500);
		reqs.reset();
		await page.waitForTimeout(30_000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
		await mockAction(page, 'housekeeping.status', HK);
		await mockAction(page, 'cleanup.preview', PREVIEW);
		await mockAction(page, 'housekeeping.disk', DISK_88);
		await page.goto(`${server.baseURL}/settings/housekeeping`);
		await expect(du(page).getByTestId('disk-top')).toBeVisible();
		reqs.reset();
		await page.waitForTimeout(30_000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
	});
});
