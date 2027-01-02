import { answered, button, link, main, panel, win } from './_helpers.mjs';

// Something to do in every kind of row: the demo's own system and database are supported.
const old = answered('security.status', (d) => {
	d.end_of_support = d.end_of_support.map((t) => (t.kind === 'system' ? { ...t, state: 'ending', date: '2027-02-28', extended: undefined } : t.kind === 'database' ? { ...t, state: 'ending', version: '14', date: '2027-03-01' } : t));
}, (p) => p.addStyleTag({ content: '.next a { display: inline-block; margin-top: 0.5rem; }' }));
const card = panel('System, Docker, databases and apps');
const next = (name) => (p) => p.getByRole('link', { name }).first();

export default [
	['end-of-support-1-open', '/shield', null, win, 620, [link('ShieldDock'), link('End of support')]],
	['end-of-support-list', '/shield/end-of-support', null, main],
	['end-of-support-refresh', '/shield/end-of-support', null, main, 420, [button('Refresh')]],
	['end-of-support-system', '/shield/end-of-support', old, card, undefined, [next('How to move apps')]],
	['end-of-support-database', '/shield/end-of-support', old, card, undefined, [next(/^Upgrade it/)]],
	['end-of-support-app', '/shield/end-of-support', old, card, undefined, [(p) => p.getByText('Raise the runtime version').filter({ visible: true }).first()]]
];
