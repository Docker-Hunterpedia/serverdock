import type { Page } from '@playwright/test';
import { callAction, countApiRequests, expect, expectNoAxeViolations, expectSettingsCrumb, expireStepUp, signIn, tabToElement, test, expectDialogStart, homeLoaded, rowButton, narrow } from './fixtures';
import { attentionKind, deployFixture, deployGetFixture, mockAction, mockChecks, mockServiceDetail, mockServices, seedHistory, seedService, serviceFixture, stageRows } from './seed';
import { startServer, type TestServer } from './server';

// Plan 0005 step 14: Settings (Resources, Storage, Network, Strategy), the delete dialog with volumes, Registries,
// the Overview's Server card and entries, the rollback warnings and the Deploy detail's configuration. A server with
// no Docker is enough: what a deploy does with limits and mounts is the docker spec's.
test.use({ storageState: { cookies: [], origins: [] } });

const REF = 'shop/api';
const dialog = (page: Page, name: string | RegExp) => page.getByRole('dialog', { name });
const DOCKER = { available: true, engine: '28.0.1', api: '1.48', mem_total_mb: 1024, ncpu: 2, acknowledged: '28.0.1' };

function seedLive(server: TestServer) {
	seedService(server, { project: 'shop', name: 'api', containerPort: 8080, deploys: [{ number: 1, live: true, wasLive: true }] });
}
/** Settings shows one part at a time (?part=): each test opens the part it is about. */
const PART_HEADING = { general: 'Service settings', resources: 'Resources', storage: 'Storage', network: 'Public port', delete: 'Danger zone' };
async function openSettings(page: Page, server: TestServer, part: keyof typeof PART_HEADING = 'resources') {
	await page.goto(`${server.baseURL}/services/${REF}/settings?part=${part}`);
	await expect(page.getByRole('heading', { name: PART_HEADING[part], level: 2, exact: true })).toBeVisible();
}
/** Saves one volume through the API (a fresh code is needed: the session just signed in has one). */
const addVolume = (page: Page, server: TestServer, vols: object[]) => callAction(page, server, 'services.set_volumes', { service: REF, volumes: vols });

test.describe('Settings: Resources', () => {
	test('empty and with the host totals: hints, the no-limit warning, the switch named without its state; axe', async ({ page, server, admin }) => {
		seedLive(server);
		await mockAction(page, 'system.docker', DOCKER);
		await signIn(page, server, admin);
		await openSettings(page, server);
		const mem = page.getByLabel('Memory limit (MB)');
		await expect(mem).toHaveAccessibleDescription(/This server has 1,024 MB in total\. At least 32 MB\./);
		await expect(mem).toHaveAccessibleDescription(/With no memory limit, one app that uses too much memory/);
		await expect(page.getByLabel('CPU limit (CPUs)')).toHaveAttribute('inputmode', 'decimal');
		await expect(page.getByLabel('CPU limit (CPUs)')).toHaveAccessibleDescription(/This server has 2 CPUs\./);
		const sw = page.getByRole('switch', { name: 'No new privileges' });
		await expect(sw).not.toBeChecked();
		await sw.check();
		await expect(sw).toBeChecked();
		await expectNoAxeViolations(page, 'settings, resources');
	});

	test('field errors: over the host, wrong CPU step; nothing is sent; typed input kept', async ({ page, server, admin }) => {
		seedLive(server);
		await mockAction(page, 'system.docker', DOCKER);
		await signIn(page, server, admin);
		await openSettings(page, server);
		const reqs = countApiRequests(page);
		await page.getByLabel('Memory limit (MB)').fill('4096');
		await page.getByLabel('CPU limit (CPUs)').fill('0.07');
		await page.getByRole('button', { name: 'Save resources' }).click();
		const alert = page.getByRole('alert').filter({ hasText: '2 problems. Nothing was saved.' });
		await expect(alert).toBeFocused();
		await expect(page.getByLabel('Memory limit (MB)')).toHaveAccessibleDescription(/Over this server's total of 1,024 MB/);
		await expect(page.getByLabel('Memory limit (MB)')).toHaveAttribute('aria-invalid', 'true');
		await expect(page.getByLabel('CPU limit (CPUs)')).toHaveAccessibleDescription(/Use steps of 0\.05, between 0\.05 and 2 CPUs\./);
		await expect(page.getByLabel('Memory limit (MB)')).toHaveValue('4096');
		await expectNoAxeViolations(page, 'settings, resources errors');
		expect(reqs.seen.filter((p) => p.endsWith('set_resources'))).toEqual([]);
	});

	test('a valid save sends the complete set, always with no_new_privileges, and offers Deploy now', async ({ page, server, admin }) => {
		seedLive(server);
		await mockAction(page, 'system.docker', DOCKER);
		const sent: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/services.set_resources', (r) => {
			sent.push(JSON.parse(r.request().postData() ?? '{}'));
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { applied: true, service: serviceFixture({ project: 'shop', name: 'api', memory_mb: 256, cpus_milli: 500, no_new_privileges: true }) } }) });
		});
		await signIn(page, server, admin);
		await openSettings(page, server);
		await page.getByLabel('Memory limit (MB)').fill('256');
		await page.getByLabel('CPU limit (CPUs)').fill('0.5');
		await page.getByRole('switch', { name: 'No new privileges' }).check();
		await page.getByRole('button', { name: 'Save resources' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. The limits apply at the next deploy: memory 256 MB, CPU 0.5, no new privileges on.' })).toBeVisible();
		// Save is at the foot of the section and the result at its top: the keyboard goes to the result.
		await expect(page.getByRole('status').filter({ hasText: 'Saved. The limits apply' })).toBeFocused();
		expect(sent[0]).toEqual({ service: REF, memory_mb: 256, cpus_milli: 500, no_new_privileges: true });
		await expect(page.getByRole('button', { name: 'Deploy now' })).toBeVisible();
		// Clearing both limits sends no limit at all, and still says no_new_privileges.
		await page.getByLabel('Memory limit (MB)').fill('');
		await page.getByLabel('CPU limit (CPUs)').fill('');
		await page.getByRole('switch', { name: 'No new privileges' }).uncheck();
		await page.getByRole('button', { name: 'Save resources' }).click();
		await expect.poll(() => sent.length).toBe(2);
		expect(sent[1]).toEqual({ service: REF, no_new_privileges: false });
		// The answer scrolls to its message: the audit waits for that, or it moves the page while axe measures it.
		await expect(page.getByRole('status').filter({ hasText: 'no memory limit' })).toBeFocused();
		await expectNoAxeViolations(page, 'settings, resources saved');
	});

	test('without Docker the save is refused honestly and the form keeps what was typed', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		seedLive(server);
		await signIn(page, server, admin);
		await openSettings(page, server);
		await expect(page.getByLabel('Memory limit (MB)')).toHaveAccessibleDescription(/^Empty means no limit\. At least 32 MB\./); // no totals known: none claimed
		await page.getByLabel('Memory limit (MB)').fill('256');
		await page.getByRole('button', { name: 'Save resources' }).click();
		await expect(page.getByRole('alert').filter({ hasText: 'Nothing was saved' })).toBeVisible();
		await expect(page.getByLabel('Memory limit (MB)')).toHaveValue('256');
	});
});

