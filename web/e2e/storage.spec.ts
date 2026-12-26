import type { Page } from '@playwright/test';
import { randomBytes } from 'node:crypto';
import { callAction, expect, expectNoAxeViolations, expireStepUp, nextCode, signIn, tabToElement, target, test } from './fixtures';
import { mockAction, mockActionError } from './seed';
import type { Admin, TestServer } from './server';

// Plan 0042, A5: Settings > Backups > Storage and the target of a database.
test.use({ storageState: { cookies: [], origins: [] } });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	// against the set width: a phone widens its layout for what does not fit, and then nothing seems to overflow
	expect(await page.evaluate(() => document.documentElement.scrollWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(page.viewportSize()!.width);
	const small = await page.locator('main button:visible, main input:not([type=radio]):not([type=checkbox]):visible, main select:visible, dialog[open] button:visible').evaluateAll((els, m) => els.filter((e) => e.getBoundingClientRect().height < m - 0.5 && !e.classList.contains('link')).map((e) => e.textContent?.trim()), target(page));
	expect(small, `small targets on ${what}`).toEqual([]);
}
const status = (page: Page) => page.locator('main .alerts [role="status"]').first();
const alert = (page: Page) => page.locator('main .alerts [role="alert"]').first();
const card = (page: Page, name: string) => page.getByTestId('target').filter({ has: page.getByRole('heading', { name, exact: true }) });

async function open(page: Page, server: TestServer, admin: Admin) {
	await signIn(page, server, admin);
	await page.goto(`${server.baseURL}/settings/backups/storage`);
}
const bodies = (page: Page, name: string) => {
	const seen: Record<string, unknown>[] = [];
	page.on('request', (r) => r.url().endsWith(`/actions/${name}`) && seen.push(r.postDataJSON()));
	return seen;
};

/** A well-formed ed25519 public key in the form backups.target_probe_host gives. */
function hostKey() {
	const part = (b: Buffer) => Buffer.concat([Buffer.from([0, 0, 0, b.length]), b]);
	return `ssh-ed25519 ${Buffer.concat([part(Buffer.from('ssh-ed25519')), part(randomBytes(32))]).toString('base64')}`;
}

async function addLocal(page: Page, name: string) {
	await page.getByRole('button', { name: 'Add a target' }).click();
	await page.getByLabel('A folder on this server').check();
	await page.getByLabel('Name', { exact: true }).fill(name);
	await page.getByRole('button', { name: 'Save target' }).click();
}

async function addS3(page: Page, name: string, secret: string) {
	await page.getByRole('button', { name: 'Add a target' }).click();
	await page.getByLabel('Name', { exact: true }).fill(name);
	await page.getByLabel('Endpoint').fill('https://s3.eu-central-1.amazonaws.com');
	await page.getByLabel('Region').fill('eu-central-1');
	await page.getByLabel('Bucket', { exact: true }).fill(`backups-${name.toLowerCase()}`);
	await page.getByLabel('Access key').fill('AKIDEXAMPLE');
	await page.getByLabel('Secret key').fill(secret);
	await page.getByRole('button', { name: 'Save target' }).click();
}

test('a folder and a bucket: warnings, default, state archives, change and remove, by what the server says', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await expect(page.getByTestId('targets')).toContainText('No target yet');
	await sound(page, 'no targets');

	await page.getByRole('button', { name: 'Add a target' }).click();
	await expect(page.getByRole('heading', { name: 'Add a target' })).toBeFocused();
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(alert(page)).toContainText('Nothing was saved.');
	await expect(alert(page)).toBeFocused();
	await expect(page.getByLabel('Name', { exact: true })).toHaveAttribute('aria-invalid', 'true');
	await sound(page, 'the form with errors');
	await page.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.getByRole('button', { name: 'Add a target' })).toBeFocused();

	await addLocal(page, 'Disk');
	await expect(status(page)).toContainText('Saved Disk.');
	await expect(status(page)).toBeFocused();
	await expect(status(page)).toBeInViewport({ ratio: 1 });
	await expect(card(page, 'Disk')).toContainText('default');
	await expect(card(page, 'Disk')).toContainText('lost');
	await expect(card(page, 'Disk').getByRole('button', { name: /Copy state archives/ })).toHaveCount(0);

	await addS3(page, 'Offsite', 'e2e-secret-key-sentinel');
	await expect(status(page)).toContainText('Saved Offsite.');
	await expect(card(page, 'Offsite')).toContainText('takes the state archives');
	expect(await page.content()).not.toContain('e2e-secret-key-sentinel');
	await sound(page, 'two targets');

	// Change: the secret stays when its field is left empty.
	const sent = bodies(page, 'backups.target_set');
	await page.getByRole('button', { name: 'Change Offsite' }).click();
	await expect(page.getByRole('heading', { name: 'Change Offsite' })).toBeFocused();
	await expect(page.getByLabel('Secret key')).toHaveValue('');
	await expect(page.getByLabel('Secret key')).toHaveAccessibleDescription(/saved and never shown/);
	await page.getByLabel('Name', { exact: true }).fill('Frankfurt');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(status(page)).toContainText('Saved Frankfurt.');
	expect(sent[0]).toMatchObject({ keep_secret: true });
	expect(sent[0]).not.toHaveProperty('secret_key');

	await page.getByRole('button', { name: 'Make default target Frankfurt' }).click();
	await expect(status(page)).toContainText('Frankfurt is now the default.');
	await expect(status(page)).toBeFocused();
	await page.getByRole('button', { name: 'Stop copying state archives here' }).click();
	await expect(status(page)).toContainText('no longer copied');
	await expect(page.getByTestId('targets')).toContainText('not copied to any target');

	await mockAction(page, 'backups.target_test', { ok: false, message: 'Writing a test object failed: 403' });
	await expect(card(page, 'Frankfurt')).toContainText('Not tested on this visit.');
	await page.getByRole('button', { name: 'Test Frankfurt' }).click();
	await expect(alert(page)).toContainText('Frankfurt: Writing a test object failed: 403');
	await expect(alert(page)).toBeFocused();
	await expect(card(page, 'Frankfurt')).toContainText('The last test on this visit failed.');

	// Removing the target that is being changed closes its form.
	await page.getByRole('button', { name: 'Change Disk' }).click();
	await page.getByRole('button', { name: 'Remove Disk' }).click();
	const dialog = page.getByRole('dialog', { name: 'Remove the target Disk?' });
	await expect(dialog).toContainText('No copies are kept there.');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(status(page)).toContainText('Nothing was removed.');
	await expect(page.getByRole('button', { name: 'Remove Disk' })).toBeFocused();
	await page.getByRole('button', { name: 'Remove Disk' }).click();
	await dialog.getByRole('textbox').fill('Disk');
	expireStepUp(server);
	await dialog.getByRole('button', { name: 'Remove target' }).click();
	const code = page.getByRole('dialog', { name: /Confirm/ });
	await code.getByRole('textbox').fill(nextCode(admin));
	await code.getByRole('button', { name: 'Remove target' }).click();
	await expect(status(page)).toContainText('Removed Disk.');
	await expect(status(page)).toBeFocused();
	await expect(page.getByTestId('target')).toHaveCount(1);
	await expect(page.getByRole('heading', { name: 'Change Disk' })).toHaveCount(0);
});

