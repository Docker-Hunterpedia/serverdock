import { panel, dialog, win, button, inDialog } from './_helpers.mjs';

const PAGE = '/projects/shop/previews';
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });

// Settings with two services and their variables: the demo's own have none.
const SETTINGS = {
	project: 'shop', configured: true, enabled: true, provider: 'github', repository: 'https://github.com/example/shop', base_domain: 'preview.example.com', forks: false,
	max_open: 3, max_age_days: 7, memory_mb: 512, cpus_milli: 500, open_previews: 2, waiting_full: false, shared_site_ok: false, use_wildcard: false, seed: [], variables: [],
	server_memory_bytes: 4 * 1024 ** 3,
	services: [{ name: 'web', variables: ['DATABASE_URL', 'SESSION_KEY'], has_address: true, has_login: false }, { name: 'db', database: true, variables: [] }]
};
const NEW = { ...SETTINGS, configured: false, enabled: false, provider: undefined, repository: '', base_domain: '' };
const GITLAB = { ...SETTINGS, provider: 'gitlab', repository: 'https://gitlab.example.com/example/shop', credential: '', status_credential: '', hook: { path: '/api/v1/hooks/previews/4f9c2b7a', has_secret: true } };

// The page with other answers, for this picture only. Nothing reaches the demo that would change it.
const state = (settings, then, { previews } = {}) => async (p) => {
	await p.route('**/api/v1/actions/previews.settings_get', (r) => r.fulfill(json(settings)));
	await p.route('**/api/v1/actions/previews.settings_set', (r) => r.fulfill(json({ ...settings, hook_secret: 'example-webhook-secret' })));
	if (previews) await p.route('**/api/v1/actions/previews.list', (r) => r.fulfill(json({ previews })));
	await p.reload();
	await p.waitForLoadState('networkidle');
	// The status bar stays at the bottom of the window and would lie over a long form.
	await p.addStyleTag({ content: 'aside.status { display: none !important; }' });
	await then?.(p);
};
const part = (name) => (p) => p.getByRole('group', { name, exact: true });
const box = (name) => (p) => [part(name)(p)];
const label = (text) => (p) => p.getByLabel(text, { exact: true });

const variables = async (p) => {
	await p.getByLabel('Value of DATABASE_URL (web)').fill('postgres://app:{{db.POSTGRES_PASSWORD}}@db:5432/app');
	await p.getByLabel('Value of SESSION_KEY (web)').fill('example-preview-key');
};
const login = async (p) => {
	await p.getByLabel('User name (empty: no login)').fill('team');
	await p.getByLabel('Password', { exact: true }).fill('example-password');
};
const saved = async (p) => {
	await p.getByRole('button', { name: 'Save settings' }).click();
	await p.getByTestId('preview-secret').waitFor();
	// The address of the demo's own server is not an example.
	await p.getByTestId('preview-hook').evaluate((e) => (e.textContent = 'https://panel.example.com/api/v1/hooks/previews/4f9c2b7a'));
};
// The page is taller than the window the pictures are taken in.
const toEnd = async (p) => {
	await login(p);
	await p.evaluate(() => scrollTo(0, document.body.scrollHeight));
};
const approving = async (p) => {
	await p.getByRole('button', { name: /^Approve/ }).click();
	await p.getByRole('dialog').waitFor();
};
const removing = async (p) => {
	await p.getByRole('button', { name: 'Remove pull request 42' }).click();
	await p.getByRole('dialog').waitFor();
};
const webhookPart = (p) => [p.getByTestId('preview-secret'), p.getByTestId('preview-hook'), p.getByRole('button', { name: 'Replace secret' })];

export default [
	['previews-1-open', '/projects', null, win, 975, [(p) => p.getByRole('link', { name: 'Projects', exact: true }).first(), (p) => p.locator('[data-project="shop"]')]],
	['previews-2-tab', PAGE, state(NEW, undefined, { previews: [] }), win, 600, [(p) => p.getByRole('link', { name: 'Previews', exact: true }), button('Set up previews')]],
	['previews-3-repository', PAGE, state(SETTINGS), box('Repository'), undefined, [label('Git host'), label('Repository')]],
	['previews-4-tokens', PAGE, state(GITLAB), box('Repository'), undefined, [label('Token that fetches'), label('Token that sends commit statuses (another one)')]],
	['previews-5-address', PAGE, state(SETTINGS), box('Where and at which address'), undefined, [label('Server'), label('Domain for previews')]],
	['previews-6-variables', PAGE, state(SETTINGS, variables), box('Variables of previews'), undefined, [label('Value of DATABASE_URL (web)')]],
	['previews-7-login', PAGE, state(SETTINGS, login), box('Login'), undefined, [label('User name (empty: no login)'), label('Password')]],
	['previews-8-limits', PAGE, state(SETTINGS), box('Limits'), undefined, [(p) => p.getByTestId('preview-need')]],
	['previews-9-save', PAGE, state(SETTINGS, toEnd), (p) => [part('Login')(p), p.getByRole('button', { name: 'Save settings' }), p.getByRole('button', { name: 'Switch previews off' })], undefined, [button('Save settings'), button('Switch previews off')]],
	['previews-10-webhook', PAGE, state(GITLAB, saved), (p) => [p.getByTestId('preview-secret'), p.getByRole('button', { name: 'Replace secret' })], undefined, [(p) => p.getByTestId('preview-secret'), (p) => p.locator('p', { has: p.getByTestId('preview-hook') })]],
	['previews-11-list', PAGE, state(SETTINGS), panel('Previews'), undefined, [(p) => p.getByRole('link', { name: /Open preview of pull request 42/ }), (p) => p.locator('p.address').first()]],
	['previews-12-approve', PAGE, state(SETTINGS, approving), dialog, undefined, [inDialog('Approve this commit')]],
	['previews-13-compose', PAGE, state({ ...SETTINGS, compose_path: 'compose.yaml' }), panel('Previews'), undefined, [(p) => p.getByText('What changes in the Compose file: pull request 42')]],
	['previews-14-rebuild', PAGE, state(SETTINGS), panel('Previews'), undefined, [button('Rebuild pull request 39'), button('Remove pull request 39')]],
	['previews-15-remove', PAGE, state(SETTINGS, removing), dialog, undefined, [inDialog('Remove preview')]],
];
