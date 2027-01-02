import { answered, button, dialog, inDialog, link, main, panel, press, win } from './_helpers.mjs';

// The demo has the check on: this is the page before that.
const OFF = (d) => {
	d.vulnerabilities = { ...d.vulnerabilities, state: 'off' };
	d.items = [];
};
const both = async (p) => {
	await answered('security.status', (d) => ((d.on = false), (d.vulnerabilities = { ...d.vulnerabilities, state: 'off' })))(p);
	await answered('security.vulnerabilities', OFF)(p);
};

export default [
	['vulnerabilities-1-open', '/shield', null, win, 620, [link('ShieldDock'), link('Vulnerabilities')]],
	['vulnerabilities-2-turn-on', '/shield/vulnerabilities', both, main, 900, [button('Turn on the daily check')]],
	['vulnerabilities-list', '/shield/vulnerabilities', null, main, undefined, [(p) => p.getByRole('link', { name: /See the \d+ waiting updates/ }), (p) => p.getByRole('button', { name: /^Details/ }).first()]],
	['vulnerabilities-refresh', '/shield/vulnerabilities', answered('security.vulnerabilities', (d) => (d.vulnerabilities = { ...d.vulnerabilities, checking: true })), main, 760, [button('Refresh')]],
	['vulnerabilities-filters', '/shield/vulnerabilities', (p) => p.addStyleTag({ content: 'ul.chips { margin-bottom: 1rem; }' }), panel('Security problems on this server'), undefined, [(p) => p.getByRole('list', { name: 'Show' })]],
	['vulnerabilities-details', '/shield/vulnerabilities', press(/^Details/), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('link', { name: 'Open Updates' })]],
	['vulnerabilities-update', '/shield/vulnerabilities', null, panel('Security problems on this server'), undefined, [(p) => p.getByRole('link', { name: /See the \d+ waiting updates/ })]],
	['vulnerabilities-check-now', '/shield/vulnerabilities', null, panel('Security problems on this server'), undefined, [button('Check now')]],
	['vulnerabilities-off-confirm', '/shield/vulnerabilities', press('Turn off the daily check'), dialog, undefined, [inDialog('Turn off')]],
	['vulnerabilities-off', '/shield/vulnerabilities', null, main, undefined, [button('Turn off the daily check')]]
];