test('SFTP: nothing is saved before the key was read and its fingerprint confirmed', async ({ page, server, admin, browserName }) => {
	const first = hostKey();
	const probe = { key_type: 'ssh-ed25519', fingerprint: 'SHA256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', host_key: first };
	await mockAction(page, 'backups.target_probe_host', probe);
	await open(page, server, admin);
	const sent = bodies(page, 'backups.target_set');
	await page.getByRole('button', { name: 'Add a target' }).click();
	await page.getByLabel('SFTP', { exact: true }).check();
	await page.getByLabel('Name', { exact: true }).fill('Box');
	await page.getByLabel('Server', { exact: true }).fill('203.0.113.5');
	await page.getByLabel('User name').fill('backup');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(alert(page)).toContainText('Connect first');
	expect(sent).toHaveLength(0);

	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page.getByRole('heading', { name: 'The server’s key'.replace('’', "'") })).toBeFocused();
	await expect(page.getByTestId('host-key')).toContainText(probe.fingerprint);
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(alert(page)).toContainText('Nothing was saved.');
	await expect(page.getByLabel(/The fingerprint matches/)).toHaveAttribute('aria-invalid', 'true');
	await alert(page).getByRole('link', { name: 'The fingerprint' }).click();
	await expect(page.getByLabel(/The fingerprint matches/)).toBeFocused();
	expect(sent).toHaveLength(0);
	await sound(page, 'the SFTP form with its fingerprint');

	// Another server: the key read before counts for nothing.
	await page.getByLabel('Server', { exact: true }).fill('203.0.113.6');
	await expect(page.getByTestId('host-key')).toHaveCount(0);
	await page.getByRole('button', { name: 'Connect' }).click();
	await page.getByLabel(/The fingerprint matches/).check();
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(status(page)).toContainText('Add its public key');
	await expect(status(page)).toBeFocused();
	expect(sent[0]).toMatchObject({ kind: 'sftp', host: '203.0.113.6', port: 22, auth: 'key', host_key: first });
	await expect(card(page, 'Box')).toContainText('restrict,command="internal-sftp" ssh-ed25519');
	await expect(card(page, 'Box')).toContainText(/SHA256:/);
	if (browserName === 'chromium') await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
	await page.getByRole('button', { name: 'Copy public key of Box' }).click();
	await expect(status(page)).toContainText(/Public key copied|Could not copy/);
	await sound(page, 'an SFTP target');

	// Changing it: the pinned key is compared, and the same one keeps the SSH key.
	await page.getByRole('button', { name: 'Change Box' }).click();
	const pinned = (await callAction<{ targets: { fingerprint: string }[] }>(page, server, 'backups.targets')).targets[0].fingerprint;
	await page.unroute('**/api/v1/actions/backups.target_probe_host');
	await mockAction(page, 'backups.target_probe_host', { ...probe, fingerprint: pinned });
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page.getByTestId('host-key')).toContainText('the key that is pinned now');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(status(page)).toContainText('Saved Box.');
	expect(sent[1]).toMatchObject({ keep_secret: true, host_key: first });

	// A different key is said to be different.
	await page.getByRole('button', { name: 'Change Box' }).click();
	await page.unroute('**/api/v1/actions/backups.target_probe_host');
	await mockAction(page, 'backups.target_probe_host', { ...probe, fingerprint: 'SHA256:other', host_key: hostKey() });
	await page.getByRole('button', { name: 'Connect' }).click();
	await expect(page.getByTestId('host-key')).toContainText('not the pinned key');
	await expect(status(page)).toContainText('This is not the pinned key. The server may have been reinstalled');
	await expect(page.getByLabel(/The fingerprint matches/)).toHaveAccessibleDescription(/SHA256:other/);
	await expect(page.locator('main')).toContainText('A new key is made');
	await sound(page, 'the SFTP form with a changed key');
	// A password never stays in its field.
	await page.getByLabel('A password').check();
	await page.getByLabel('Password', { exact: true }).fill('e2e-password-sentinel');
	await page.getByLabel(/The fingerprint matches/).check();
	await mockActionError(page, 'backups.target_set', 409, 'conflict', 'the target "x" keeps its copies in the same place');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(alert(page)).toContainText('Not saved: the target');
	await expect(page.getByLabel('Password', { exact: true })).toHaveValue('');
	await expect(alert(page)).toContainText('The password field was cleared: type it again.');
});