test.describe('Settings: Network, Storage and Strategy', () => {
	test('what is saved and not deployed yet is named on the service page', async ({ page, server, admin }) => {
		await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', pending_changes: ['environment', 'files', 'memory'], memory_mb: 256 }), [deployFixture({ number: 1, active: true, was_live: true })]);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/${REF}`);
		await expect(page.getByTestId('pending-changes')).toContainText('Saved, not deployed yet: variables, config files and memory limit. The next deploy applies them.');
	});

	test('Network names the service and the project', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openSettings(page, server, 'network');
		await expect(page.getByTestId('network-text')).toContainText('Other services in project shop reach this service at api.');
		await expect(page.getByTestId('network-text')).toContainText('During a blue-green deploy, the name also answers from the new version until the old one stops.');
	});

	test('Storage empty; an added volume is "Added, not saved"; Save asks for no code; then it applies at the next deploy and stop-first is forced', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080 }); // not deployed yet: a saved mount "applies at next deploy"
		await signIn(page, server, admin);
		await openSettings(page, server, 'storage');
		await expect(page.getByTestId('storage-empty')).toContainText('No mounts');
		await expect(page.getByTestId('storage-notices')).toContainText('A volume is copied only when you back it up, by hand or on a schedule, under Volume backups on this page');
		await expectNoAxeViolations(page, 'settings, storage empty');
		// Enter in an Add field adds the volume only: nothing is saved and no code is asked for.
		const reqs = countApiRequests(page);
		await page.getByLabel('Volume name').fill('data');
		await page.getByLabel('Path in the container').first().fill('/var/lib/data');
		await page.getByLabel('Path in the container').first().press('Enter');
		const r = page.locator('tr[data-mount="data"]');
		await expect(r).toContainText('○ Added, not saved');
		await expect(page.getByTestId('storage-unsaved')).toBeVisible();
		await expect(dialog(page, 'Confirm it is you')).toHaveCount(0);
		expect(reqs.seen.filter((p) => p.endsWith('set_volumes'))).toEqual([]);
		await expect(page.getByTestId('storage-forces')).toContainText('data is writable');
		await expectNoAxeViolations(page, 'settings, storage with an unsaved row');
		// Discard and Remove and Undo keep the same button, so focus is not lost.
		await r.getByRole('button', { name: 'Discard data' }).click();
		await expect(r).toHaveCount(0);
		await page.getByLabel('Volume name').fill('data');
		await page.getByLabel('Path in the container').first().fill('/var/lib/data');
		await page.getByRole('button', { name: 'Add volume' }).click();
		// Save: no code, although the one of the sign-in is old.
		expireStepUp(server);
		await page.getByRole('button', { name: 'Save storage' }).click();
		await expect(page.getByRole('status').filter({ hasText: 'Saved. The new mounts apply at the next deploy.' })).toContainText('Because data is writable, the next deploy runs stop-first: the app is briefly down.');
		await expect(r).toContainText('◆ Saved, applies at next deploy');
		await expect(page.getByTestId('storage-forces')).toHaveText('◆ data is writable, so deploys run stop-first.');
		await expect(page.getByRole('button', { name: 'Deploy now' })).toBeVisible();
		await expect(page.getByTestId('storage-unsaved')).toHaveCount(0);
		await expect(dialog(page, 'Confirm it is you')).toHaveCount(0);
		const settings = page.getByRole('navigation', { name: 'Settings of api' });
		await settings.getByRole('link', { name: 'Deploy' }).click();
		// Strategy: blue-green is aria-disabled with its reason; a click or an arrow key that checks it is undone.
		const bg = page.getByRole('radio', { name: 'Blue-green' });
		const sf = page.getByRole('radio', { name: 'Stop-first' });
		await expect(bg).toHaveAttribute('aria-disabled', 'true');
		await expect(sf).toBeChecked();
		await expect(bg).toHaveAccessibleDescription(/Stop-first is forced: this service has a writable mount \(data at \/var\/lib\/data\)/);
		await bg.click({ force: true });
		await expect(sf).toBeChecked();
		await expect(bg).not.toBeChecked();
		await sf.focus();
		await page.keyboard.press('ArrowUp');
		await expect(sf).toBeChecked();
		await expect(bg).not.toBeChecked();
		await expectNoAxeViolations(page, 'settings, strategy forced');
		await settings.getByRole('link', { name: 'Volumes and backups' }).click();
		// Removing the volume: "Removed, not saved", undone, and a saved removal leaves it detached with its data kept.
		await r.getByRole('button', { name: 'Remove data' }).click();
		await expect(r).toContainText('Removed, not saved');
		await expect(r.locator('[data-icon="warn"]')).toHaveCount(1);
		await expect(r.getByRole('button', { name: 'Undo remove data' })).toBeFocused();
		await r.getByRole('button', { name: 'Undo remove data' }).click();
		await expect(r).toContainText('◆ Saved, applies at next deploy');
		await r.getByRole('button', { name: 'Remove data' }).click();
		// The code just given is good for five minutes: no second prompt.
		await page.getByRole('button', { name: /Save storage/ }).click();
		await expect(r).toContainText('⊘ Detached, data kept');
		await expect(r.getByRole('button', { name: 'Reattach data' })).toBeVisible();
		await settings.getByRole('link', { name: 'Deploy' }).click();
		await expect(page.getByRole('radio', { name: 'Blue-green' })).not.toHaveAttribute('aria-disabled', 'true');
		await settings.getByRole('link', { name: 'Volumes and backups' }).click();
		await expectNoAxeViolations(page, 'settings, storage detached');
	});

	test('leaving with unsaved storage rows asks first; Cancel has the focus and keeps the rows', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openSettings(page, server, 'storage');
		await page.getByLabel('Volume name').fill('data');
		await page.getByLabel('Path in the container').first().fill('/data');
		await page.getByRole('button', { name: 'Add volume' }).click();
		await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }).click();
		const d = dialog(page, 'Leave this page?');
		await expect(d).toContainText('unsaved storage changes for shop/api');
		await expect(d.getByRole('button', { name: 'Cancel' })).toBeFocused();
		await expectNoAxeViolations(page, 'storage, leave dialog');
		await page.keyboard.press('Escape');
		await expect(page.locator('tr[data-mount="data"]')).toBeVisible();
		await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }).click();
		await d.getByRole('button', { name: 'Leave and discard' }).click();
		await expect(page.getByRole('heading', { name: 'Deploys', level: 2 })).toBeVisible();
	});

	test('a bind mount refused at save (the server says bind mounts are off): the form turns into the "off" note and the row is dropped', async ({ page, server, admin }) => {
		seedLive(server);
		// The page believes they are on; the server refuses (the fallback path).
		await mockAction(page, 'system.docker', { ...DOCKER, binds_enabled: true });
		await page.route('**/api/v1/actions/services.set_volumes', (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'Bind mounts are off on this server: start ServerDock with --bind-root DIR' } }) }));
		await signIn(page, server, admin);
		await openSettings(page, server, 'storage');
		await page.getByLabel('Folder on this server').fill('/srv/serverdock/binds/site');
		await page.getByLabel('Path in the container').last().fill('/usr/share/site');
		await page.getByRole('button', { name: 'Add bind mount' }).click();
		await expect(page.locator('tr[data-mount="/srv/serverdock/binds/site"]')).toContainText('Added, not saved');
		await page.getByRole('button', { name: /Save storage/ }).click(); // the session is fresh
		await expect(page.getByTestId('binds-off')).toContainText('Bind mounts are off on this server.');
		await expect(page.getByRole('alert').filter({ hasText: 'Nothing was saved. Bind mounts are off' })).toBeVisible();
		await expect(page.locator('tr[data-mount="/srv/serverdock/binds/site"]')).toHaveCount(0);
		await expect(page.getByRole('link', { name: /How to turn them on/ })).toBeVisible();
		await expectNoAxeViolations(page, 'storage, bind mounts off');
	});

	test('add errors name the field and keep what was typed', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openSettings(page, server, 'storage');
		await page.getByLabel('Volume name').fill('Bad Name');
		await page.getByLabel('Path in the container').first().fill('data');
		await page.getByRole('button', { name: 'Add volume' }).click();
		await expect(page.getByLabel('Volume name')).toHaveAttribute('aria-invalid', 'true');
		await expect(page.getByLabel('Volume name')).toBeFocused();
		await expect(page.getByLabel('Path in the container').first()).toHaveAttribute('aria-invalid', 'true');
		await expect(page.getByLabel('Volume name')).toHaveValue('Bad Name');
		await expectNoAxeViolations(page, 'storage, add errors');
	});
});

