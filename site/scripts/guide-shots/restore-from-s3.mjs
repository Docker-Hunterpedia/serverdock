import { panel, dialog, button, inDialog, win } from './_helpers.mjs';

// The demo's backups have dates that do not fit together: the answers are given here, for these pictures only.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const PAGE = '/settings/backups/restore';
const copy = (day, size) => ({ name: `state-202612${day}T031500.000Z.sdstate`, size, at: `2026-12-${day}T03:15:00Z` });
const SOURCES = { storage_label: 'serverdock-backups at s3.example.com', storage: [copy('26', 1843200), copy('25', 1839104), copy('24', 1830912)], server: [copy('26', 1843200), copy('25', 1839104)], server_dir: '/var/lib/serverdock/backups/state' };
const STATUS = { supervised: true, name: 'panel.example.com', outside: [], unasked_servers: [] };
const ID = 't'.repeat(32);
const TRY = { id: ID, source: 'storage', name: SOURCES.storage[0].name, state: 'ok', created: '2026-12-26T03:15:00Z', comparison: { opens: [], counts: [{ what: 'Apps', now: 9, backup: 8 }, { what: 'People', now: 3, backup: 3 }], deployed_since: ['shop/web'], added_apps: ['shop/search'], sign_in: [{ name: 'admin', why: 'administrator' }, { name: 'sara', why: 'member' }] } };

const MAINT = { backup: { passphrase_set: true, daily_on: true, local_only: false, directory: '/var/lib/serverdock/backups/state', archives: [{ name: copy('26', 1).name, size: 1843200, created: '2026-12-26T03:15:00Z' }], stale: false, next_run: '2026-12-27T03:15:00Z', last: { at: '2026-12-26T03:15:00Z', outcome: 'ok', message: '' } }, update: { current: '0.3.0', check_on: true, newer: false, stale_file: false, releases_url: 'https://example.com/releases', self_update: true, checked_at: '2026-12-26T08:00:00Z' }, attention: [] };

const at = (path, answers = {}, then) => async (p) => {
	const all = { 'state.restore_sources': SOURCES, 'state.restore_status': STATUS, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const typed = (p) => p.getByLabel('Backup passphrase').fill('an example passphrase');
const tried = async (p) => {
	await p.getByLabel('Backup passphrase').waitFor();
	await typed(p);
	await p.getByRole('button', { name: 'Try it first' }).click();
	await p.getByRole('button', { name: 'Restore…' }).waitFor();
};
const TRIED = { 'state.restore_try': { id: ID }, 'state.restore_status': { ...STATUS, try: TRY } };
const confirm = async (p) => {
	await tried(p);
	await p.getByRole('button', { name: 'Restore…' }).click();
	await p.getByRole('dialog').getByLabel('Type panel.example.com to confirm').fill('panel.example.com');
};
const RUNNING = { ...STATUS, job: { id: 90, state: 'running', step: 'prepare' } };
const DONE = { ...STATUS, last: { id: 'demo', kind: 'restore', phase: 'done', source: 'storage', backup_time: '2026-12-26T03:15:00Z', job: 90 }, back: { name: 'pre-restore-demo', until: '2027-01-02T11:00:00Z' } };
const APPS = { ...DONE, outside: [{ service: 'shop/web', name: 'shop/web', known: true }, { service: 'shop/search', name: 'shop/search', known: false }] };

export default [
	['restore-from-s3-1-open', '/', at('/settings/backups', { 'system.maintenance': MAINT }), win, 1200, [(p) => p.locator('a[href="/settings/backups"]').first()]],
	['restore-from-s3-restore-button', '/', at('/settings/backups', { 'system.maintenance': MAINT }), panel('Restore'), undefined, [(p) => p.getByRole('link', { name: 'Restore ServerDock…' })]],
	['restore-from-s3-2-where', '/', at(PAGE), panel('1. Where is the backup'), undefined, [(p) => p.getByText('Storage', { exact: true }).locator('xpath=ancestor::label[1]')]],
	['restore-from-s3-3-which', '/', at(PAGE, {}, typed), panel('2. Which backup'), undefined, [(p) => p.getByRole('group', { name: 'Which backup' }).locator('label').first(), (p) => p.getByLabel('Backup passphrase')]],
	['restore-from-s3-upload', '/', at(PAGE, {}, (p) => p.getByRole('radio', { name: /Upload a file/ }).check()), panel('2. Which backup'), undefined, [(p) => p.locator('#file').locator('..')]],
	['restore-from-s3-4-try', '/', at(PAGE, {}, typed), panel('3. Try it first'), undefined, [button('Try it first')]],
	['restore-from-s3-5-result', '/', at(PAGE, TRIED, tried), panel('3. Try it first'), undefined, [button('Restore…')]],
	['restore-from-s3-6-confirm', '/', at(PAGE, TRIED, confirm), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Type panel.example.com to confirm'), (p) => p.getByRole('dialog').getByLabel('Code from your authenticator'), inDialog('Restore ServerDock')]],
	['restore-from-s3-7-running', '/', at(PAGE, { 'state.restore_status': RUNNING }), panel('Restoring ServerDock'), undefined, [(p) => p.locator('li[aria-current="step"]')]],
	['restore-from-s3-8-done', '/', at(PAGE, { 'state.restore_status': APPS }), panel('Restored'), undefined, [(p) => p.getByText('ServerDock is as it was in the backup of').locator('xpath=ancestor::p[1]')]],
	['restore-from-s3-9-apps', '/', at(PAGE, { 'state.restore_status': APPS }), panel('Check your apps'), undefined, [(p) => p.getByRole('link', { name: /Open to deploy again/ }), button(/Remove…/)]],
	['restore-from-s3-go-back', '/', at(PAGE, { 'state.restore_status': DONE }), panel('Restored'), undefined, [button('Try going back (changes nothing)')]],
];
