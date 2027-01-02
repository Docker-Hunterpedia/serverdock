import { answered, button, dialog, inDialog, link, main, panel, press, win } from './_helpers.mjs';

// The moment after Turn on: the demo's own check does not run.
const checking = answered('dependencies.status', (d) => Object.assign(d.apps.find((a) => a.service === 'blog/web'), { on: true, state: 'checking' }));

export default [
	['app-dependencies-1-open', '/shield', null, win, 620, [link('ShieldDock'), link('App dependencies')]],
	['app-dependencies-list', '/shield/dependencies', null, main, undefined, [button(/^Turn on/)]],
	['app-dependencies-confirm', '/shield/dependencies', press(/^Turn on/), dialog, undefined, [(p) => p.getByLabel(/Never send names that begin with/), inDialog('Turn on and send names')]],
	['app-dependencies-how', '/shield/dependencies', null, panel('How this works')],
	['app-dependencies-refresh', '/shield/dependencies', checking, main, undefined, [button('Refresh')]],
	['app-dependencies-details', '/shield/dependencies', null, main, undefined, [button(/^Details/)]],
	['app-dependencies-result', '/shield/dependencies', press(/^Details/), dialog, undefined, [inDialog('Copy for your AI')]],
	['app-dependencies-check-now', '/shield/dependencies', null, main, undefined, [button(/^Check now/)]],
	['app-dependencies-off', '/shield/dependencies', null, main, undefined, [button(/^Turn off/)]],
	['app-dependencies-off-confirm', '/shield/dependencies', press(/^Turn off/), dialog, undefined, [inDialog('Turn off')]]
];