test.describe('Delete service with volumes', () => {
	test('without volumes the dialog is as before, with the danger button; with volumes it lists them and names the consequence', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openSettings(page, server, 'delete');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const plain = dialog(page, 'Delete shop/api?');
		await expect(plain).not.toContainText('This service has volumes');
		await expectDialogStart(plain);
		await expect(plain.getByRole('button', { name: 'Delete service' })).toHaveClass(/danger-confirm/);
		await page.keyboard.press('Escape');
		await expect(plain).toBeHidden();

		await addVolume(page, server, [{ kind: 'volume', name: 'data', target: '/var/lib/data' }]);
		await page.reload();
		await expect(page.getByRole('heading', { name: 'Danger zone', level: 2 })).toBeVisible();
		const opener = page.getByRole('button', { name: 'Delete service' });
		await opener.click();
		const d = dialog(page, 'Delete shop/api?');
		await expect(d).toContainText('This service has volumes:');
		await expect(d).toContainText('data, at /var/lib/data');
		await expect(d).toContainText('bind mounts) are never deleted');
		const box = page.getByRole('dialog').getByRole('checkbox', { name: 'Also delete these volumes and their data' });
		await expect(box).not.toBeChecked();
		await expectDialogStart(d);
		await expect(d.getByRole('button', { name: 'Delete shop/api, keep volumes' })).toBeVisible();
		await expectNoAxeViolations(page, 'delete dialog with volumes');
		await box.check();
		await expect(box).toHaveAccessibleDescription(/The data in this volume is deleted and cannot be recovered\./);
		await expect(dialog(page, 'Delete shop/api and its data?')).toBeVisible();
		await expect(page.getByRole('dialog').getByRole('button', { name: 'Delete shop/api and its volumes' })).toBeVisible();
		await expectNoAxeViolations(page, 'delete dialog, also delete checked');
		await page.keyboard.press('Escape');
		await expect(opener).toBeFocused();
	});

	test("a preview's volumes are deleted with the service: nothing to tick", async ({ page, server, admin }) => {
		seedLive(server);
		server.sql("UPDATE projects SET environment = 'pr-7', environment_of = 'base' WHERE name = 'shop'");
		await signIn(page, server, admin);
		await addVolume(page, server, [{ kind: 'volume', name: 'data', target: '/var/lib/data' }]);
		const sent: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/services.delete', (r) => {
			sent.push(JSON.parse(r.request().postData() ?? '{}'));
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { service: REF, job: 77, status: 'queued' } }) });
		});
		await openSettings(page, server, 'delete');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const d = dialog(page, 'Delete shop/api?');
		await expect(d).toContainText('they are deleted with it');
		await expect(d.getByRole('checkbox', { name: 'Also delete these volumes and their data' })).toHaveCount(0);
		await d.getByLabel('Type shop/api to confirm').fill(REF);
		await d.getByRole('button', { name: 'Delete shop/api and its volumes' }).click();
		await expect(page).toHaveURL(/\/services$/);
		expect(sent[0]).toEqual({ service: REF, delete_volumes: true, volumes: ['data'] });
	});

	test('unchecked keeps the volumes (no delete_volumes is sent); checked sends it; the Services list shows the result', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await addVolume(page, server, [{ kind: 'volume', name: 'data', target: '/var/lib/data' }]);
		const sent: Record<string, unknown>[] = [];
		await page.route('**/api/v1/actions/services.delete', (r) => {
			sent.push(JSON.parse(r.request().postData() ?? '{}'));
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { service: REF, job: 77, status: 'queued' } }) });
		});
		await mockAction(page, 'services.delete_result', { service: REF, state: 'succeeded', volumes: ['data: kept (delete_volumes was off)'] });
		for (const checked of [false, true]) {
			sent.length = 0;
			await openSettings(page, server, 'delete');
			await page.getByRole('button', { name: 'Delete service' }).click();
			const d = dialog(page, /^Delete shop\/api/);
			if (checked) await d.getByRole('checkbox', { name: 'Also delete these volumes and their data' }).check();
			await d.getByLabel('Type shop/api to confirm').fill(REF);
			await d.getByRole('button', { name: /^Delete shop\/api/ }).click();
			await expect(page).toHaveURL(/\/services$/);
			expect(sent[0]).toEqual(checked ? { service: REF, delete_volumes: true, volumes: ['data'] } : { service: REF });
			// After the delete, focus is on the page status, which says what was queued.
			await expect(page.getByRole('status').filter({ hasText: /Delete(d| of) shop\/api/ })).toBeFocused();
			await page.getByRole('button', { name: 'Refresh' }).click();
			const res = page.getByTestId('delete-result');
			await expect(res).toContainText('Deleted shop/api.');
			await expect(res).toContainText('data: kept (delete_volumes was off)');
			await expectNoAxeViolations(page, 'services, delete result');
		}
	});
});

