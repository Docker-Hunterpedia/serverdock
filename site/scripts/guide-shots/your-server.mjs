import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const S = '/servers/local';
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
// The status bar stays at the bottom of the window and would lie over a long page.
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const tab = (name) => (p) => p.getByRole('navigation', { name: 'This server pages' }).getByRole('link', { name, exact: true });
const menu = (name) => (p) => p.locator('.menu-button-root .trigger', { hasText: name }).first();
const pop = (p) => p.locator('.menu-button-root .pop');
const entry = (name) => (p) => p.locator('.menu-button-root .pop').getByRole('button', { name });
const open = (name) => async (p) => {
	await noBar(p);
	await menu(name)(p).click();
	await pop(p).waitFor();
};

// The server buttons not set up yet, for one picture.
const gate = async (p) => {
	await p.route('**/api/v1/actions/host.jobs_status', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, { state: 'not_set_up', can_enable: true, job: undefined });
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: 'Turn on server buttons' }).waitFor();
};
// A job that is still running: the request is answered here, so nothing is made on the demo.
const running = async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/auth.session_info', (r) => r.fulfill(json({ mfa_fresh_until: '2099-01-01T00:00:00Z' })));
	await p.route('**/api/v1/actions/host.swap_make', (r) => r.fulfill(json({ job: 900 })));
	await p.getByRole('button', { name: 'Make swap file' }).click();
	await p.route('**/api/v1/actions/host.jobs_status', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.job = { id: 900, state: 'running' };
		await r.fulfill({ response: res, json: body });
	});
	await p.getByRole('dialog').getByRole('button', { name: 'Make swap file' }).click();
	await p.getByTestId('run-steps').getByText('Now').waitFor();
};
const restartSsh = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: 'Actions for ssh' }).click();
	await entry('Restart')(p).click();
	await p.getByRole('dialog').waitFor();
};
const serviceMenu = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: 'Actions for ssh' }).click();
	await pop(p).waitFor();
};
const addKey = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: 'Add key' }).click();
	await p.getByRole('dialog').waitFor();
};
const cleanAll = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: /^Clean all, up to/ }).click();
	await p.getByRole('dialog').waitFor();
};
const fix = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: /^Fix/ }).first().click();
	await p.getByRole('dialog').waitFor();
};
const repair = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: 'Repair ServerDock', exact: true }).last().click();
	await p.getByRole('dialog').waitFor();
};

export default [
	['your-server-1-open', '/servers', null, win, 620, [link('Servers'), (p) => p.locator('main').getByRole('link', { name: /This server/ }).first()]],
	['your-server-2-overview', S, noBar, win, 660, [tab('Overview')]],
	['your-server-3-server-menu', S, open('Server'), win, 520, [menu('Server')]],
	['your-server-4-free-menu', S, open('Free space'), win, 520, [menu('Free space')]],
	['your-server-5-turn-on', S + '/services', gate, panel('Server buttons'), undefined, [button('Turn on server buttons')]],
	['your-server-6-services', S + '/services', noBar, main, 560, [tab('Services'), button(/^Failed/), button('Actions for ssh')]],
	['your-server-7-service-menu', S + '/services', serviceMenu, (p) => [p.getByRole('heading', { name: 'System services' }).locator('xpath=ancestor-or-self::*[@data-card][1]'), pop(p)], undefined, [entry('Restart')]],
	['your-server-8-restart', S + '/services', restartSsh, dialog, undefined, [inDialog('Restart ssh')]],
	['your-server-9-logs', S + '/logs', noBar, main, 620, [(p) => p.getByLabel('Source'), (p) => p.getByLabel('Search', { exact: true })]],
	['your-server-10-follow', S + '/logs', noBar, panel('Log'), undefined, [button('Follow'), button(/^Download/)]],
	['your-server-11-disk', S + '/disk', noBar, main, 560, [tab('Disk')]],
	['your-server-12-free', S + '/disk', noBar, panel('Free space'), undefined, [button('Free unused images'), button(/^Clean all, up to/)]],
	['your-server-13-clean', S + '/disk', cleanAll, dialog, undefined, [inDialog('Clean all of these')]],
	['your-server-14-settings', S + '/settings', noBar, main, 620, [tab('Settings')]],
	['your-server-15-updates', S + '/settings', noBar, panel('System updates from the dashboard'), undefined, [button(/^Turn (on|off) system updates/)]],
	['your-server-16-auto', S + '/settings', noBar, panel('Automatic security updates'), undefined, [(p) => p.getByLabel('Day'), (p) => p.getByLabel(/^Hour/), button(/^Save automatic/)]],
	['your-server-17-swap', S + '/settings', noBar, panel('Swap file'), undefined, [button('Make swap file')]],
	['your-server-18-job', S + '/settings', running, dialog],
	['your-server-19-zone', S + '/settings', noBar, panel('Time zone'), undefined, [(p) => p.getByLabel('Zone of the server’s clock'), button('Change time zone')]],
	['your-server-20-folder', S + '/settings', noBar, panel('Backup folders on this server'), undefined, [(p) => p.locator('#folder-path'), button('Allow folder')]],
	['your-server-21-keys', S + '/settings', noBar, panel('SSH keys'), undefined, [button('Add key')]],
	['your-server-22-add-key', S + '/settings', addKey, dialog, undefined, [(p) => p.getByRole('dialog').locator('.field').filter({ has: p.locator('textarea') }), inDialog('Continue')]],
	['your-server-23-check-open', S, open('Server'), win, 520, [(p) => pop(p).getByRole('link', { name: 'Check everything' })]],
	['your-server-24-check', S + '/check', noBar, main, 700, [button('Check again')]],
	['your-server-25-fix', S + '/check', fix, dialog, undefined, [(p) => p.getByRole('dialog').locator('button[type="submit"]')]],
	['your-server-26-repair', S + '/check', noBar, panel('Repairs'), undefined, [button('Repair ServerDock')]],
	['your-server-27-repair-confirm', S + '/check', repair, dialog, undefined, [inDialog('Repair ServerDock')]],
];
