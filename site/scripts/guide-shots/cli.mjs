import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const TOKENS = '/settings/security/tokens';
const inside = (label) => (p) => p.getByRole('dialog').getByLabel(label, { exact: true });

const list = [{ id: 1, name: 'laptop', prefix: 'example', scope: 'write', created_at: '2026-12-20T09:00:00Z', expires_at: '2027-01-19T09:00:00Z', last_used_at: '2026-12-26T10:40:00Z', revoked: false }];
const tokens = async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/tokens.list', (r) => r.fulfill(json({ tokens: list })));
	await p.reload();
	await p.getByRole('cell', { name: 'laptop' }).first().waitFor();
};
// The create dialog filled in. The request that would make the token is answered here.
const form = (upload, then) => async (p) => {
	await tokens(p);
	await p.route('**/api/v1/actions/tokens.create', (r) => r.fulfill(json({ id: 2, token: 'sd_EXAMPLE-TOKEN', scope: 'write', expires_at: '2027-01-25T11:00:00Z' })));
	await p.getByRole('button', { name: /Create a token/ }).click();
	const d = p.getByRole('dialog');
	await d.getByLabel('Name', { exact: true }).fill(upload ? 'ci upload' : 'laptop');
	await d.getByLabel('Write', { exact: true }).check();
	if (upload) await d.getByLabel('Only upload to one app (optional)').fill('shop/web');
	await d.getByLabel('Expires', { exact: true }).selectOption('30');
	await then?.(p);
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

const build = { number: 3, ref: '', source: 'upload', status: 'running', stage: 'build', method: 'dockerfile', trigger: 'user', triggered_by: 'token', created_at: '2026-12-26T10:59:00Z', started_at: '2026-12-26T10:59:10Z' };
const building = async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/builds.list', (r) => r.fulfill(json({ builds: [build] })));
	await p.route('**/api/v1/actions/builds.get', (r) => r.fulfill(json({ build, cancellable: true })));
	await p.route('**/api/v1/actions/builds.log', (r) => r.fulfill(json({ kept: true, running: true, text: '#5 [2/4] COPY . .\n#6 [3/4] RUN npm ci\n', next: 40, cut: false })));
	await p.reload();
	await p.locator('main').getByRole('button', { name: /3/ }).first().click();
	await p.getByRole('button', { name: 'Cancel build #3' }).waitFor();
};

export default [
	['cli-1-settings', '/settings', noBar, win, 700, [link('All settings'), (p) => p.locator('main').getByRole('link', { name: /API tokens/ }).first()]],
	['cli-2-create', TOKENS, tokens, main, 560, [button(/Create a token/)]],
	['cli-3-form', TOKENS, form(false), dialog, undefined, [inside('Name'), inside('Write'), inDialog(/^Create token/)]],
	['cli-4-token', TOKENS, form(false, create), dialog, undefined, [inDialog('Copy token'), inDialog('I have copied it')]],
	['cli-5-upload', TOKENS, form(true), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Only upload to one app (optional)')]],
	['cli-6-jobs', '/services/shop/web/jobs', noBar, panel('Run a command once'), undefined, [button('Run command')]],
	['cli-7-cancel', '/services/shop/web/builds', building, (p) => [p.getByRole('button', { name: 'Cancel build #3' }).locator('xpath=ancestor::section[1]')], undefined, [button('Cancel build #3')]],
	['cli-8-revoke', TOKENS, tokens, main, 560, [button(/^Revoke token/)]],
	['cli-9-confirm', TOKENS, revoke, dialog, undefined, [inDialog('Revoke token')]],
];
