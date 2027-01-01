import { button, dialog, inDialog, link, main, press, win } from './_helpers.mjs';

export default [
	['app-dependencies-1-open', '/shield', null, win, 620, [link('ShieldDock'), link('App dependencies')]],
	['app-dependencies-list', '/shield/dependencies', null, main, undefined, [button(/^Turn on/)]],
	['app-dependencies-confirm', '/shield/dependencies', press(/^Turn on/), dialog, undefined, [(p) => p.getByLabel(/Never send names that begin with/), inDialog('Turn on and send names')]],
	['app-dependencies-result', '/shield/dependencies', press(/^Details/), dialog, undefined, [inDialog('Copy for your AI')]]
];