test.describe('Settings > Registries', () => {
	test('empty, add with errors, add, edit keeping the password, replace, delete; the password is never shown', async ({ page }) => {
		test.setTimeout(120_000);
		const server = await startServer({ allowLoopbackRegistry: true });
		try {
			const admin = await server.firstRun();
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}/settings/registries`);
			await expect(page.getByRole('heading', { name: 'Registries', level: 1 })).toBeVisible();
			await expectSettingsCrumb(page, 'Registries');
			await expect(page.getByTestId('registries-empty')).toContainText('No registries yet');
			await expectNoAxeViolations(page, 'registries, empty');
			await page.getByRole('button', { name: 'Add registry' }).click();
			const add = page.getByRole('dialog', { name: 'Add registry' });
			await expect(add).toBeVisible();
			// The private-address text is always there and is the checkbox's description; it gets stronger when ticked.
			const priv = add.getByRole('checkbox', { name: 'Allow private addresses' });
			await expect(priv).toHaveAccessibleDescription(/Off: ServerDock refuses a registry whose name resolves to a private or local address/);
			await priv.check();
			await expect(priv).toHaveAccessibleDescription(/On: this host may resolve to a private address/);
			await priv.uncheck();
			// The password hint starts with the least-privilege advice (plan 0009 step 12), and the field's description begins with it.
			await expect(add.getByLabel('Password or token')).toHaveAccessibleDescription(/^Use a pull-only, least-privilege token, not an account password\. Stored encrypted\. It is never shown again\./);
			// Errors: a URL as the host, a user name with no password.
			await add.getByLabel('Registry host').fill('https://ghcr.io/org');
			await add.getByLabel('User name (optional)').fill('deploy-bot');
			await add.getByRole('button', { name: 'Add registry', exact: true }).click();
			await expect(add.getByRole('alert').filter({ hasText: '2 problems. Nothing was saved.' })).toBeFocused();
			await expect(add.getByLabel('Registry host')).toHaveAttribute('aria-invalid', 'true');
			await expect(add.getByLabel('Password or token')).toHaveAttribute('aria-invalid', 'true');
			await expect(add.getByLabel('Password or token')).toHaveAttribute('autocomplete', 'new-password');
			await expectNoAxeViolations(page, 'registries, errors');
			// Add for real (a loopback registry, the server allows it for tests).
			await add.getByLabel('Registry host').fill('127.0.0.1:5000');
			await add.getByLabel('Password or token').fill('registry-password-1');
			await add.getByRole('button', { name: 'Add registry', exact: true }).click();
			const tr = page.locator('tr[data-registry="127.0.0.1:5000"]:visible, [data-registry="127.0.0.1:5000"]:visible').first();
			await expect(tr).toContainText('deploy-bot');
			await expect(tr).toContainText(narrow(page) ? 'password set' : '● Set');
			await expect(tr).toContainText(narrow(page) ? 'private addresses blocked' : '● Blocked');
			await expect(page.getByRole('status').filter({ hasText: 'Added 127.0.0.1:5000.' })).toBeFocused();
			expect(await page.evaluate(() => document.documentElement.outerHTML)).not.toContain('registry-password-1');
			await expectNoAxeViolations(page, 'registries, filled');
			// Edit: the password stays unless Replace is ticked (one control).
			const bodies: string[] = [];
			page.on('request', (rq) => rq.url().endsWith('registries.set') && bodies.push(rq.postData() ?? ''));
			const edits = rowButton(page, tr.getByRole('button', { name: 'Edit 127.0.0.1:5000' }), '127.0.0.1:5000', 'Edit');
			await edits.press();
			const edit = page.getByRole('dialog', { name: 'Edit 127.0.0.1:5000' });
			await expect(edit.getByLabel('Registry host')).toHaveJSProperty('readOnly', true);
			await expect(edit.getByLabel(/password or token/i)).toHaveCount(0);
			await edit.getByLabel('User name (optional)').fill('renamed-bot');
			await edit.getByRole('button', { name: 'Save changes' }).click();
			await expect(tr).toContainText('renamed-bot');
			expect(JSON.parse(bodies[0])).toEqual({ host: '127.0.0.1:5000', allow_private: false, keep_secret: true, username: 'renamed-bot' });
			await edits.press();
			const edit2 = page.getByRole('dialog', { name: 'Edit 127.0.0.1:5000' });
			await edit2.getByRole('checkbox', { name: 'Replace the saved password' }).check();
			await expect(edit2.getByLabel('New password or token')).toBeFocused();
			await expectNoAxeViolations(page, 'registries, edit replace');
			await edit2.getByRole('button', { name: 'Cancel' }).click();
			await expect(edits.opener).toBeFocused();
			// Delete: a dialog that names the host, Cancel has the focus, Escape gives focus back; then it is gone.
			const delRow = rowButton(page, tr.getByRole('button', { name: 'Delete 127.0.0.1:5000' }), '127.0.0.1:5000', 'Delete');
			const del = delRow.opener;
			await delRow.press();
			const d = dialog(page, 'Delete the registry 127.0.0.1:5000?');
			await expect(d).toContainText('cannot pull private images until you add the registry again');
			await expect(d.getByRole('button', { name: 'Cancel' })).toBeFocused();
			await expect(d.getByRole('button', { name: 'Delete 127.0.0.1:5000' })).toHaveClass(/danger-confirm/);
			await expectNoAxeViolations(page, 'registries, delete dialog');
			await page.keyboard.press('Escape');
			await expect(del).toBeFocused();
			await delRow.press();
			await d.getByRole('button', { name: 'Delete 127.0.0.1:5000' }).click();
			await expect(page.getByRole('status').filter({ hasText: 'Deleted 127.0.0.1:5000' })).toBeFocused();
			await expect(page.getByTestId('registries-empty')).toBeVisible();
		} finally {
			await server.stop();
		}
	});

	test('the page asks once and sends nothing while idle; the targets are 44 px', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/registries`);
		await expect(page.getByTestId('registries-empty')).toBeVisible();
		const reqs = countApiRequests(page);
		await page.waitForTimeout(3000);
		expect(reqs.seen.filter((p) => !p.endsWith('/actions/system.info'))).toEqual([]);
		const small = await page.evaluate(() => [...document.querySelectorAll<HTMLElement>('main button, main a[href]')].filter((e) => e.getBoundingClientRect().width > 0 && e.getBoundingClientRect().height < parseFloat(getComputedStyle(document.documentElement).getPropertyValue('--target')) * 16 - 0.5).map((e) => e.textContent?.trim()));
		expect(small).toEqual([]);
	});
});

