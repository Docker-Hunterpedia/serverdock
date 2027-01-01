import { panel, dialog, main, press, firewall, OFF, WAITING, button, inDialog, win } from './_helpers.mjs';

export default [
	['firewall-1-open', '/servers', null, win, 620, [(p) => p.getByRole('link', { name: 'Servers', exact: true }).first(), (p) => p.locator('main').getByRole('link', { name: /This server|local/ }).first()]],
	['firewall-2-tab', '/servers/local/firewall', firewall(OFF), win, 560, [(p) => p.getByRole('link', { name: 'Firewall', exact: true })]],
	['firewall-3-ports', '/servers/local/firewall', firewall(OFF), panel('What can be reached from the internet'), undefined, [button(/Keep open when on port 6379/)]],
	['firewall-4-turn-on', '/servers/local/firewall', firewall(OFF), panel('Firewall'), undefined, [button('Turn firewall on')]],
	['firewall-5-confirm', '/servers/local/firewall', firewall(OFF, press('Turn firewall on')), dialog, undefined, [(p) => p.locator('dialog[open] p.warn').first(), inDialog('Turn firewall on')]],
	['firewall-6-keep', '/servers/local/firewall', firewall(WAITING), main, 620, [button(/^Keep/), button('Go back')]],
	['firewall-7-on', '/servers/local/firewall', firewall({}), panel('Firewall')],
	['firewall-open-port', '/servers/local/firewall', null, panel('What can be reached from the internet'), undefined, [button(/Keep open port 6379/)]],
	['firewall-open-port-confirm', '/servers/local/firewall', press(/Keep open port 6379/), dialog, undefined, [inDialog(/Open port/)]],
	['firewall-ssh-confirm', '/servers/local/firewall', async (p) => (await p.getByLabel('These addresses only').check(), await p.getByRole('button', { name: 'Save' }).first().click()), dialog, undefined, [inDialog('Change SSH access')]],
	['firewall-ufw', '/servers/local/firewall', firewall({ ...OFF, warnings: ['ufw is on.'], blocker: 'other', ufw: { seen: 'a'.repeat(64), keep: ['tcp/25'], addresses: [], closing: ['tcp/8080'], docker: false, blocked: [], ports: [{ port: 'tcp/22', everybody: false, from: ['203.0.113.0/24'] }, { port: 'tcp/80', everybody: true, from: [] }, { port: 'tcp/443', everybody: true, from: [] }, { port: 'tcp/9000', everybody: true, from: [] }], lost: ['ufw limit 2000/tcp'] } }), (p) => [p.getByRole('button', { name: /Turn ufw off/ }).locator('xpath=ancestor::*[@data-card][1]')], undefined, [button(/Turn ufw off/)]],
	['firewall-ssh', '/servers/local/firewall', (p) => p.getByLabel('These addresses only').check(), panel('Who may use SSH'), undefined, [(p) => p.getByLabel('These addresses only'), (p) => p.locator('#fw-addr'), button(/SSH access|Save/)]],
];
