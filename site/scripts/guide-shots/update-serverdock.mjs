import { panel, dialog, win, button, inDialog, offerUpdate } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
// An update on offer on a page that has no update button of its own: only the top bar shows it.
const offered = async (p) => {
	await p.route('**/api/v1/actions/system.maintenance', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data.update, { latest: '0.4.0', newer: true, self_update: true });
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: /^Update ServerDock: version/ }).waitFor();
};
const openDialog = async (p) => {
	await p.getByRole('button', { name: 'Update to 0.4.0' }).click();
	await p.getByRole('dialog').getByRole('button', { name: 'Update now' }).waitFor();
};
// An update that is running, or one that ended. Every request is answered here, so nothing is updated on the demo.
const progress = (job, current, wait) => async (p) => {
	await offerUpdate(openDialog)(p);
	await p.route('**/api/v1/actions/system.update', (r) => r.fulfill(json({ job_id: 900 })));
	await p.route('**/api/v1/actions/system.maintenance', (r) => r.fulfill(json({ backup: { passphrase_set: true, daily_on: true, local_only: false, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false }, update: { current, latest: '0.4.0', newer: current !== '0.4.0', check_on: true, stale_file: false, releases_url: 'https://github.com/Docker-Hunterpedia/serverdock/releases', self_update: true, job: { id: 900, ...job } }, attention: [] })));
	await p.getByRole('dialog').getByRole('button', { name: 'Update now' }).click();
	await p.getByRole('dialog').getByText(wait, { exact: true }).first().waitFor({ timeout: 15000 });
};

export default [
	['update-serverdock-1-button', '/', offered, win, 420, [button(/^Update ServerDock: version/)]],
	['update-serverdock-2-settings', '/settings', noBar, win, 1100, [link('Settings'), (p) => p.locator('main a[href="/settings/updates"]').first()]],
	['update-serverdock-3-page', '/settings/updates', offerUpdate(), panel('ServerDock updates'), undefined, [button('Check now'), button(/^Turn the daily check/)]],
	['update-serverdock-4-backup', '/settings/backups', noBar, win, 760, [button('Back up now')]],
	['update-serverdock-5-open', '/settings/updates', offerUpdate(), panel('ServerDock updates'), undefined, [button('Update to 0.4.0')]],
	['update-serverdock-6-dialog', '/settings/updates', offerUpdate(openDialog), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('link', { name: /Release notes/ }), inDialog('Update now')]],
	['update-serverdock-7-running', '/settings/updates', progress({ state: 'running', step: 'backup' }, '0.3.0', 'Now'), dialog],
	['update-serverdock-8-done', '/settings/updates', progress({ state: 'succeeded', step: 'checking' }, '0.4.0', 'ServerDock 0.4.0 is running.'), dialog, undefined, [inDialog('Reload this page')]],
];