test.describe('Overview: the Docker fact, its entries and the bind warnings on ShieldDock', () => {
	test('Docker 28 or later: the fact shows the version and nothing warns', async ({ page, server, admin }) => {
		await mockAction(page, 'system.docker', DOCKER);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await homeLoaded(page);
		await expect(attentionKind(page, 'engine')).toHaveCount(0);
		await expectNoAxeViolations(page, 'projects, docker 28');
		await page.goto(`${server.baseURL}/infrastructure`);
		await expect(page.locator('[data-fact="docker"]')).toContainText('28.0.1');
		await expect(page.locator('main')).not.toContainText('1,024'); // Docker's own memory figure is not mixed into the host's
		await expectNoAxeViolations(page, 'monitoring, docker 28');
	});

	test('pre-28 is a standing warning with a link; a version change has Acknowledge, which moves focus to the heading and clears the entry', async ({ page, server, admin }) => {
		seedLive(server);
		await mockAction(page, 'system.docker', { ...DOCKER, engine: '27.5.1', api: '1.47', pre_28: true, changed: true, acknowledged: '26.1.0' });
		let acked = '';
		await page.route('**/api/v1/actions/system.docker_ack', (r) => {
			acked = JSON.parse(r.request().postData() ?? '{}').version;
			return r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { acknowledged: acked } }) });
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(attentionKind(page, 'engine')).toContainText('Docker 27.5.1 is older than 28');
		await expect(attentionKind(page, 'engine').getByRole('link', { name: /Read about this/ })).toBeVisible();
		const entry = attentionKind(page, 'docker');
		await expect(entry).toContainText('Docker changed from 26.1.0 to 27.5.1 since you last acknowledged it.');
		await expectNoAxeViolations(page, 'overview, version change');
		await entry.getByRole('button', { name: 'Acknowledge Docker version change (27.5.1)' }).click();
		await expect.poll(() => acked).toBe('27.5.1');
		await expect(attentionKind(page, 'docker')).toHaveCount(0);
		await expect(page.getByRole('heading', { name: 'Needs attention' })).toBeFocused();
		await expect(page.getByRole('status').filter({ hasText: 'Docker version 27.5.1 acknowledged. The entry is gone.' })).toBeVisible();
		await expectNoAxeViolations(page, 'overview, acknowledged');
	});

	test('an out-of-memory entry names the deploy and whether it was the live version, and the Services list shows the out-of-memory line (the memory column is gone)', async ({ page, server, admin }) => {
		const svc = serviceFixture({ project: 'shop', name: 'api', memory_mb: 256, last_oom_at: '2026-11-22T14:02:00Z', oom: { at: '2026-11-22T14:02:00Z', deploy: 13, live: false, memory_mb: 256 } });
		await mockServices(page, [svc, serviceFixture({ project: 'shop', name: 'db', state: 'running' })]);
		await mockAction(page, 'system.docker', DOCKER);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await expect(page.getByTestId('needs-attention')).toContainText('A process in shop/api ran out of memory at 2026-11-22 14:02 UTC (deploy #13, not the live version, memory limit 256 MB).');
		await page.goto(`${server.baseURL}/services`);
		const api = page.locator('[data-row="shop/api"]:visible');
		await expect(api).toContainText('Out of memory 14:02 UTC');
		await expect(page.locator('[data-row="shop/db"]:visible')).not.toContainText('Out of memory');
		await expect(page.getByRole('columnheader', { name: 'Memory' })).toHaveCount(0);
		await expectNoAxeViolations(page, 'services list, out-of-memory line');
	});
});

