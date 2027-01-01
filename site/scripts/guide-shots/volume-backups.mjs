import { button, dialog, inDialog, panel, win } from './_helpers.mjs';

// The states below are for these pictures only: the demo's own data is not changed and nothing is sent.
const answer = (p, action, data) => p.route(`**/api/v1/actions/${action}`, (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) }));
// Without the status bar, and with a little more room round the buttons, so that a number does not hide text.
const plain = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; } .volume .actions, .targetform .actions { gap: 1.25rem; margin-block: 1.25rem; } .targetform .chk { margin-bottom: 0.75rem; }' });

// The Storage page with its form for a new target open.
const add = (kind, then) => async (p) => {
	await plain(p);
	await p.getByRole('button', { name: 'Add a target' }).click();
	if (kind) await p.getByRole('radio', { name: kind }).check();
	await then?.(p);
};
const sftp = async (p) => {
	await answer(p, 'backups.target_probe_host', { fingerprint: 'SHA256:ExampleExampleExampleExampleExampleExample00', key_type: 'ssh-ed25519' });
	await p.locator('#bt-name').fill('Storage box');
	await p.locator('#bt-host').fill('backup.example.com');
	await p.locator('#bt-port').fill('22');
	await p.getByRole('button', { name: 'Connect' }).click();
	await p.getByTestId('host-key').waitFor();
	await p.locator('#bt-confirm').check();
	await p.locator('#bt-user').fill('backup');
};
const form = (p) => [p.locator('.targetform')];

const copy = (id, day, more) => ({ id, state: 'verified', mode: 'live', started_at: `${day}T03:00:00Z`, finished_at: `${day}T03:01:00Z`, raw_bytes: 734003200, ...more });
const uploads = (more) => ({ name: 'uploads', mount_path: '/app/uploads', schedule: '0 3 * * *', timezone: 'UTC', mode: 'live', keep: 7, max_minutes: 30, next_run: '2026-12-27T03:00:00Z', last_backup: copy(5, '2026-12-26'), ...more });
const spare = (state, more) => ({ id: 2, state, reason: 'restore', since: '2026-12-26T10:00:00Z', size_bytes: 734003200, size_at: '2026-12-26T10:00:00Z', ...more });

// The app's page with its volume in a given state.
const volume = (v, then) => async (p) => {
	await answer(p, 'volumes.list', { service: 'shop/web', target: true, volumes: [v] });
	await answer(p, 'volumes.backups', { backups: [copy(5, '2026-12-26'), copy(4, '2026-12-25')] });
	await p.reload();
	await p.getByTestId('volume').waitFor();
	await plain(p);
	await then?.(p);
	await p.getByTestId('volume').scrollIntoViewIfNeeded();
};
const card = (p) => [p.getByTestId('volume-backups')];
const item = (p) => [p.getByTestId('volume')];
const app = '/services/shop/web?section=storage';
const inVolume = (name) => (p) => p.getByTestId('volume').getByRole('button', { name }).first();
const typeName = async (p) => p.getByRole('dialog').getByRole('textbox').fill('shop/web');

export default [
	['volume-backups-1-targets', '/settings/backups/storage', plain, win, 1150, [(p) => p.locator('a[href="/settings/backups"]').filter({ hasText: /^\s*Backups\s*$/ }).first(), (p) => p.getByRole('link', { name: 'Storage', exact: true }), button('Add a target')]],
	['volume-backups-2-s3', '/settings/backups/storage', add(null, async (p) => p.locator('#bt-name').fill('Offsite 2')), form, undefined, [(p) => p.locator('.targetform fieldset').first(), (p) => p.locator('#bt-endpoint'), (p) => p.locator('#bt-bucket'), button('Save target')]],
	['volume-backups-3-folder', '/settings/backups/storage', add('A folder on this server', async (p) => {
		await p.locator('#bt-name').fill('Second disk');
		await p.locator('#bt-dir').fill('/mnt/backup/serverdock/copies');
	}), form, undefined, [(p) => p.locator('#bt-dir'), button('Save target')]],
	['volume-backups-4-sftp', '/settings/backups/storage', add('SFTP', sftp), form, undefined, [button('Connect'), (p) => p.locator('#bt-confirm').locator('xpath=..'), button('Save target')]],
	['volume-backups-5-test', '/settings/backups/storage', plain, panel('Backup targets'), undefined, [button('Test Offsite')]],
	['volume-backups-6-open', '/services/shop/web', plain, win, 760, [(p) => p.getByRole('link', { name: 'Volumes and backups' })]],
	['volume-backups-7-card', app, volume(uploads()), card, undefined, [inVolume(/^Back up now, stopping/), inVolume(/^Back up now, keeping/), inVolume(/^Schedule/), inVolume(/^Copies/)]],
	['volume-backups-8-schedule', app, volume(uploads(), async (p) => {
		await p.getByRole('button', { name: /^Schedule of/ }).click();
	}), (p) => [p.getByTestId('volume').locator('form')], undefined, [(p) => p.getByTestId('volume').locator('fieldset'), (p) => p.locator('#vol-uploads-keep'), (p) => p.locator('#vol-uploads-minutes'), button('Save schedule')]],
	['volume-backups-9-size', app, volume(uploads({ last_backup: copy(5, '2026-12-26', { raw_bytes: 20971520, warning: 'This copy is less than half as large as the one before.' }) })), item, undefined, [inVolume(/^Accept the new size/)]],
	['volume-backups-10-copies', app, volume(uploads(), async (p) => {
		await p.getByRole('button', { name: /^Copies of/ }).click();
		await p.getByRole('button', { name: /Restore into a new volume/ }).first().waitFor();
	}), item, undefined, [inVolume(/^Restore into a new volume/)]],
	['volume-backups-11-restore', app, volume(uploads(), async (p) => {
		await p.getByRole('button', { name: /^Copies of/ }).click();
		await p.getByRole('button', { name: /Restore into a new volume/ }).first().click();
		await p.getByRole('dialog').waitFor();
	}), dialog, undefined, [inDialog('Restore into a new volume')]],
	['volume-backups-12-switch', app, volume(uploads({ spares: [spare('ready', { backup: 5 })] })), item, undefined, [inVolume(/^Switch to it/)]],
	['volume-backups-13-switch-confirm', app, volume(uploads({ spares: [spare('ready', { backup: 5 })] }), async (p) => {
		await p.getByRole('button', { name: /^Switch to it/ }).click();
		await typeName(p);
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Switch')]],
	['volume-backups-14-delete', app, volume(uploads({ spares: [spare('kept')] })), item, undefined, [(p) => p.getByTestId('spare').getByRole('button', { name: /^Delete/ })]],
];
