import { answered, button, dialog, inDialog, link, main, panel, press, win } from './_helpers.mjs';

// The demo's server takes keys only already: these pictures show it before that.
const OPEN = (d) => {
	d.ssh = { ...d.ssh, password_login: 'on', accepts_passwords: 'on' };
	d.protection = { ...d.protection, password: 'own', root: 'own', root_now: 'yes' };
};
// A change that waits for Keep.
const waiting = async (p) => {
	await answered('host.ssh_wait', (d) => Object.assign(d, { mine: true, change: { id: 'c'.repeat(32), seconds_left: 160, password: 'off', root: 'own', unfinished: false } }))(p);
	await p.getByRole('button', { name: 'Go back' }).waitFor();
};

export default [
	['ssh-protection-1-open', '/shield', null, win, 620, [link('ShieldDock'), link('SSH protection')]],
	['ssh-protection-page', '/shield/ssh', answered('host.ssh_keys', OPEN), main, 1048, [button('Turn password sign-in off')]],
	['ssh-protection-confirm', '/shield/ssh', answered('host.ssh_keys', OPEN, press('Turn password sign-in off')), dialog, undefined, [inDialog('Turn password sign-in off')]],
	['ssh-protection-keep', '/shield/ssh', waiting, main, 760, [button(/^Keep$/), button('Go back')]],
	['ssh-protection-root', '/shield/ssh', null, panel('Root sign-in'), undefined, [button('Turn root sign-in off')]]
];