test.describe('Roll back: variables warnings', () => {
	async function openDeploys(page: Page, server: TestServer) {
		await page.goto(`${server.baseURL}/services/${REF}/deploys`);
		await expect(page.getByRole('heading', { name: 'Deploys', level: 2 })).toBeVisible();
	}
	const askRollback = async (page: Page) => {
		await page.locator('[data-row="1"]:visible').getByRole('button', { name: 'Roll back to #1' }).click();
		return dialog(page, 'Roll back shop/api to #1?');
	};

	test('same variables: it names the version, no warning', async ({ page, server, admin }) => {
		seedHistory(server);
		await mockAction(page, 'deploys.get', { ...deployGetFixture({ deploy: { number: 1, status: 'succeeded', stage: 'done', was_live: true } }), config: { env_version: 6 } });
		await mockAction(page, 'services.env_get', { service: REF, version: 6, live_version: 6, applied: true, lost: false, vars: [] });
		await signIn(page, server, admin);
		await openDeploys(page, server);
		const d = await askRollback(page);
		await expect(d).toContainText('It runs with environment version 6, the version in use now.');
		await expect(d).not.toContainText('differs');
		await expectDialogStart(d);
		await expectNoAxeViolations(page, 'rollback, same variables');
	});

	test('the environment differs: a warning with a symbol and words', async ({ page, server, admin }) => {
		seedHistory(server);
		await mockAction(page, 'deploys.get', { ...deployGetFixture({ deploy: { number: 1, status: 'succeeded', stage: 'done', was_live: true } }), config: { env_version: 4 } });
		await mockAction(page, 'services.env_get', { service: REF, version: 6, live_version: 6, applied: true, lost: false, vars: [] });
		await signIn(page, server, admin);
		await openDeploys(page, server);
		const d = await askRollback(page);
		await expect(d).toContainText('It runs with environment version 4.');
		await expect(d.locator('[data-icon="warn"]')).toHaveCount(1);
		await expect(d).toContainText('Version 4 differs from the current variables (version 6). This brings back the variables of version 4, including secrets you replaced since.');
		await expectNoAxeViolations(page, 'rollback, env differs');
		await page.keyboard.press('Escape');
		await expect(d).toBeHidden();
	});

	test('the target ran with no variables: it says the app may not start and the saved variables are not changed', async ({ page, server, admin }) => {
		seedHistory(server);
		await mockAction(page, 'services.env_get', { service: REF, version: 6, live_version: 6, applied: true, lost: false, vars: [] });
		await signIn(page, server, admin);
		await openDeploys(page, server);
		const d = await askRollback(page);
		await expect(d).toContainText('ran with no variables');
		await expect(d).toContainText('it may not start. Your saved variables are not changed.');
		await expectNoAxeViolations(page, 'rollback, no variables');
	});

	test('other config files: a warning names what the rollback runs with', async ({ page, server, admin }) => {
		seedHistory(server);
		await mockAction(page, 'deploys.get', { ...deployGetFixture({ deploy: { number: 1, status: 'succeeded', stage: 'done', was_live: true } }), config: { env_version: 6, file_version: 2 } });
		await mockAction(page, 'services.env_get', { service: REF, version: 6, live_version: 6, applied: true, lost: false, vars: [] });
		await mockAction(page, 'services.files_get', { service: REF, version: 3, applied: true, lost: false, files: [] });
		await signIn(page, server, admin);
		await openDeploys(page, server);
		const d = await askRollback(page);
		await expect(d.locator('[data-icon="warn"]')).toHaveCount(1);
		await expect(d).toContainText('The rollback runs with config files version 2, which may include secrets you replaced since, not with the files saved now (version 3). Your saved files are not changed.');
	});

	test('if the variables cannot be checked the dialog says so', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		seedHistory(server);
		await page.route('**/api/v1/actions/services.env_get', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"x"}}' }));
		await signIn(page, server, admin);
		await openDeploys(page, server);
		const d = await askRollback(page);
		await expect(d).toContainText('could not check which variables this rollback runs with');
	});
});

