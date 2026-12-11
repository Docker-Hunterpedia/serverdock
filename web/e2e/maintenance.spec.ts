import { expect, expectNoAxeViolations, nextCode, realMaintenance, signIn, test } from './fixtures';
import { attentionKind, mockAction, mockExposure, mockServices } from './seed';

// Plan 0010 (M7b): Settings > Backups and updates, and the Overview's needs-attention items for state backups and
// the self-update. The real server answers the first tests (no passphrase yet); the rest mock system.maintenance for
// the states a fresh test server cannot reach (archives, a stale archive, an update available, deferred, rolled back).
test.use({ storageState: { cookies: [], origins: [] } });

const noScroll = async (page: import('@playwright/test').Page) =>
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

function maintenance(over: { backup?: Record<string, unknown>; update?: Record<string, unknown>; attention?: unknown[] } = {}) {
	return {
		backup: {
			passphrase_set: true,
			daily_on: true,
			local_only: true,
			directory: '/var/lib/serverdock/backups/state',
			archives: [{ name: 'state-20261208T030000.000Z.sdstate', size: 1572864, created: '2026-12-08T03:00:00Z' }],
			newest: '2026-12-08T03:00:00Z',
			stale: true,
			last: { at: '2026-12-10T03:00:00Z', outcome: 'failed', message: 'statebackup: not enough free disk space for a state archive' },
			...over.backup
		},
		update: {
			current: '0.1.0',
			check_on: true,
			latest: '0.2.0',
			newer: true,
			checked_at: '2026-12-10T03:00:00Z',
			stale_file: false,
			releases_url: 'https://github.com/Docker-Hunterpedia/serverdock/releases',
			self_update: true,
			deferred_since: '2026-12-10T09:00:00Z',
			blocked_by: 'deploy job 7 (service:3)',
			last: { from: '0.0.9', to: '0.1.0', outcome: 'rolled_back', at: '2026-12-09T10:00:00Z', audit_id: 42 },
			...over.update
		},
		attention: over.attention ?? [
			{ code: 'state_backup_stale', severity: 'warning', link: '/settings/maintenance#backups', text: 'The newest state backup is from 2026-12-08 03:00 UTC, more than 48 hours ago. The daily task failed or is turned off.' },
			{ code: 'state_backup_local_only', severity: 'info', link: '/settings/maintenance#backups', text: 'State backups are stored only on this server. Copy them off it by hand.' },
			{ code: 'update_deferred', severity: 'warning', link: '/settings/maintenance#updates', text: 'Update deferred since 2026-12-10 09:00 UTC, blocked by deploy job 7 (service:3).' },
			{ code: 'update_rolled_back', severity: 'warning', link: '/settings/maintenance#updates', text: 'The update to 0.1.0 was rolled back. 0.0.9 is serving again; changes made during the trial were discarded.' }
		]
	};
}

