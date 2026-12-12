import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { makeCert, mockAction } from './domains-helpers';

// Plan 0027 review fixes: the dialogs of Settings (focus on open, the recovery codes that cannot be lost, the pinned
// button bar on a small screen, the certificate announcements) and Delete on a certificate in use.
test.use({ storageState: { cookies: [], origins: [] } });
test.setTimeout(120_000);

const CODES = Array.from({ length: 10 }, (_, i) => `aaaa-bbbb-cc${i}d-eeee`);
const REFUSED = 'Tick "I have saved these codes" before you close. They are not shown again.';

async function openCodes(page: import('@playwright/test').Page, baseURL: string) {
	await mockAction(page, 'auth.recovery_regenerate', { codes: CODES });
	await page.goto(`${baseURL}/settings/security/sign-in`);
	await page.getByRole('button', { name: 'Make new recovery codes…' }).click();
	await page.getByRole('dialog', { name: 'Make new recovery codes?' }).getByRole('button', { name: 'Make new codes' }).click();
	const d = page.getByRole('dialog', { name: 'Your new recovery codes', exact: true });
	await expect(d).toBeVisible();
	return d;
}

test.describe('Settings dialogs', () => {
	test('recovery codes: repeated Escape never closes or loses them, says why, and focus starts on the heading', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const d = await openCodes(page, server.baseURL);
		await expect(d.getByRole('heading', { name: 'Your new recovery codes' })).toBeFocused();
		await expect(d).toHaveAccessibleDescription(/Your old codes no longer work/);
		for (let i = 0; i < 3; i++) {
			await page.keyboard.press('Escape');
			await expect(d).toBeVisible();
			await expect(d.locator('[role="status"]')).toHaveText(REFUSED);
			await expect(d.getByRole('list', { name: 'Recovery codes' }).getByRole('listitem')).toHaveCount(10);
		}
		// A close that gets through anyway (the browser's second Escape) brings the dialog back with the codes.
		await page.evaluate(() => (document.querySelector('dialog[open]') as HTMLDialogElement).close());
		await expect(d).toBeVisible();
		await expect(d.getByRole('listitem').first()).toContainText(CODES[0]);
		await d.getByLabel('I have saved these codes').check();
		await d.getByRole('button', { name: 'Continue' }).click();
		await expect(d).toBeHidden();
	});

	test('the Settings home groups are plain headings and lists, not boxes', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings`);
		const g = page.locator('section.sgroup').first();
		await expect(g).toBeVisible();
		expect(await g.evaluate((el) => getComputedStyle(el).borderTopWidth)).toBe('0px');
	});

	test('the first field has focus when a dialog opens', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/security/sign-in`);
		await page.getByRole('button', { name: 'Change password…' }).click();
		await expect(page.getByLabel('Current password')).toBeFocused();
		await page.keyboard.press('Escape');
		await page.goto(`${server.baseURL}/settings/certificates`);
		await page.getByRole('button', { name: /Add (a )?certificate/ }).first().click();
		await expect(page.getByLabel('Name', { exact: true })).toBeFocused();
	});

	test('Add certificate on a small screen: the error summary is not under the button bar; the read result is one short sentence', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 320, height: 568 });
		await page.goto(`${server.baseURL}/settings/certificates`);
		await page.getByRole('button', { name: /Add (a )?certificate/ }).first().click();
		const d = page.getByRole('dialog', { name: 'Add a certificate' });
		await d.getByRole('button', { name: 'Save certificate…' }).click();
		const alert = d.getByRole('alert');
		await expect(alert).toBeFocused();
		await expect(alert).toContainText('3 problems');
		const a = (await alert.boundingBox())!;
		const bar = (await d.locator('form > .actions').boundingBox())!;
		expect(a.y + a.height).toBeLessThanOrEqual(bar.y + 1);
		expect(bar.height).toBeLessThan(568 * 0.15); // the buttons share one row
		await d.locator('#c-name').focus(); // scroll-padding keeps a focused field clear of the bar
		const f = (await d.locator('#c-name').boundingBox())!;
		expect(f.y + f.height).toBeLessThanOrEqual((await d.locator('form > .actions').boundingBox())!.y + 1);
		await expectNoAxeViolations(page, 'Add certificate, errors, 320');

		const { chain } = makeCert('files.example.com');
		await d.locator('#c-chain').fill(chain);
		await expect(d.getByTestId('chain-read-live')).toHaveText(/^Certificate read: 1 name, valid until \d{1,2} \w{3} \d{4}$/);
		await expect(d.getByTestId('chain-read')).toContainText('Issuer');
		await expect(d.getByTestId('chain-read')).not.toHaveAttribute('role', 'status');
	});

	test('the recovery codes dialog is not clipped at 390 px', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 390, height: 844 });
		const d = await openCodes(page, server.baseURL);
		const hint = d.getByText('Clipboard history apps may keep a copy; Download is safer for recovery codes.');
		await expect(hint).toBeVisible();
		const clipped = await hint.evaluate((el) => el.scrollHeight > el.clientHeight + 1 || el.scrollWidth > el.clientWidth + 1);
		expect(clipped).toBe(false);
	});

	test('Delete on a certificate in use stays focusable, sends nothing and says why', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const cert = {
			name: 'cdn', sans: ['cdn.example.com'], issuer: 'Test CA', not_before: '2026-01-01T00:00:00Z', not_after: '2027-03-01T00:00:00Z', sha256: 'a'.repeat(64),
			uploaded_at: '2026-12-01T00:00:00Z', used_by: ['cdn.example.com'], state: 'valid', days_left: 80
		};
		await mockAction(page, 'certificates.get', { certificate: cert, domains: [] });
		const sent = { n: 0 };
		await mockAction(page, 'certificates.delete', {}, 200, sent);
		await page.goto(`${server.baseURL}/settings/certificates/cdn`);
		const del = page.getByRole('button', { name: 'Delete…' });
		await expect(del).toHaveAttribute('aria-disabled', 'true');
		await del.focus();
		await expect(del).toBeFocused();
		await expect(del).toHaveAccessibleDescription(/can't delete it while domains use it/);
		await page.keyboard.press('Enter');
		await expect(page.getByRole('status').filter({ hasText: "can't delete it" }).first()).toBeVisible();
		expect(sent.n).toBe(0);
		await expect(page.getByRole('dialog')).toHaveCount(0);
	});

	test('a stored certificate with an unreadable date says so, and is not counted as expiring', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		const cert = {
			name: 'odd', sans: ['odd.example.com'], covers: [], issuer: 'Test CA', not_before: '', not_after: '', sha256: 'b'.repeat(64),
			uploaded_at: '2026-12-01T00:00:00Z', used_by: ['odd.example.com'], state: 'unknown', days_left: 0
		};
		await mockAction(page, 'certificates.list', { certificates: [cert] });
		await mockAction(page, 'certificates.get', { certificate: cert, domains: [] });
		await page.goto(`${server.baseURL}/settings/certificates`);
		await expect(page.getByText('Expiry date unknown').filter({ visible: true }).first()).toBeVisible();
		await expect(page.getByText(/Expires in|Expired|has expired/)).toHaveCount(0);
		await expect(page.getByText(/expires in 0/)).toHaveCount(0);
		await page.goto(`${server.baseURL}/settings/certificates/odd`);
		await expect(page.getByTestId('cert-state')).toHaveText(/Expiry date unknown/);
		await expect(page.getByTestId('cert-state')).not.toContainText(/Expire[sd]/);
	});
});
