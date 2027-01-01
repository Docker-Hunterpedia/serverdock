import { panel, dialog, button, inDialog, win } from './_helpers.mjs';

// The demo has no Cloudflare zone: the answers are given here, for these pictures only. Each picture starts
// on the home page, sets the answers and only then opens its page.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const ZONE = { zone: 'example.com', state: 'ok', token_set: true, token_hint: 'demo', token_expires_at: '2027-03-17T00:00:00Z', ssl_mode: 'strict', checked_at: '2026-12-26T09:12:00Z', records: 3, dns01_domains: [] };
const zones = (over = {}) => ({ address: { ipv4: '203.0.113.20' }, server_addresses: [], pending_deletions: [], zones: [ZONE], ...over });
const RECORD = { type: 'A', name: 'new.example.com', content: '203.0.113.20', state: 'ok', checked_at: '2026-12-26T10:58:00Z' };
const domain = (name, over = {}) => ({ name, service: 'shop/web', source: 'automatic', state: 'secure', primary: false, issuer: "Let's Encrypt", not_after: '2027-03-20T00:00:00Z', days_left: 84, zone: 'example.com', records: [{ ...RECORD, name }], ...over });
const NOT_FOUND = { code: 'dns_nxdomain', heading: 'Needs action: no DNS record', happened: 'The name shop.example.com has no DNS record.', todo: 'Add an A record for it.' };

const at = (path, answers = {}, then) => async (p) => {
	const all = { 'dns.zones_list': zones(), 'tunnel.status': { exists: false, domains: [], server: '', warning: '', remove_warning: '' }, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await then?.(p);
};
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const NEW = '/services/shop/web/domains/new';
const typed = (name, then) => async (p) => {
	await p.getByLabel('Domain name').fill(name);
	await then?.(p);
};
const ticked = typed('new.example.com', (p) => p.getByLabel('Create the DNS record for me').check());
const confirmAdd = async (p) => {
	await ticked(p);
	await p.getByRole('button', { name: 'Add domain', exact: true }).click();
	await p.getByRole('dialog').waitFor();
};
const page = (d, then) => at(`/services/shop/web/domains/${d.name}`, { 'domains.list': { domains: [d] } }, async (p) => {
	await noBar(p);
	await then?.(p);
});
const broken = domain('shop.example.com', { records: [], state: 'needs_action', issuer: undefined, not_after: undefined, days_left: undefined, dns: { code: 'dns_nxdomain', checked_at: '2026-12-26T10:50:00Z', message: NOT_FOUND } });

export default [
	['dns-cloudflare-1-open', '/', at('/settings/dns'), win, 900, [(p) => p.locator('a[href="/settings/dns"]').first()]],
	['dns-cloudflare-2-address', '/', at('/settings/dns', { 'dns.zones_list': zones({ address: {}, zones: [] }) }, noBar), panel("This server's address"), undefined, [button(/Change address/)]],
	['dns-cloudflare-3-address-form', '/', at('/settings/dns', { 'dns.zones_list': zones({ address: {}, zones: [] }) }, async (p) => {
		await p.getByRole('button', { name: /Change address/ }).click();
		await p.getByLabel('Public IPv4 address').fill('203.0.113.20');
	}), dialog, undefined, [(p) => p.getByLabel('Public IPv4 address'), inDialog('Save address')]],
	['dns-cloudflare-4-add', '/', at('/settings/dns', { 'dns.zones_list': zones({ zones: [] }) }, noBar), panel('Zones'), undefined, [button('Add zone')]],
	['dns-cloudflare-5-token', '/', at('/settings/dns', { 'dns.zones_list': zones({ zones: [] }) }, async (p) => {
		await p.getByRole('button', { name: 'Add zone' }).click();
		await p.getByRole('dialog').getByLabel('Zone', { exact: true }).fill('example.com');
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Zone', { exact: true }), (p) => p.getByRole('dialog').getByLabel('API token'), inDialog('Add zone')]],
	['dns-cloudflare-6-zone', '/', at('/settings/dns', {}, noBar), panel('Zones'), undefined, [(p) => p.getByRole('cell').filter({ hasText: 'Working' }).first()]],
	['dns-cloudflare-7-domains', '/', at('/services/shop/web/domains', { 'domains.list': { domains: [domain('shop.example.com', { primary: true })] } }), win, 640, [(p) => p.getByRole('link', { name: 'Domains', exact: true }).last(), (p) => p.getByRole('link', { name: 'Add domain' }).first()]],
	['dns-cloudflare-8-form', '/', at(NEW, { 'domains.list': { domains: [] } }, ticked), panel('Add domain to web'), 860, [(p) => p.getByLabel('Domain name'), (p) => p.getByLabel('Create the DNS record for me'), button('Add domain')]],
	['dns-cloudflare-9-confirm', '/', at(NEW, { 'domains.list': { domains: [] } }, confirmAdd), dialog, undefined, [inDialog('Add new.example.com')]],
	['dns-cloudflare-10-record', '/', page(domain('new.example.com')), panel('DNS'), undefined, [(p) => p.getByTestId('dns-records')]],
	['dns-cloudflare-fix', '/', page(broken), panel('DNS'), undefined, [button(/Create record/)]],
	['dns-cloudflare-proxy', '/', page(domain('new.example.com')), panel('Cloudflare proxy'), undefined, [button("Turn on Cloudflare's proxy")]],
	['dns-cloudflare-wildcard', '/', at(NEW, { 'domains.list': { domains: [] } }, typed('*.example.com')), panel('Add domain to web'), 520, [(p) => p.getByTestId('wildcard-note')]],
	['dns-cloudflare-remove', '/', page(domain('new.example.com'), async (p) => {
		await p.getByRole('button', { name: 'Remove new.example.com' }).click();
		await p.getByRole('dialog').waitFor();
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByText("Keep ServerDock's DNS records at Cloudflare", { exact: true })]],
	['dns-cloudflare-pending', '/', at('/settings/dns', { 'dns.zones_list': zones({ pending_deletions: [{ type: 'A', name: 'old.example.com', content: '203.0.113.20', zone: 'example.com' }] }) }, noBar), panel('Waiting to be deleted'), undefined, [button(/Delete now/)]],
	['dns-cloudflare-token-replace', '/', at('/settings/dns', { 'dns.zones_list': zones({ zones: [{ ...ZONE, state: 'refused', state_detail: 'Cloudflare refused the token.' }] }) }, noBar), panel('Zones'), undefined, [button(/Replace token of/)]],
	['dns-cloudflare-restored', '/', at('/settings/dns', { 'dns.zones_list': zones({ hold: { since: '2026-12-25T08:00:00Z', pending_deletions: [] } }) }, noBar), (p) => [p.getByTestId('dns-hold')], undefined, [button('This machine replaces the old one')]],
];