test.describe('Deploy detail: configuration and out of memory', () => {
	test('a failed deploy with oom shows the environment, limits, mounts and what to do', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 13, status: 'queued' }] });
		const base = deployGetFixture({
			deploy: { number: 13, image_ref: 'nginx:1.27', status: 'failed', stage: 'health', strategy: 'stop_first', reason_code: 'oom', reason: 'the new version ran out of memory (its memory limit is 256 MB)', app_safe: 'yes', finished_at: '2026-12-02T14:00:00.000Z' },
			stages: stageRows('stop_first', 5, 'failed', 'Out of memory: the container was killed at its 256 MB limit.')
		});
		await mockAction(page, 'deploys.get', {
			...base,
			config: { env_version: 6, memory_mb: 256, cpus_milli: 500, no_new_privileges: false, strategy_forced: true, mounts: [{ kind: 'volume', source: 'data', target: '/var/lib/data' }, { kind: 'bind', source: '/srv/binds/site', target: '/usr/share/site', read_only: true }] }
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/${REF}/deploys/13`);
		await expect(page.getByTestId('deploy-reason')).toContainText('ran out of memory (its memory limit is 256 MB)');
		await expect(page.getByTestId('why-sentence')).toHaveText('The app stopped because it reached its 256 MB memory limit.');
		await expect(page.getByTestId('why-note')).toHaveText('The app has no memory limit now.');
		await expect(page.getByTestId('deploy-env')).toContainText('Version 6');
		await expect(page.getByTestId('deploy-memory')).toHaveText('256 MB');
		await expect(page.getByTestId('deploy-cpus')).toHaveText('0.5 CPUs');
		await expect(page.getByTestId('deploy-mounts')).toContainText('data at /var/lib/data, read-write');
		await expect(page.getByTestId('deploy-mounts')).toContainText('/srv/binds/site (bind) at /usr/share/site, read-only');
		await expect(page.getByTestId('this-deploy')).toContainText('Stop-first (forced by a writable mount)');
		await expectNoAxeViolations(page, 'deploy detail, oom');
	});

	test('a deploy with no recorded configuration says so and claims no cause', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', deploys: [{ number: 3, status: 'queued' }] });
		await mockAction(page, 'deploys.get', deployGetFixture({ deploy: { number: 3, status: 'succeeded', stage: 'done', active: true, was_live: true, finished_at: '2026-12-02T14:00:00.000Z' }, stages: stageRows('blue_green', 8, 'ok') }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/${REF}/deploys/3`);
		await expect(page.getByTestId('deploy-env')).toHaveText('None: this deploy ran with no variables of its own.');
		// No record: no cause is claimed and no value is guessed.
		for (const id of ['deploy-memory', 'deploy-cpus', 'deploy-nnp', 'deploy-mounts']) await expect(page.getByTestId(id)).toHaveText('Not recorded for this deploy');
		await expectNoAxeViolations(page, 'deploy detail, pre-M3b');
	});
});

test('keyboard only: Resources are reachable and saved with the keyboard', async ({ page, server, admin }) => {
	seedLive(server);
	await mockAction(page, 'system.docker', DOCKER);
	await signIn(page, server, admin);
	await openSettings(page, server);
	await tabToElement(page, page.getByLabel('Memory limit (MB)'), 'Memory limit');
	await page.keyboard.type('64');
	await tabToElement(page, page.getByRole('switch', { name: 'No new privileges' }), 'the switch');
	await page.keyboard.press('Space');
	await expect(page.getByRole('switch', { name: 'No new privileges' })).toBeChecked();
});

