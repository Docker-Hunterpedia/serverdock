import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const PAGE = '/servers/local/updates';

// The Updates tab in another state, for one picture.
const updates = (change, then) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/host.updates_status', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		change(body.data);
		await r.fulfill({ response: res, json: body });
	});
	await p.route('**/api/v1/actions/host.updates_log', (r) => r.fulfill(json({ seq: 8, running: true, cut: false, text: 'Reading package lists...\nSetting up libssl3t64 (3.0.13-0ubuntu3.5) ...\nSetting up openssl (3.0.13-0ubuntu3.5) ...\n' })));
	await p.reload();
	await p.getByRole('heading', { name: 'Waiting updates' }).waitFor();
	await then?.(p);
};
// Nothing run and nothing to restart: a server that has updates waiting and nothing else.
const waiting = (d) => {
	d.restart_needed = 'off';
	d.run = undefined;
};
const running = (d) => {
	d.restart_needed = 'off';
	d.job = { id: 900, state: 'running' };
	d.run = { kind: 'upgrade', state: 'running', interrupted: false, seq: 8, started_at: new Date().toISOString(), message: '' };
};
const restarting = (d) => {
	d.job = { id: 901, state: 'running' };
	d.run = { kind: 'reboot', state: 'rebooting', interrupted: false, seq: 9, started_at: new Date().toISOString(), message: '' };
};
const off = (d) => {
	d.state = 'off';
};
const turnOn = async (p) => {
	await p.route('**/api/v1/actions/host.server_settings', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.updates = 'off';
		await r.fulfill({ response: res, json: body });
	});
	await updates(off, (q) => q.getByRole('button', { name: 'Turn on system updates' }).waitFor())(p);
};
const ask = (name) => async (p) => {
	await p.getByRole('button', { name }).first().click();
	await p.getByRole('dialog').waitFor();
};

export default [
	['safe-server-updates-1-warning', '/', noBar, win, 620, [link('Home'), (p) => p.locator('main').getByText('Install updates').first()]],
	['safe-server-updates-2-backup', '/settings/backups', noBar, win, 720, [button('Back up now')]],
	['safe-server-updates-3-open', PAGE, noBar, win, 520, [link('Servers'), (p) => p.getByRole('navigation', { name: 'This server pages' }).getByRole('link', { name: 'Updates', exact: true })]],
	['safe-server-updates-4-check', PAGE, updates(waiting), panel('Waiting updates'), undefined, [button('Check for updates')]],
	['safe-server-updates-5-install', PAGE, updates(waiting), panel('Waiting updates'), undefined, [button(/^Install \d/)]],
	['safe-server-updates-6-confirm', PAGE, updates(waiting, ask(/^Install \d/)), dialog, undefined, [inDialog(/^Install \d/)]],
	['safe-server-updates-7-running', PAGE, updates(running, (p) => p.getByTestId('host-log').getByText('openssl').waitFor()), panel('Latest run'), undefined, [(p) => p.getByTestId('host-log')]],
	['safe-server-updates-8-restart-needed', PAGE, noBar, main, 420, [button('Restart server')]],
	['safe-server-updates-9-restart-confirm', PAGE, updates(() => {}, ask('Restart server')), dialog, undefined, [inDialog(/^Restart /)]],
	['safe-server-updates-10-restarting', PAGE, updates(restarting, (p) => p.getByTestId('host-reconnect').waitFor()), main, 420, [(p) => p.getByTestId('host-reconnect')]],
	['safe-server-updates-11-activity', '/infrastructure', noBar, panel('Recent activity')],
	['safe-server-updates-12-services', '/projects', noBar, win, 975, [link('Projects'), (p) => p.getByRole('button', { name: /^Needs attention/ }).first()]],
	['safe-server-updates-13-interrupted', PAGE, updates((d) => { d.dpkg_interrupted = true; d.restart_needed = 'off'; }), main, 420, [button('Repair update')]],
	['safe-server-updates-14-turn-on', PAGE, turnOn, panel('Waiting updates'), undefined, [button('Turn on system updates')]],
];
