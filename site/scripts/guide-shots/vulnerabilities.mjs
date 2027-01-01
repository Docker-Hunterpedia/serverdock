import { answered, button, link, main, win } from './_helpers.mjs';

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
	['vulnerabilities-off', '/shield/vulnerabilities', null, main, undefined, [button('Turn off the daily check')]]
];
