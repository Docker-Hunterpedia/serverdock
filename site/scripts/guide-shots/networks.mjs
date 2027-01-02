import { panel, main, win, dialog, button, inDialog } from './_helpers.mjs';

const PAGE = '/projects/shop/networks';
const DOCKER = '/docker/networks';
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
// The status bar stays at the bottom of the window and would lie over a long page.
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });

// The networks of shop in another state, for one picture. What would change something is answered here too.
const networks = (change, then) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/projects.networks', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		change(body.data);
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('heading', { name: 'Your networks' }).waitFor();
	await then?.(p);
};
// Nothing set up: no network of its own, every service with internet.
const open = (d) => {
	d.preset = 'open';
	d.networks = d.networks.filter((n) => n.shared);
	for (const s of d.services) Object.assign(s, { no_internet: false, internet: 'yes' });
};
const ask = (action, names) => (p) => p.route(`**/api/v1/actions/${action}`, (r) => r.fulfill({ status: 409, contentType: 'application/json', body: JSON.stringify({ error: { code: 'confirm_reach', message: 'this changes who reaches whom' }, names }) }));
const protect = async (p) => {
	await ask('networks.preset', ['shop/web and shop/db can no longer reach each other'])(p);
	await p.getByRole('button', { name: /^Protect the database/ }).click();
	await p.getByRole('dialog').waitFor();
};
const adding = async (p) => {
	await p.getByRole('button', { name: 'Add network' }).click();
	const d = p.getByRole('dialog');
	await d.getByLabel('Name').fill('reports');
	await d.getByLabel('api', { exact: true }).check();
	await d.getByLabel('db', { exact: true }).check();
};
const shared = async (p) => {
	await noBar(p);
	await p.getByRole('button', { name: 'Add shared network' }).click();
	await p.getByRole('dialog').getByLabel('Name').fill('billing');
};
const members = async (p) => {
	await p.getByRole('button', { name: /Change services in reports/ }).click();
	await p.getByRole('dialog').waitFor();
};
const cut = async (p) => {
	await ask('networks.save', ['shop/worker will not reach the internet'])(p);
	await p.getByRole('button', { name: 'Cut off internet for worker' }).click();
	await p.getByRole('dialog').waitFor();
};
const tested = async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/networks.test', (r) => r.fulfill(json({ result: 'reached', name: 'api', port: 8080, ms: 3 })));
	await p.getByLabel('From').selectOption('shop/web');
	await p.getByLabel('To', { exact: true }).selectOption('shop/api');
	await p.getByRole('button', { name: 'Test', exact: true }).click();
	await p.getByText(/web reaches api/).waitFor();
};
const pending = (d) => {
	const s = d.services.find((x) => x.name === 'web');
	s.pending = true;
};
const box = (name) => (p) => p.getByRole('region', { name });

export default [
	['networks-1-open', '/projects', null, win, 975, [(p) => p.getByRole('link', { name: 'Projects', exact: true }).first(), (p) => p.locator('[data-project="shop"]')]],
	['networks-2-tab', PAGE, networks(open), win, 660, [(p) => p.getByRole('link', { name: 'Networks', exact: true })]],
	['networks-3-preset', PAGE, networks(open), main, 445, [(p) => p.getByRole('button', { name: /^Protect the database/ })]],
	['networks-4-confirm', PAGE, networks(open, protect), dialog, undefined, [inDialog('Protect the database')]],
	['networks-5-applied', PAGE, noBar, main, 530, [(p) => p.getByRole('button', { name: /^Protect the database/ }), box('Network database')]],
	['networks-6-add', PAGE, null, main, 260, [button('Add network')]],
	['networks-7-form', PAGE, adding, dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Name'), inDialog('Save network')]],
	['networks-8-shared', DOCKER, noBar, win, 560, [(p) => p.getByRole('link', { name: 'Docker', exact: true }).first(), button('Add shared network')]],
	['networks-9-shared-form', DOCKER, shared, dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Name'), inDialog('Add network')]],
	['networks-10-change', PAGE, noBar, (p) => [box('Shared network reports')(p)], undefined, [button(/Change services in reports/)]],
	['networks-11-members', PAGE, members, dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('blog/site'), inDialog('Save network')]],
	['networks-12-name', PAGE, noBar, (p) => [box('Shared network reports')(p)], undefined, [button(/Copy the name of db/)]],
	['networks-13-internet', PAGE, networks(open, (p) => p.getByRole('button', { name: 'Cut off internet for worker' }).scrollIntoViewIfNeeded()), panel('Internet'), undefined, [button('Cut off internet for worker')]],
	['networks-14-cut', PAGE, networks(open, cut), dialog, undefined, [inDialog('Cut off internet')]],
	['networks-15-matrix', PAGE, noBar, panel('Who can reach whom'), undefined, [(p) => p.getByRole('group', { name: 'Who can reach whom' })]],
	['networks-16-test', PAGE, tested, panel('Test a connection'), undefined, [(p) => p.getByLabel('From'), (p) => p.getByLabel('To', { exact: true }), button('Test')]],
	['networks-17-app', '/services/shop/web', noBar, panel('Who can reach this app'), undefined, [(p) => p.getByTestId('reach-inside')]],
	['networks-18-apply', PAGE, networks(pending), main, 330, [button('Apply now')]],
];
