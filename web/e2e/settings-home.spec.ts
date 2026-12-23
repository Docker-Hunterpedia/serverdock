import { callAction, expect, expectNoAxeViolations, isPhone, signIn, test } from './fixtures';
import { makeCert } from './domains-helpers';

// Plan 0027: the Settings home, the old URLs, the phone back link and the Certificates list.
test.use({ storageState: { cookies: [], origins: [] } });
test.setTimeout(120_000);

test.describe('Settings home', () => {
	test('fourteen cards in four groups, live status, one Settings item, no axe violations', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings`);
		await expect(page.getByRole('heading', { name: 'Settings', level: 1 })).toBeVisible();
		for (const g of ['Account and security', 'Server and network', 'Apps and builds', 'Backups and maintenance']) await expect(page.getByRole('heading', { name: g, level: 2 })).toBeVisible();
		await expect(page.locator('a.scard')).toHaveCount(14);
		await expect(page.getByRole('link', { name: /^Security/ }).first()).toHaveAttribute('href', '/settings/security');
		await expect(page.getByRole('button', { name: 'Refresh status' })).toBeVisible();
		await expectNoAxeViolations(page, 'Settings home');
	});

	test('a card opens its section, and a section on a phone has a Back to Settings link', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings`);
		await page.getByRole('link', { name: /^Certificates/ }).first().click();
		await expect(page).toHaveURL(/\/settings\/certificates$/);
		await expect(page.getByRole('heading', { name: 'Certificates', level: 1 })).toBeVisible();
		if (isPhone(page)) {
			await page.getByRole('link', { name: 'Back to Settings' }).click();
			await expect(page).toHaveURL(/\/settings$/);
		} else {
			await page.getByRole('navigation', { name: 'Breadcrumb' }).getByRole('link', { name: 'Settings' }).click();
			await expect(page).toHaveURL(/\/settings$/);
		}
	});
});

test.describe('Old Settings URLs', () => {
	const MAP: [string, RegExp][] = [
		['/settings/security#sessions-heading', /\/settings\/security\/sessions$/],
		['/settings/security#tokens-heading', /\/settings\/security\/tokens$/],
		['/settings/security#passkeys-heading', /\/settings\/security\/passkeys$/],
		['/settings/security#panel-heading', /\/settings\/security\/server$/],
		['/settings/security#password-heading', /\/settings\/security\/sign-in#password-heading$/],
		['/settings/backups#target', /\/settings\/backups\/storage$/],
		['/settings/maintenance#updates', /\/settings\/updates$/],
		['/settings/maintenance', /\/settings\/backups$/]
	];
	for (const [from, to] of MAP) {
		test(`a full load of ${from} lands on the new page`, async ({ page, server, admin }) => {
			await signIn(page, server, admin);
			await page.goto(`${server.baseURL}${from}`);
			await expect(page).toHaveURL(to, { timeout: 15_000 });
		});
	}

	test('an in-app link to an old URL redirects too (after navigation)', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings`);
		await page.evaluate(() => {
			const a = document.createElement('a');
			a.href = '/settings/security#tokens-heading';
			a.id = 'old-link';
			a.textContent = 'old';
			document.body.append(a);
		});
		await page.locator('#old-link').click();
		await expect(page).toHaveURL(/\/settings\/security\/tokens$/, { timeout: 15_000 });
	});
});

test.describe('Certificates list', () => {
	test('empty, then with one certificate: name, status in words, used by, no axe violations', async ({ page, server, admin }) => {
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/certificates`);
		await expect(page.getByRole('heading', { name: 'No certificates yet' })).toBeVisible();
		await expectNoAxeViolations(page, 'Certificates, empty');
		const { chain, key } = makeCert('files.example.com');
		await callAction(page, server, 'certificates.add', { name: 'files', chain_pem: chain, key_pem: key });
		await page.reload();
		await expect(page.getByRole('link', { name: 'files', exact: true }).filter({ visible: true }).first()).toBeVisible();
		await expect(page.getByText('Not used').filter({ visible: true }).first()).toBeVisible();
		await expectNoAxeViolations(page, 'Certificates, one stored');
		await page.getByRole('link', { name: 'files', exact: true }).filter({ visible: true }).first().click();
		await expect(page.getByRole('heading', { name: 'files', level: 1 })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Delete…' })).toBeVisible();
		await expectNoAxeViolations(page, 'Certificate detail');
	});
});
