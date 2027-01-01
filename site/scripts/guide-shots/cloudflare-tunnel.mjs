import { panel, dialog, button, inDialog, win } from './_helpers.mjs';

// The demo has no Cloudflare: the answers are given here, for these pictures only. Each picture starts on the
// home page, sets the answers and only then opens its page.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const WARNING = "Anyone who can manage tunnels in this Cloudflare account can reach this server's network: its SSH and panel ports and everything else that listens on it, other machines on the same network, and the cloud provider's metadata address. The Cloudflare account can also read and answer the traffic of the sites that go through the tunnel.";
const REMOVE = 'Deleting the tunnel at Cloudflare also ends its connections and deletes everything attached to it there, private network routes that a person added to this tunnel included.';
const NONE = { exists: false, domains: [], server: '', warning: WARNING, remove_warning: REMOVE };
const ON = { ...NONE, exists: true, state: 'on', status: 'connected', name: 'serverdock-demo-server', version: '2026.12.0', domains: ['shop.example.com'] };
const ZONES = { address: { ipv4: '203.0.113.20' }, server_addresses: [], pending_deletions: [], zones: [{ zone: 'example.com', state: 'ok', token_set: true, ssl_mode: 'strict', records: 1, dns01_domains: [] }] };
const domain = (over = {}) => ({ name: 'shop.example.com', service: 'shop/web', source: 'automatic', state: 'secure', primary: true, issuer: "Let's Encrypt", not_after: '2027-03-20T00:00:00Z', days_left: 84, zone: 'example.com', records: [{ type: 'CNAME', name: 'shop.example.com', content: '0f8a.cfargotunnel.com', state: 'ok', proxied: true }], ...over });

const at = (path, answers = {}, then) => async (p) => {
	const all = { 'dns.zones_list': ZONES, 'tunnel.status': NONE, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await then?.(p);
};
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const press = (name) => async (p) => {
	await noBar(p);
	await p.getByRole('button', { name }).first().click();
	await p.getByRole('dialog').waitFor();
};
const filled = async (p) => {
	await press(/Create a tunnel/)(p);
	await p.getByRole('dialog').getByLabel('I have read the warning and accept it').check();
};
const SERVER = '/servers/local';
const page = (d, tunnel = ON, then) => at('/services/shop/web/domains/shop.example.com', { 'domains.list': { domains: [d] }, 'tunnel.status': tunnel }, async (p) => {
	await noBar(p);
	await then?.(p);
});

export default [
	['cloudflare-tunnel-1-open', '/', at('/servers'), win, 620, [(p) => p.getByRole('link', { name: 'Servers', exact: true }).first(), (p) => p.locator('main').getByRole('link', { name: /This server|local/ }).first()]],
	['cloudflare-tunnel-2-card', '/', at(SERVER, {}, noBar), panel('Cloudflare tunnel'), undefined, [button(/Create a tunnel/)]],
	['cloudflare-tunnel-3-create', '/', at(SERVER, {}, filled), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Cloudflare account token'), (p) => p.getByRole('dialog').getByText('I have read the warning and accept it', { exact: true }), inDialog('Create the tunnel')]],
	['cloudflare-tunnel-4-connected', '/', at(SERVER, { 'tunnel.status': ON }, noBar), panel('Cloudflare tunnel'), undefined, [(p) => p.getByTestId('tunnel').locator('dd').first()]],
	['cloudflare-tunnel-5-move', '/', page(domain({ records: [{ type: 'A', name: 'shop.example.com', content: '203.0.113.20', state: 'ok' }] })), panel('How visitors reach it'), undefined, [button('Move into the tunnel')]],
	['cloudflare-tunnel-6-confirm', '/', page(domain(), ON, press('Move into the tunnel')), dialog, undefined, [inDialog('Move into the tunnel')]],
	['cloudflare-tunnel-7-moving', '/', page(domain({ via: 'moving', via_to: 'tunnel' })), panel('How visitors reach it'), undefined, [button('Finish now')]],
	['cloudflare-tunnel-8-done', '/', page(domain({ via: 'tunnel' })), panel('How visitors reach it'), undefined, [button('Move to a direct record')]],
	['cloudflare-tunnel-add-domain', '/', at('/services/shop/web/domains/new', { 'domains.list': { domains: [] }, 'tunnel.status': ON }, async (p) => {
		await noBar(p);
		await p.getByLabel('Domain name').fill('new.example.com');
		await p.getByLabel('Through the Cloudflare tunnel').check();
	}), panel('Add domain to web'), 685, [(p) => p.getByLabel('Through the Cloudflare tunnel')]],
	['cloudflare-tunnel-remove', '/', at(SERVER, { 'tunnel.status': { ...ON, domains: [] } }, press(/Remove the tunnel/)), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Cloudflare account token (optional)'), inDialog('Remove the tunnel')]],
];