test.describe('Review fixes', () => {
	test('a detached volume is listed from the server before the page loads, and the delete dialog offers it', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await addVolume(page, server, [{ kind: 'volume', name: 'data', target: '/var/lib/data' }]);
		await addVolume(page, server, []); // detached: its data is kept
		await openSettings(page, server, 'delete');
		const r = page.locator('tr[data-mount="data"]');
		await expect(r).toContainText('⊘ Detached, data kept');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const d = dialog(page, 'Delete shop/api?');
		await expect(d).toContainText('data (detached: removed from the service earlier, data still on this server)');
		await expect(d.getByRole('checkbox', { name: 'Also delete these volumes and their data' })).toBeVisible();
		await expect(d).not.toContainText('○');
		await expectNoAxeViolations(page, 'delete dialog, detached volume only');
	});

	test('bind mounts show as off from the start, and the host warnings are on the ShieldDock page', async ({ page, server, admin }) => {
		seedLive(server);
		await mockAction(page, 'system.docker', { ...DOCKER, binds_enabled: false });
		await signIn(page, server, admin);
		await openSettings(page, server, 'storage');
		await expect(page.getByTestId('binds-off')).toContainText('Bind mounts are off on this server.');
		await expect(page.getByRole('button', { name: 'Add bind mount' })).toHaveCount(0);
		await page.unroute('**/api/v1/actions/system.docker');
		await mockAction(page, 'system.docker', { ...DOCKER, binds_enabled: true, bind_warnings: ['the bind root /srv/b is on the filesystem mounted at / without nosuid and nodev'] });
		await page.goto(`${server.baseURL}/shield`);
		await expect(page.getByTestId('bind-warnings')).toContainText('without nosuid and nodev');
		await expectNoAxeViolations(page, 'ShieldDock, bind warnings');
	});

	test('a mount whose state cannot be checked says unknown', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await mockServiceDetail(
			page,
			serviceFixture({ project: 'shop', name: 'api', active_deploy: 1, pending_changes: ['storage'], volumes: [{ kind: 'volume', name: 'data', target: '/data' }] }),
			[deployFixture({ number: 1, active: true, was_live: true })]
		);
		await page.route('**/api/v1/actions/deploys.get', (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"internal","message":"x"}}' }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/services/${REF}/settings?part=storage`);
		await expect(page.locator('tr[data-mount="data"]')).toContainText('◌ Unknown');
	});

	test('acknowledging with no services: the entry goes and focus lands on the status', async ({ page, server, admin }) => {
		await mockChecks(page, 'ok'); // the clock is fine, so the whole section goes with the entry
		await mockAction(page, 'shield.status', { checks: [], access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts: [], alerts_delivered: true, app_protection: 'not_available' }); // and ShieldDock adds none
		await mockAction(page, 'system.docker', { ...DOCKER, engine: '28.0.1', changed: true, acknowledged: '27.5.1' });
		await mockAction(page, 'system.docker_ack', { acknowledged: '28.0.1' });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		await page.getByRole('button', { name: 'Acknowledge Docker version change (28.0.1)' }).click();
		await expect(attentionKind(page, 'docker')).toHaveCount(0);
		const status = page.getByRole('status').filter({ hasText: 'Docker version 28.0.1 acknowledged' });
		await expect(status).toBeFocused();
	});

	test('a click on the forced Blue-green radio says why nothing changed', async ({ page, server, admin }) => {
		seedService(server, { project: 'shop', name: 'api', containerPort: 8080 });
		await signIn(page, server, admin);
		await addVolume(page, server, [{ kind: 'volume', name: 'data', target: '/data' }]);
		// A forced click does not wait for the target to stand still. The app scrolls smoothly, so the click could be aimed
		// at the radio while the scroll to it was still under way and land beside it: nothing scrolls smoothly here.
		await page.emulateMedia({ reducedMotion: 'reduce' });
		await openSettings(page, server, 'general');
		await page.getByRole('radio', { name: 'Blue-green' }).click({ force: true });
		await expect(page.getByRole('status').filter({ hasText: 'Blue-green is not available: a writable mount forces stop-first.' })).toBeVisible();
		await expect(page.getByRole('radio', { name: 'Stop-first' })).toBeChecked();
	});

	test('the no-memory warning shows only while the field is empty', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await openSettings(page, server);
		await expect(page.getByText('With no memory limit, one app')).toBeVisible();
		await page.getByLabel('Memory limit (MB)').fill('128');
		await expect(page.getByText('With no memory limit, one app')).toHaveCount(0);
	});

	test('a failed delete still shows what happened to each volume', async ({ page, server, admin }) => {
		seedLive(server);
		await signIn(page, server, admin);
		await page.route('**/api/v1/actions/services.delete', (r) => r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { service: REF, job: 5, status: 'queued' } }) }));
		await mockAction(page, 'services.delete_result', { service: REF, state: 'failed', volumes: ['data: unknown (timed out)'] });
		await openSettings(page, server, 'delete');
		await page.getByRole('button', { name: 'Delete service' }).click();
		const d = dialog(page, 'Delete shop/api?');
		await d.getByLabel('Type shop/api to confirm').fill(REF);
		await d.getByRole('button', { name: 'Delete service' }).click();
		await expect(page).toHaveURL(/\/services$/);
		await page.getByRole('button', { name: 'Refresh' }).click();
		await expect(page.getByTestId('delete-result')).toContainText('failed');
		await expect(page.getByTestId('delete-result')).toContainText('data: unknown (timed out)');
	});
});
