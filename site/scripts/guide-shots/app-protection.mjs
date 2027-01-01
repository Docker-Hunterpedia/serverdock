import { panel, dialog, button, inDialog, win } from './_helpers.mjs';

// The demo protects no app: the answers are given here, for these pictures only.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const PAGE = '/services/shop/web/protection';
const ENFORCING = { state: 'enforcing', confirmed_at: '2026-12-26T10:40:00Z' };
const guard = (over = {}) => ({ service: 'shop/web', domains: 2, version: 3, status: ENFORCING, rules: [{ id: 1, name: 'Office only for admin', action: 'block', state: 'on', match: { paths: ['/admin'], cidrs: ['198.51.100.0/24'] } }], settings: { probes: 'on', bans: 'on', visitor_per_min: 600, log: { mode: 'errors', days: 7 }, headers: {}, sensitive: { paths: ['/login'] }, excluded: ['/api/', '/webhook', '/hooks/'] }, counters: { service: 1, refused: { probe: 214, limit: 12 } }, ...over });
const app = (service, state, reason) => ({ service, status: { state, reason } });
const OVERVIEW = { apps: [app('shop/web', 'enforcing'), app('shop/api', 'watching')], log_mb: 200, member_addresses: false, rules_status: ENFORCING, rules_version: 2, servers_behind: [] };
const ban = (n, reason, over = {}) => ({ address: `203.0.113.${n}`, service: 'shop/web', domain: 'shop.example.com', reason, strikes: 1, hits: 31, since: '2026-12-26T10:30:00Z', until: '2026-12-26T11:30:00Z', ...over });
const BANS = { bans: [ban(45, 'probes'), ban(46, 'missing_pages', { hits: 0 })], ranges: [{ service: 'shop/web', range: '203.0.113.0/24', bans: 4 }] };
const NET = { items: ['country', 'tor', 'hosting'].map((kind) => ({ kind, auto: false, present: false, servers: [], source: { name: { country: 'DB-IP', tor: 'Tor Project', hosting: 'Cloud providers and Bing' }[kind], url: 'https://example.com', licence: kind === 'country' ? 'CC BY 4.0' : undefined } })) };

const at = (path, answers = {}, then) => async (p) => {
	const all = { 'guard.get': guard(), 'guard.overview': OVERVIEW, 'guard.bans': BANS, 'netdata.status': NET, 'members.list': { people: [] }, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const turnOn = async (p) => {
	await p.getByRole('button', { name: /^Turn on protection for/ }).first().click();
	await p.getByRole('dialog').waitFor();
};
const rule = async (p) => {
	await p.getByRole('button', { name: 'Add a rule' }).click();
	const d = p.getByRole('dialog');
	await d.getByLabel('Name').fill('Block one network');
	await d.getByLabel('Action').selectOption('block');
	await d.getByLabel('Addresses or ranges').fill('203.0.113.0/24');
};
const card = (id) => (p) => [p.getByRole('heading', { name: id, exact: true }).locator('xpath=ancestor-or-self::*[@data-card][1]')];
const nav = (p) => p.getByRole('navigation', { name: 'ShieldDock pages' });

export default [
	['app-protection-1-open', '/', at('/shield/apps'), win, 820, [(p) => p.getByRole('link', { name: 'ShieldDock', exact: true }).first(), (p) => nav(p).getByRole('link', { name: 'App protection' })]],
	['app-protection-2-turn-on', '/', at('/shield/apps'), card('Your apps'), undefined, [(p) => p.getByRole('button', { name: /^Turn on protection for/ }).first()]],
	['app-protection-3-start', '/', at('/shield/apps', {}, turnOn), dialog, undefined, [inDialog('Turn on protection')]],
	['app-protection-4-tab', '/', at(PAGE), win, 760, [(p) => p.getByRole('link', { name: 'Protection', exact: true }).last()]],
	['app-protection-5-state', '/', at(PAGE), card('Protection'), undefined, [(p) => p.getByTestId('guard-card').locator('p.state').or(p.locator('p.state').first()).first()]],
	['app-protection-6-bans', '/', at(PAGE), card('Probe pack and bans'), undefined, [(p) => p.getByLabel('Probe pack: paths only scanners ask for'), (p) => p.getByLabel('Bans of addresses that keep probing')]],
	['app-protection-7-limits', '/', at(PAGE), card('Limits'), undefined, [(p) => p.getByLabel('Requests a minute per visitor')]],
	['app-protection-8-save', '/', at(PAGE, {}, (p) => p.getByRole('button', { name: 'Save protection' }).scrollIntoViewIfNeeded()), (p) => [p.getByRole('button', { name: 'Save protection' }), ...card('Security headers')(p)], undefined, [button('Save protection')]],
	['app-protection-rules', '/', at(PAGE), card('Rules'), undefined, [button('Add a rule')]],
	['app-protection-rule-form', '/', at(PAGE, {}, rule), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Action'), (p) => p.getByRole('dialog').getByLabel('Addresses or ranges'), inDialog('Save rule')]],
	['app-protection-sensitive', '/', at(PAGE), card('Sensitive paths'), undefined, [button('Add the usual sign-in pages')]],
	['app-protection-check', '/', at(PAGE), card('Browser check'), undefined, [(p) => p.getByText('Check browsers before they reach the app')]],
	['app-protection-attack', '/', at(PAGE), card('Under attack'), undefined, [(p) => p.getByLabel('Hours'), button('Switch on Under attack')]],
	['app-protection-way-in', '/', at(PAGE), card('The way in'), undefined, [(p) => p.getByLabel('A proxy of your own in front of the server')]],
	['app-protection-bans', '/', at('/shield/bans'), card('Active bans'), undefined, [(p) => p.getByRole('button', { name: /^Unban/ }).first(), (p) => p.getByRole('button', { name: /^View requests/ }).first()]],
	['app-protection-network', '/', at('/shield/network'), (p) => [p.getByTestId('net-country')], undefined, [(p) => p.getByRole('button', { name: /^Download monthly/ }).first(), (p) => p.getByRole('button', { name: /^Download now/ }).first()]],
];