test('copies fix the place; a lost answer claims nothing; a list that cannot be read is unknown', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const t = { id: 1, name: 'Offsite', kind: 's3', configured: true, has_secret: true, default: true, copies: 3, endpoint: 'https://s3.example.test', region: 'x', bucket: 'b1234', access_key: 'AKID', path_style: true, allow_http: false, allow_private: false, problem: 'the secret key cannot be read', warning: '' };
	await mockAction(page, 'backups.targets', { targets: [t] });
	await open(page, server, admin);
	await expect(card(page, 'Offsite')).toContainText('Cannot be used now: the secret key cannot be read');
	await page.getByRole('button', { name: 'Change Offsite' }).click();
	await expect(page.locator('main')).toContainText('3 copies are kept here');
	await expect(page.getByLabel('Bucket', { exact: true })).toHaveAttribute('readonly', '');
	await expect(page.getByLabel('Secret key')).toBeEditable();
	await page.getByRole('button', { name: 'Cancel' }).click();
	await expect(page.getByRole('button', { name: 'Change Offsite' })).toBeFocused();
	await page.route('**/api/v1/actions/backups.target_default', (r) => r.abort());
	// the tabs' read is slow: what is said after it must stay
	await page.route('**/api/v1/actions/system.maintenance', async (r) => {
		await new Promise((done) => setTimeout(done, 500));
		await r.continue();
	});
	await page.getByRole('button', { name: 'Copy state archives here target Offsite' }).click();
	await expect(alert(page)).toContainText('may or may not have gone through');
	await page.unroute('**/api/v1/actions/backups.targets');
	await mockActionError(page, 'backups.targets', 503, 'unavailable', 'no answer');
	await page.reload();
	await expect(page.getByTestId('targets')).toContainText('Unknown');
	await expect(page.getByTestId('targets')).not.toContainText('No target yet');
});

