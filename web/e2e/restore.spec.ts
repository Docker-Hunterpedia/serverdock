import type { Page } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';

// Plan 0054 S7: the restore page. A test server is not started again by anything, so the state.restore_* actions are
// answered here; the flow itself is tested in Go (internal/restore).
test.use({ storageState: { cookies: [], origins: [] } });

const AT = '2026-12-28T03:15:00.000Z';
const comparison = {
	counts: [{ what: 'Apps', now: 4, backup: 3 }],
	added_apps: ['shop/new'],
	added_projects: [],
	added_servers: [],
	deployed_since: ['shop/web'],
	deleted_since: [],
	sign_in: [{ name: 'admin', why: 'admin' }],
	come_back: ['old-colleague'],
	role_changes: [],
	credentials: [],
	revoked_servers: [],
	unchecked_servers: [],
	opens: [{ name: 'shop/admin', why: 'no site login in the backup' }],
	panel: []
};

type Sent = { name: string; body: Record<string, unknown>; confirm: string };
async function fake(page: Page, over: Record<string, unknown> = {}) {
	const sent: Sent[] = [];
	const status: Record<string, unknown> = { supervised: true, name: 'panel.example.com', outside: [], unasked_servers: [], ...over };
	await page.route(/\/api\/v1\/actions\/state\./, (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		sent.push({ name, body: route.request().postDataJSON() ?? {}, confirm: route.request().headers()['sd-confirm'] ?? '' });
		if (name === 'state.restore') return route.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'conflict', message: 'a backup is running' } }) });
		let data: unknown = status;
		if (name === 'state.restore_sources') data = { storage: [], server: [{ name: 'state-20261228T031500.000Z.sdstate', size: 1843200, at: AT }], server_dir: '/var/lib/serverdock/backups/state' };
		if (name === 'state.restore_try') {
			status.try = { id: 't'.repeat(32), source: 'server', name: 'x', state: 'ok', created: AT, comparison };
			data = { id: 't'.repeat(32) };
		}
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return sent;
}
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('Restore ServerDock', () => {
	test('try first, read what changes, then confirm with the name, a code and the tick', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		const sent = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/backups/restore`);
		await expect(page.getByRole('heading', { level: 1, name: 'Restore ServerDock' })).toBeVisible();
		await expect(page.getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/restore-from-s3\/$/);
		await expect(page.getByRole('radio', { name: /Storage/ })).toBeDisabled();
		await expect(page.getByRole('button', { name: 'Restore…' })).toHaveCount(0);
		await page.getByLabel('Backup passphrase').fill('correct horse battery staple');
		await page.getByRole('button', { name: 'Try it first' }).click();
		await expect(page.getByText('can be restored')).toBeVisible();
		for (const words of ['shop/new', 'shop/web', 'old-colleague', 'Would open to more people']) await expect(page.getByText(words).first()).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the result of a practice run');

		await page.getByRole('button', { name: 'Restore…' }).click();
		const dialog = page.getByRole('dialog', { name: 'Restore ServerDock?' });
		await expect(dialog).toContainText('sudo -u serverdock serverdock state back');
		await dialog.getByLabel(/to confirm/).fill('panel.example.com');
		await dialog.getByLabel('Code from your authenticator').fill('123456');
		await dialog.getByLabel(/open to more people/).check();
		await expectNoAxeViolations(page, 'the restore dialog');
		await dialog.getByRole('button', { name: 'Restore ServerDock' }).click();
		await expect(dialog.getByRole('alert')).toContainText('a backup is running');
		const asked = sent.find((s) => s.name === 'state.restore')!;
		expect(asked.body).toMatchObject({ name: 'panel.example.com', code: '123456', open_apps: true, passphrase: 'correct horse battery staple' });
		expect(asked.confirm).toBe('panel.example.com');
	});

	test('after a restore: the notice, the result and the apps outside', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		await fake(page, {
			last: { id: 'abc', kind: 'restore', phase: 'done', source: 'server', backup_time: AT },
			back: { name: 'pre-restore-20261229T000000.000Z', until: '2027-01-05T00:00:00.000Z' },
			outside: [
				{ service: 2, name: 'shop/web', known: true },
				{ service: 9, name: 'shop/new', known: false }
			]
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/`);
		const notice = page.getByTestId('restore-notice');
		await expect(notice).toContainText('restored from a backup');
		await notice.getByRole('link', { name: 'Check your apps' }).click();
		await expect(page.getByRole('heading', { name: 'Restored' })).toBeVisible();
		await expect(page.getByRole('button', { name: 'Check going back' })).toBeVisible();
		await expect(page.getByRole('button', { name: /Remove… shop\/new/ })).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'the page after a restore');
		await notice.getByRole('button', { name: 'Close' }).click();
		await page.reload();
		await expect(page.getByRole('heading', { name: 'Restored' })).toBeVisible();
		await expect(notice).toHaveCount(0);
	});
});
