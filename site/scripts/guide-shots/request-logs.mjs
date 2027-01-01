import { panel, dialog, button, inDialog, win } from './_helpers.mjs';

// The demo keeps no request log and has no Cloudflare zone: the answers are given here, for these pictures only.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const PAGE = '/services/shop/web/requests';
const ID = '00000000000000000000000000000001';
const line = (n, minute, method, path, status, over = {}) => ({ id: String(n).padStart(32, '0'), time: `2026-12-26T10:${minute}:00Z`, method, path, status, duration_ms: 14 + n * 9, bytes: 1800 + n * 311, domain: 'shop.example.com', address: `198.51.100.${20 + n}`, via: 'direct', user_agent: 'Mozilla/5.0 (example browser)', country: 'DE', ...over });
const LINES = [
	line(1, '52', 'POST', '/cart', 500, { ray: '0000000000000001-FRA', via: 'cloudflare' }),
	line(2, '49', 'GET', '/products/42', 404),
	line(3, '41', 'POST', '/password-reset/[hidden]', 502),
	line(4, '30', 'GET', '/admin', 403, { decision: 'block', rule: 1 })
];
const SEARCH = { addresses: true, lines: LINES, cursor: 'older', done: false, examined: 5000, limited_lines: 0, disk_lines: 0, logging: 'errors', oldest: '2026-12-19T08:00:00Z', service: 'shop/web' };
const TRACE = { id: LINES[0].id, at: LINES[0].time, service: 'shop/web', line: LINES[0], notes: [], output: [{ service: 'shop/web', line: `request ${LINES[0].id} POST /cart` }, { service: 'shop/web', line: `request ${LINES[0].id} error: database is not answering` }, { service: 'shop/db', line: `request ${LINES[0].id} connection limit reached` }] };
const ZONE = { id: 1, label: 'example.com', zone_id: '00000000000000000000000000000000', has_token: true, last_used_at: '2026-12-26T09:00:00Z', limits_at: '2026-12-26T09:00:00Z' };
const NOTE = 'Make a token of its own with only Zone, Analytics, Read for this one zone.';

const at = (path, answers = {}, then) => async (p) => {
	const all = { 'requests.search': SEARCH, 'requests.trace': TRACE, 'cf_analytics.list': { zones: [], max: 8, token_note: NOTE }, ...answers };
	for (const [name, data] of Object.entries(all)) await p.route(`**/api/v1/actions/${name}`, (r) => r.fulfill(json(data)));
	await p.goto(new URL(path, p.url()).href, { waitUntil: 'networkidle' });
	await p.locator('h1').first().waitFor();
	await p.waitForTimeout(500);
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const searched = async (p) => {
	await p.getByRole('button', { name: 'Search requests' }).click();
	await p.getByRole('button', { name: /^Details of POST/ }).first().waitFor();
};
const details = async (p) => {
	await searched(p);
	await p.getByRole('button', { name: /^Details of POST/ }).first().click();
	await p.getByRole('dialog').waitFor();
};
const traced = async (p) => {
	await details(p);
	await p.getByRole('dialog').getByRole('button', { name: 'Trace', exact: true }).click();
	await p.getByText(/Trace ready/).waitFor();
};
const withZone = { 'cf_analytics.list': { zones: [ZONE], max: 8, token_note: NOTE } };
const settings = (then) => at(PAGE, {}, async (p) => {
	await p.getByLabel('Request log', { exact: true }).waitFor();
	await then?.(p);
});
const addZone = async (p) => {
	await p.getByLabel('Label').fill('example.com');
	await p.getByLabel('Zone ID').fill('00000000000000000000000000000000');
};

export default [
	['request-logs-1-open', '/', at(PAGE), win, 720, [(p) => p.getByRole('link', { name: 'Monitoring', exact: true }).last()]],
	['request-logs-2-settings', '/', settings((p) => p.getByLabel('Request log', { exact: true }).selectOption('errors')), panel('Request log and ID settings'), undefined, [(p) => p.getByLabel('Request ID', { exact: true }).last(), (p) => p.getByLabel('Request log', { exact: true }), button('Save log settings')]],
	['request-logs-3-all', '/', settings((p) => p.getByLabel('Request log', { exact: true }).selectOption('all')), panel('Request log and ID settings'), undefined, [(p) => p.getByLabel('Keep 1 in N successful requests'), (p) => p.getByLabel('Days kept (1 to 30)'), (p) => p.getByLabel('Visitor addresses')]],
	['request-logs-4-search', '/', at(PAGE, {}, (p) => p.getByLabel('Status', { exact: true }).fill('errors')), panel('Requests'), undefined, [(p) => p.getByLabel('Status', { exact: true }), button('Search requests')]],
	['request-logs-5-results', '/', at(PAGE, {}, searched), panel('Requests'), undefined, [(p) => p.getByRole('button', { name: /^Details of POST/ }).first()]],
	['request-logs-6-details', '/', at(PAGE, {}, details), dialog, undefined, [inDialog('Trace')]],
	['request-logs-7-trace', '/', at(PAGE, {}, traced), dialog, undefined, [(p) => p.getByRole('dialog').locator('ul.out')]],
	['request-logs-more', '/', at(PAGE, {}, (p) => p.getByText('More filters', { exact: true }).click()), panel('Requests'), undefined, [(p) => p.getByText('More filters', { exact: true })]],
	['request-logs-older', '/', at(PAGE, {}, searched), panel('Requests'), undefined, [button('Read older lines')]],
	['request-logs-by-id', '/', at(PAGE, {}, (p) => p.getByLabel('Request ID').first().fill(ID)), panel('Requests'), undefined, [(p) => p.getByLabel('Request ID').first(), button('Trace this request ID')]],
	['request-logs-block', '/', at(PAGE, {}, details), dialog, undefined, [inDialog('Block this address…'), inDialog('Block this country…')]],
	['request-logs-cf-open', '/', at('/shield/cloudflare', {}), win, 760, [(p) => p.getByRole('link', { name: 'ShieldDock', exact: true }).first(), (p) => p.getByRole('navigation', { name: 'ShieldDock pages' }).getByRole('link', { name: /Cloudflare/ })]],
	['request-logs-cf-zone', '/', at('/shield/cloudflare', {}, addZone), panel('Zones'), undefined, [(p) => p.getByLabel('Label'), (p) => p.getByLabel('Zone ID'), (p) => p.getByLabel('API token'), button('Save zone')]],
	['request-logs-cf-lookup', '/', at('/shield/cloudflare', withZone, (p) => p.locator('#look-value').fill('0000000000000001-FRA')), panel('Look up'), undefined, [(p) => p.locator('#look-kind'), (p) => p.locator('#look-value'), button('Ask Cloudflare')]],
	['request-logs-cf-details', '/', at(PAGE, withZone, details), dialog, undefined, [inDialog('Ask Cloudflare')]],
];
