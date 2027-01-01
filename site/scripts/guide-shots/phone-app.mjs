import { panel, dialog, button, win } from './_helpers.mjs';

// The demo has no devices: the answers, and what the browser says, are given here for these pictures only.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const PAGE = '/settings/devices';
const device = (id, label, provider, over = {}) => ({ id, label, provider, show_names: false, created_at: '2026-12-20T09:00:00Z', last_ok_at: '2026-12-26T09:12:00Z', ...over });
const LIST = { public_key: 'example', devices: [device('a', 'My phone', 'apple', { show_names: true })] };
const MINE = { public_key: 'example', devices: [device('b', 'Chrome on Mac', 'google'), LIST.devices[0]] };

const at = (path, answers = {}, before, then) => async (p) => {
	const all = { 'push.devices': LIST, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	if (before) await p.addInitScript(before);
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
// An iPhone that has the panel open in Safari, not yet from the Home Screen.
const iphone = () => Object.defineProperty(navigator, 'userAgent', { get: () => 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) Version/18.0 Safari/604.1' });
// A browser that is already switched on: nothing is registered, the page is only told so.
const subscribed = () => (navigator.serviceWorker.getRegistration = async () => ({ pushManager: { getSubscription: async () => ({ endpoint: 'https://push.example.com/demo' }) } }));
const named = async (p) => {
	await p.getByLabel('Name of this device').fill('Office computer');
	await p.getByLabel('Show app names in the messages').check();
};

export default [
	['phone-app-1-panel', '/', at('/settings/panel', { 'panel.status': { applied: true, trusted: false, trusted_for_redirects: false, keep_ip: false, keep_ip_source: 'none', dropped_events: 0 } }, undefined, (p) => p.getByRole('textbox', { name: 'Panel domain' }).fill('panel.example.com')), panel('Panel domain'), undefined, [(p) => p.getByRole('textbox', { name: 'Panel domain' }), button('Save panel domain')]],
	['phone-app-2-iphone', '/', at(PAGE, {}, iphone), panel('This device'), undefined, [(p) => p.getByTestId('card-this-device').locator('ol')]],
	['phone-app-3-open', '/', at(PAGE), win, 900, [(p) => p.locator('a[href="/settings/devices"]').first()]],
	['phone-app-4-switch-on', '/', at(PAGE, {}, undefined, named), panel('This device'), undefined, [(p) => p.getByLabel('Name of this device'), (p) => p.getByLabel('Show app names in the messages'), button('Switch on')]],
	['phone-app-5-on', '/', at(PAGE, { 'push.devices': MINE, 'push.confirm': { id: 'b', state: 'on' } }, subscribed), panel('This device'), undefined, [(p) => p.getByText('This device gets your alerts.')]],
	['phone-app-6-test', '/', at(PAGE), panel('Your devices'), undefined, [button(/^Send a test/)]],
	['phone-app-manage', '/', at(PAGE), panel('Your devices'), undefined, [(p) => p.getByRole('checkbox', { name: /Show app names/ }).last(), button(/^Remove/)]],
];
