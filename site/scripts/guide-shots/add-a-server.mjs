import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();

// The list of servers in another state, for one picture.
const servers = (change) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/servers.list', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		change(body.data);
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('heading', { name: 'Servers', exact: true }).waitFor();
	await p.locator('[data-server="local"]').first().waitFor();
};
const turnedOff = (d) => {
	d.enabled = false;
	d.servers = d.servers.filter((s) => s.kind === 'local');
};
const waiting = (d) => {
	d.servers.push({ name: 'web2', kind: 'worker', state: 'pending', status: 'pending', connected: false, projects: 0, services: 0, created_at: '2026-12-26T10:55:00Z', token_expires_at: '2026-12-26T11:55:00Z' });
};

// The server web1 in another state, for one picture.
const web1 = (over, then) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/servers.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, { caps: ['identity/1', 'upgrade/1', 'image/1'], app_subnet: '10.210.0.0/24', hub_version: '0.3.0', arch: 'amd64', enrolled_at: '2026-12-20T21:05:00Z', clock_offset_s: 0.1 }, over);
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByTestId('server-status').waitFor();
	// The tunnel card only says that the demo cannot ask Cloudflare.
	await p.evaluate(() => [...document.querySelectorAll('h2')].find((h) => h.textContent === 'Cloudflare tunnel')?.closest('.panel')?.remove());
	await then?.(p);
};
const press = (name) => async (p) => {
	await p.getByRole('button', { name }).first().click();
	await p.getByRole('dialog').waitFor();
};
const addDialog = async (p) => {
	await press('Add server…')(p);
	await p.getByRole('dialog').getByLabel('Name').fill('web2');
};
// The window with the command. The request is answered here with made-up values, so no token is made.
const token = async (p) => {
	await p.route('**/api/v1/actions/servers.add', (r) => r.fulfill(json({ name: 'web2', token: 'EXAMPLE-TOKEN', expires_at: '2026-12-26T12:00:00Z', ca_fingerprint: 'sha256:EXAMPLE', server_url: 'wss://hub.example.com:7443/agent/connect', reenroll: false, command: '' })));
	await addDialog(p);
	await p.getByRole('dialog').getByRole('button', { name: 'Make token…' }).click();
	await p.getByRole('button', { name: 'Copy command' }).waitFor();
};
const reenroll = async (p) => {
	await press(/^Re-enroll/)(p);
	await p.getByRole('dialog').getByTestId('reenroll-clears').getByText(/registr/).waitFor();
};
// The buttons at the foot of the card Status.
const foot = (p) => [p.getByTestId('server-status').locator('.action-row').first(), p.getByTestId('server-status').locator('.action-row').last()];
const revoked = { state: 'revoked', status: 'revoked', connected: false, caps: [] };

export default [
	['add-a-server-1-off', '/servers', servers(turnedOff), main, 520],
	['add-a-server-2-open', '/servers', noBar, win, 620, [link('Servers'), button('Add server…')]],
	['add-a-server-3-name', '/servers', addDialog, dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Name'), inDialog('Make token…')]],
	['add-a-server-4-command', '/servers', token, dialog, undefined, [(p) => p.getByRole('dialog').getByRole('group', { name: 'How to install the agent' }), inDialog('Copy command'), inDialog('I have copied it')]],
	['add-a-server-5-waiting', '/servers', servers(waiting), main, 520, [(p) => p.getByRole('row').filter({ hasText: 'web2' })]],
	['add-a-server-6-connected', '/servers', noBar, main, 420, [(p) => p.getByRole('row').filter({ hasText: 'web1' })]],
	['add-a-server-7-page', '/servers/web1', web1({}), main, 640],
	['add-a-server-8-upgrade', '/servers/web1', web1({ agent_version: '0.2.1' }), foot, undefined, [button(/^Upgrade agent/)]],
	['add-a-server-9-upgrade-confirm', '/servers/web1', web1({ agent_version: '0.2.1' }, press(/^Upgrade agent/)), dialog, undefined, [inDialog('Upgrade web1')]],
	['add-a-server-10-keys', '/servers/web1', web1({}), foot, undefined, [button(/^Renew certificate/), button(/^Re-enroll/), button(/^Revoke/)]],
	['add-a-server-11-reenroll', '/servers/web1', web1({}, reenroll), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Re-enroll'), inDialog('Make token…')]],
	['add-a-server-12-revoke', '/servers/web1', web1({}, press(/^Revoke/)), dialog, undefined, [inDialog('Revoke web1')]],
	['add-a-server-13-remove', '/servers/web1', web1(revoked), foot, undefined, [button(/^Delete its DNS records/), button(/^Remove/)]],
	['add-a-server-14-remove-confirm', '/servers/web1', web1(revoked, press(/^Remove/)), dialog, undefined, [(p) => p.getByRole('dialog').locator('input'), inDialog('Remove web1')]],
];
