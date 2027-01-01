import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const TOKENS = '/settings/security/tokens';
const inside = (label) => (p) => p.getByRole('dialog').getByLabel(label, { exact: true });

const list = [{ id: 1, name: 'claude', prefix: 'example', scope: 'read', can_propose: true, created_at: '2026-12-20T09:00:00Z', expires_at: '2027-01-19T09:00:00Z', last_used_at: '2026-12-26T10:40:00Z', revoked: false }];
const tokens = async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/tokens.list', (r) => r.fulfill(json({ tokens: list })));
	await p.reload();
	await p.getByRole('cell', { name: 'claude' }).first().waitFor();
};
// The create dialog filled in. The request that would make the token is answered here.
const form = (then) => async (p) => {
	await tokens(p);
	await p.route('**/api/v1/actions/tokens.create', (r) => r.fulfill(json({ id: 2, token: 'sd_EXAMPLE-TOKEN', scope: 'read', expires_at: '2027-01-25T11:00:00Z' })));
	await p.getByRole('button', { name: /Create a token/ }).click();
	const d = p.getByRole('dialog');
	await d.getByLabel('Name', { exact: true }).fill('claude');
	await d.getByLabel('Expires', { exact: true }).selectOption('30');
	await then?.(p);
};
const ask = async (p) => {
	await p.getByRole('dialog').getByLabel('May ask for changes').check();
};
const logs = async (p) => {
	const d = p.getByRole('dialog');
	await d.getByLabel('Let this client read logs').check();
	await d.getByLabel('shop', { exact: true }).check();
	await d.getByLabel('I understand what is sent').check();
};
const create = async (p) => {
	await p.getByRole('dialog').getByRole('button', { name: /^Create token/ }).click();
	await p.getByRole('heading', { name: 'Copy it now' }).waitFor();
};
const revoke = async (p) => {
	await tokens(p);
	await p.getByRole('button', { name: /^Revoke token/ }).click();
	await p.getByRole('dialog').waitFor();
};

// One request waiting and two decided, as an AI client would leave them.
const waiting = {
	id: 1, action: 'services.deploy', target: 'shop/web', state: 'pending', risk: 'mutate', token: 'claude', owner: 'admin@example.com', owner_role: 'admin', digest: 'example',
	input: '{"service":"shop/web","image":"ghcr.io/example/shop-web:2.5.0"}', reason: 'Version 2.5.0 was released with the checkout fix.', created_at: '2026-12-26T10:50:00Z', expires_at: '2026-12-26T11:50:00Z',
	plan: { title: 'Deploy shop/web', state: 'Running', lines: [{ label: 'Image', now: 'ghcr.io/example/shop-web:2.4.1', then: 'ghcr.io/example/shop-web:2.5.0' }] }
};
const decided = [
	{ id: 2, action: 'services.restart', target: 'shop/api', state: 'done', risk: 'mutate', token: 'claude', owner: 'admin@example.com', owner_role: 'admin', input: '{}', reason: '', result: 'restarted', created_at: '2026-12-26T09:00:00Z', expires_at: '2026-12-26T10:00:00Z', decided_at: '2026-12-26T09:05:00Z' },
	{ id: 3, action: 'services.rollback', target: 'blog/site', state: 'rejected', risk: 'mutate', token: 'claude', owner: 'admin@example.com', owner_role: 'admin', input: '{}', reason: '', created_at: '2026-12-25T09:00:00Z', expires_at: '2026-12-25T10:00:00Z', decided_at: '2026-12-25T09:10:00Z' }
];
const changes = (requests, then) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/changes.list', (r) => r.fulfill(json({ pending: requests.filter((x) => x.plan).length, requests })));
	await p.reload();
	await then?.(p);
};
const request = changes([waiting, ...decided], (p) => p.getByRole('heading', { name: 'Request 1: Deploy shop/web' }).waitFor());
const approve = async (p) => {
	await request(p);
	await p.getByRole('button', { name: /^Approve/ }).click();
	await p.getByRole('dialog').waitFor();
};
const exact = async (p) => {
	await request(p);
	await p.getByText('Exactly what would run').click();
};
const card = panel('Request 1: Deploy shop/web');

export default [
	['mcp-1-settings', '/settings', noBar, win, 700, [link('All settings'), (p) => p.locator('main').getByRole('link', { name: /API tokens/ }).first()]],
	['mcp-2-create', TOKENS, tokens, main, 560, [button(/Create a token/)]],
	['mcp-3-form', TOKENS, form(), dialog, undefined, [inside('Name'), inside('Read'), inDialog(/^Create token/)]],
	['mcp-4-token', TOKENS, form(create), dialog, undefined, [inDialog('Copy token'), inDialog('I have copied it')]],
	['mcp-5-ask', TOKENS, form(ask), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('May ask for changes')]],
	['mcp-6-logs', TOKENS, form(logs), (p) => [inside('Let this client read logs')(p).locator('xpath=ancestor::div[1]'), inside('I understand what is sent')(p).locator('xpath=ancestor::div[1]')], undefined, [inside('Let this client read logs'), (p) => p.locator('#token-log-projects'), inside('I understand what is sent')]],
	['mcp-7-attention', '/', changes([waiting]), win, 620, [link('Change requests'), (p) => p.locator('main').getByRole('link', { name: /change request/i }).first()]],
	['mcp-8-request', '/changes', request, card, undefined, [button(/^Approve/), button(/^Reject/)]],
	['mcp-9-exact', '/changes', exact, card, undefined, [(p) => p.getByText('Exactly what would run')]],
	['mcp-10-approve', '/changes', approve, dialog, undefined, [inDialog('Approve and run')]],
	['mcp-11-decided', '/changes', request, panel('Decided')],
	['mcp-12-revoke', TOKENS, tokens, main, 560, [button(/^Revoke token/)]],
	['mcp-13-confirm', TOKENS, revoke, dialog, undefined, [inDialog('Revoke token')]],
];