test('the form works by keyboard', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await tabToElement(page, page.getByRole('button', { name: 'Add a target' }));
	await page.keyboard.press('Enter');
	await expect(page.getByRole('heading', { name: 'Add a target' })).toBeFocused();
	await page.keyboard.press('Tab');
	await expect(page.getByLabel('S3', { exact: true })).toBeFocused();
	await page.keyboard.press('ArrowDown');
	await expect(page.getByLabel('A folder on this server')).toBeChecked();
	await page.keyboard.press('Tab');
	await page.keyboard.type('Disk');
	await page.keyboard.press('Enter');
	await expect(status(page)).toContainText('Saved Disk.');
	await expect(status(page)).toBeFocused();
});

test('a database chooses its target, and says where its backups go', async ({ page, server, admin }) => {
	await open(page, server, admin);
	await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
	await addS3(page, 'Offsite', 'e2e-secret-key-one');
	await expect(status(page)).toContainText('Saved Offsite.');
	await addLocal(page, 'Disk');
	await expect(status(page)).toContainText('Saved Disk.');
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await expect(page.locator('main')).toContainText('New backups go to Offsite (the default).');
	await page.getByLabel('Target for new backups').selectOption({ label: 'Disk (A folder on this server)' });
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(page.locator('main')).toContainText('copies stay at the old place');
	await expect(status(page)).toContainText('New backups go to Disk.');
	await expect(status(page)).toBeFocused();
	await expect(page.locator('main')).toContainText('lost');
	// a refused choice stays chosen
	await mockActionError(page, 'backups.target_use', 409, 'conflict', 'a backup of this database is running');
	await page.getByLabel('Target for new backups').selectOption('0');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(page.locator('main .alerts [role="alert"]').first()).toContainText('is running');
	await expect(page.getByLabel('Target for new backups')).toHaveValue('0');
	await page.unroute('**/api/v1/actions/backups.target_use');
	// what did not move with the choice is said with the result
	await mockAction(page, 'backups.target_use', { service: 'shop/db', id: 0, left: [{ id: 2, name: 'Disk', place: 'the folder /srv/b on this server', copies: 3 }] });
	await page.getByLabel('Target for new backups').selectOption('0');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(status(page)).toContainText('3 copies stay at Disk (the folder /srv/b on this server): still restorable, and not cleaned up automatically.');
	await expect(status(page)).toBeFocused();
	await page.unroute('**/api/v1/actions/backups.target_use');
	await page.reload();
	await expect(page.getByLabel('Target for new backups')).toHaveValue(/[1-9]/);
	await sound(page, 'a database with a chosen target');
});