test.describe('Backups and updates', () => {
	test('a fresh server: no state backup exists, said on the page and the Overview', async ({ page, server, admin }) => {
		await realMaintenance(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/maintenance`);
		await expect(page.getByRole('heading', { name: 'Panel backups and updates', level: 1 })).toBeVisible();
		await expect(page.getByTestId('passphrase-state')).toContainText('Not set: no state backup exists');
		await expect(page.getByTestId('local-only')).toContainText('Stored only on this server');
		await expect(page.getByRole('link', { name: 'Panel backups and updates' })).toHaveAttribute('aria-current', 'page');
		await expect(page.getByTestId('current')).toContainText('ServerDock');
		await expect(page.getByTestId('latest')).toContainText('Not checked yet');
		await noScroll(page);
		await expectNoAxeViolations(page, 'Backups and updates, fresh');
		await page.goto(`${server.baseURL}/`);
		const items = attentionKind(page, 'maintenance');
		await expect(items).toHaveCount(1);
		await expect(items.first()).toContainText('No state backup exists.');
		await expect(items.first().getByRole('link', { name: 'Open Backups' })).toHaveAttribute('href', '/settings/maintenance#backups');
	});

	test('setting a passphrase: too short is refused, weak warns until accepted, then it is set', async ({ page, server, admin }) => {
		await realMaintenance(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/maintenance`);
		const pass = page.getByLabel('Backup passphrase', { exact: true });
		const again = page.getByLabel('Repeat the passphrase');
		await pass.fill('short one');
		await again.fill('short one');
		await page.getByRole('button', { name: 'Set passphrase' }).click();
		await expect(page.getByRole('alert')).toContainText('The passphrase was not set');
		await expect(page.locator('#b-pass-error')).toContainText('at least 12 characters');
		await pass.fill('password1234');
		await again.fill('password1234');
		await page.getByRole('button', { name: 'Set passphrase' }).click();
		await expect(page.getByTestId('weak-warnings')).toContainText('commonly used password');
		await expect(page.getByLabel('Use it anyway')).toHaveAttribute('aria-describedby', 'weak-warnings');
		await page.getByRole('alert').getByRole('link', { name: 'Why it looks weak' }).click();
		await expect(page.getByTestId('weak-warnings')).toBeFocused();
		await expect(page.getByTestId('passphrase-state')).toContainText('Not set');
		await page.getByLabel('Use it anyway').check();
		await page.getByRole('button', { name: 'Set passphrase' }).click();
		await expect(page.getByTestId('passphrase-state')).toContainText('Set');
		await expect(page.getByRole('status')).toContainText('Passphrase set');
		await expect(pass).toHaveValue('');
		await expectNoAxeViolations(page, 'Backups and updates, passphrase set');
	});

	test('mocked states: archives, a stale archive, an update available, deferred and rolled back', async ({ page, server, admin }) => {
		await mockAction(page, 'system.maintenance', maintenance());
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/maintenance`);
		await expect(page.getByTestId('archives').locator('li')).toHaveCount(1);
		await expect(page.getByTestId('archives')).toContainText('1.5 MiB');
		await expect(page.locator('#backups-title').locator('..').locator('..')).toContainText('more than 48 hours old');
		await expect(page.getByTestId('latest')).toContainText('0.2.0: available');
		await expect(page.getByTestId('last-update')).toContainText('Rolled back: 0.0.9 to 0.1.0 failed its trial');
		await expect(page.getByTestId('last-update')).toContainText('changes made during the trial were discarded');
		await expect(page.getByRole('button', { name: 'Update to 0.2.0' })).toBeVisible();
		const notes = page.getByRole('link', { name: 'Release notes for 0.2.0 (opens GitHub)' });
		await expect(notes).toHaveAttribute('href', 'https://github.com/Docker-Hunterpedia/serverdock/releases/tag/v0.2.0');
		await expect(notes).toHaveAttribute('rel', 'noopener noreferrer');
		// Never "off-site" for an archive on this server.
		expect(await page.locator('main').innerText()).not.toMatch(/off-site/i);
		await noScroll(page);
		await expectNoAxeViolations(page, 'Backups and updates, mocked states');
		// The confirmation names what happens before anything starts.
		await page.getByRole('button', { name: 'Update to 0.2.0' }).click();
		const dialog = page.getByRole('dialog');
		await expect(dialog).toContainText('Apps keep running');
		await expect(dialog).toContainText('puts the current version back by itself');
		await dialog.getByRole('button', { name: 'Cancel' }).click();
		await expect(dialog).toBeHidden();

		await mockServices(page, []);
		await mockExposure(page, []);
		await page.goto(`${server.baseURL}/`);
		const items = attentionKind(page, 'maintenance');
		await expect(items).toHaveCount(4);
		await expect(items.nth(2)).toContainText('Update deferred since 2026-12-10 09:00 UTC, blocked by deploy job 7');
		await expect(items.nth(2).getByRole('link', { name: 'Open Updates' })).toHaveAttribute('href', '/settings/maintenance#updates');
		for (const li of await items.all()) await expect(li.locator('span[aria-hidden="true"]').first()).toHaveText(/^[▲◇]$/);
		await expectNoAxeViolations(page, 'Overview, maintenance items');
	});

	test('turning a daily task on or off asks for a fresh code (plan 0018 N-3), and a 409 reloads the page', async ({ page, server, admin }) => {
		let n = 0;
		const refusal = (status: number, code: string, message: string) => ({ status, contentType: 'application/json', body: JSON.stringify({ error: { code, message } }) });
		await mockAction(page, 'system.maintenance', maintenance());
		await page.route('**/api/v1/actions/housekeeping.set_task', (r) => {
			n++;
			if (n === 1) return r.fulfill(refusal(403, 'mfa_required', 'A fresh code is needed.'));
			return r.fulfill(refusal(409, 'conflict', 'the task was changed meanwhile: reload the page and try again'));
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/maintenance`);
		await page.getByRole('button', { name: 'Turn the daily backup off' }).click();
		const step = page.getByRole('dialog', { name: 'Confirm it is you' });
		await step.getByLabel('Code from your authenticator').fill(nextCode(admin));
		await step.getByRole('button', { name: 'Confirm' }).click();
		await expect(page.getByRole('alert')).toContainText('changed meanwhile');
		await expect(page.getByRole('alert')).toContainText('Reloaded.');
		await expectNoAxeViolations(page, 'Backups and updates, task refused');
	});

	test('an update job in progress hides Update now and says so', async ({ page, server, admin }) => {
		await mockAction(page, 'system.maintenance', maintenance({ update: { job: { id: 9, state: 'running' }, deferred_since: null, blocked_by: '' }, attention: [] }));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/settings/maintenance`);
		await expect(page.getByTestId('job')).toContainText('Updating: waiting for jobs, verifying and restarting');
		await expect(page.getByRole('button', { name: /Update to/ })).toHaveCount(0);
		await expectNoAxeViolations(page, 'Backups and updates, update running');
	});
});
