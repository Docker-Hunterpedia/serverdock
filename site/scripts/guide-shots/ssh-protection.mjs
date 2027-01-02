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

// The same change after the sign-in of step "Test" was seen.
const seen = async (p) => {
	await answered('host.ssh_signins', (d) => (d.proof = { account: 'deploy', address: '198.51.100.7', at: Date.now() * 1000 }))(p);
	await waiting(p);
	await p.getByText('A sign-in with a key was seen').waitFor();
};
const open = (then) => answered('host.ssh_keys', OPEN, then);
const password = panel('Password sign-in');
const root = panel('Root sign-in');
const own = (p) => p.getByRole('button', { name: /^Use the server’s own setting \(now/ });

export default [
	['ssh-protection-1-open', '/shield', null, win, 620, [link('ShieldDock'), link('SSH protection')]],
	['ssh-protection-keys', '/shield/ssh', null, panel('Keys on this server'), undefined, [link('Add or remove keys')]],
	['ssh-protection-page', '/shield/ssh', open(), main, 1048, [button('Turn password sign-in off')]],
	['ssh-protection-confirm', '/shield/ssh', open(press('Turn password sign-in off')), dialog, undefined, [inDialog('Turn password sign-in off')]],
	['ssh-protection-test', '/shield/ssh', async (p) => {
		await waiting(p);
		// Room for the number beside the command.
		await p.getByTestId('keep-bar').getByText('ssh deploy@').evaluate((e) => Object.assign(e.style, { display: 'inline-block', paddingRight: '2.5rem' }));
	}, (p) => [p.getByTestId('keep-bar')], undefined, [(p) => p.getByTestId('keep-bar').getByText('ssh deploy@'), (p) => p.getByLabel(/Keep without testing/)]],
	['ssh-protection-keep', '/shield/ssh', seen, (p) => [p.getByTestId('keep-bar')], undefined, [button(/^Keep$/), button('Go back')]],
	['ssh-protection-done', '/shield/ssh', null, password],
	['ssh-protection-root-keys', '/shield/ssh', open(), root, undefined, [button('Root with a key only')]],
	['ssh-protection-root', '/shield/ssh', null, root, undefined, [button('Turn root sign-in off')]],
	['ssh-protection-root-confirm', '/shield/ssh', async (p) => press('Turn root sign-in off')(p), dialog, undefined, [inDialog('Turn root sign-in off')]],
	['ssh-protection-undo', '/shield/ssh', null, password, undefined, [own]],
	['ssh-protection-undo-confirm', '/shield/ssh', async (p) => own(p).click(), dialog, undefined, [inDialog('Use the server’s setting')]],
	['ssh-protection-failed', '/shield/ssh', null, panel('Failed sign-ins, last 24 hours')],
	['ssh-protection-locked-out', '/shield/ssh', null, panel('If you are locked out')]
];