test('one action at a time is said, long names wrap at 200 % text, and a target that cannot be read back is not claimed', async ({ page, server, admin, allow5xx }) => {
	allow5xx();
	const name = 'N'.repeat(50);
	await open(page, server, admin);
	await callAction(page, server, 'databases.create', { project: 'shop', name: 'db', engine: 'postgres' });
	await addS3(page, name, 'e2e-secret-key-one');
	await expect(status(page)).toContainText('Saved');

	// a test that is still running
	let done = () => {};
	await page.route('**/api/v1/actions/backups.target_test', async (r) => {
		await new Promise<void>((ok) => (done = ok));
		await r.fulfill({ json: { ok: true, data: { ok: true, message: 'Connected.' } } });
	});
	await page.getByRole('button', { name: `Test ${name}` }).click();
	await page.getByRole('button', { name: `Remove ${name}` }).click();
	await expect(status(page)).toContainText('Another action is running.');
	await expect(page.getByRole('dialog')).toHaveCount(0);
	done();
	await expect(card(page, name)).toContainText('The last test on this visit passed.');
	// a test that ends without an answer leaves no earlier result standing
	await page.unroute('**/api/v1/actions/backups.target_test');
	await page.route('**/api/v1/actions/backups.target_test', (r) => r.abort());
	await page.getByRole('button', { name: `Test ${name}` }).click();
	await expect(alert(page)).toContainText('the result of the test is not known');
	await expect(card(page, name)).toContainText('Not tested on this visit.');

	const wide = () => page.evaluate(() => document.documentElement.scrollWidth);
	const size = page.viewportSize()!;
	await page.setViewportSize({ width: 320, height: 800 });
	await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
	await page.getByRole('button', { name: `Change ${name}` }).click();
	await expect(page.getByRole('heading', { name: `Change ${name}` })).toBeVisible();
	expect(await wide(), 'the list and the form').toBeLessThanOrEqual(320);
	await page.getByRole('button', { name: `Remove ${name}` }).click();
	const ask = page.getByRole('dialog');
	await expect(ask).toBeVisible();
	expect(await ask.evaluate((e) => e.scrollWidth - e.clientWidth), 'the dialog').toBeLessThanOrEqual(0);
	await ask.getByRole('button', { name: 'Cancel' }).click();
	await page.getByRole('button', { name: 'Cancel' }).click();
	// the folder form says a long path
	await page.getByRole('button', { name: 'Add a target' }).click();
	await page.getByLabel('A folder on this server').check();
	expect(await wide(), 'the folder form').toBeLessThanOrEqual(320);
	await page.getByRole('button', { name: 'Cancel' }).click();
	await page.evaluate(() => (document.documentElement.style.fontSize = ''));
	await page.setViewportSize(size);

	await addLocal(page, 'Disk');
	await expect(status(page)).toContainText('Saved Disk.');
	await page.goto(`${server.baseURL}/databases/shop/db`);
	await page.getByLabel('Target for new backups').selectOption({ label: 'Disk (A folder on this server)' });
	await mockActionError(page, 'backups.list', 503, 'unavailable', 'no answer');
	await page.getByRole('button', { name: 'Save target' }).click();
	await expect(status(page)).toContainText('Saved. Reload the page to confirm where new backups go.');
	await expect(page.locator('main')).not.toContainText(`New backups go to ${name}`);
});
