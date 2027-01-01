import { panel, main, dialog, button } from './_helpers.mjs';

// The demo's apps run from an image: for these pictures shop/web is built from git. Nothing reaches the demo.
const answers = (routes, then) => async (p) => {
	for (const [name, change] of Object.entries(routes)) {
		await p.route(`**/api/v1/actions/${name}`, async (r) => {
			let data = change;
			if (typeof change === 'function') data = change((await (await r.fetch()).json()).data);
			await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });
		});
	}
	await p.reload({ waitUntil: 'networkidle' });
	await then?.(p);
};
const tokens = {
	tokens: [
		{ name: 'gitlab-read', host: 'gitlab.example.com', username: 'oauth2', has_token: true, used_by: 1, updated_at: '2026-12-20T10:00:00Z' },
		{ name: 'gitlab-status', host: 'gitlab.example.com', username: 'oauth2', has_token: true, used_by: 0, updated_at: '2026-12-20T10:01:00Z' }
	]
};
const git = { repo_url: 'https://gitlab.example.com/shop/web.git', branch: 'main', dockerfile: 'Dockerfile', method: 'dockerfile', kind: 'git', auto_deploy: true, credential: 'gitlab-read' };
const built = { 'services.get': (d) => ({ ...d, git }), 'git_tokens.list': tokens };
const build = (number, status, trigger, when, deploy) => ({ number, status, ref: 'main', source: 'git', trigger, triggered_by: trigger === 'user' ? 'admin' : 'webhook', commit: `${number}a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0`.slice(0, 40), created_at: when, started_at: when, finished_at: when, deploy, method: 'dockerfile' });
const withBuilds = { ...built, 'builds.list': { builds: [build(2, 'succeeded', 'webhook', '2026-12-26T10:40:00Z', 19), build(1, 'succeeded', 'user', '2026-12-25T09:00:00Z', 18)] } };

const newSource = async (p) => {
	await p.getByRole('button', { name: 'Build from a git repository' }).click();
	await p.getByLabel('Repository address').fill('https://gitlab.example.com/shop/web.git');
	await p.getByLabel('Branch', { exact: true }).fill('main');
};
const withStatus = async (p) => {
	await newSource(p);
	await p.getByRole('radio', { name: 'A stored git token' }).check();
	await p.getByLabel('Git token', { exact: true }).selectOption('gitlab-read');
	await p.getByLabel('Commit statuses').selectOption('gitlab');
	await p.getByLabel('Status token', { exact: true }).selectOption('gitlab-status');
};
const webhook = { service: 'shop/web', exists: true, provider: 'gitlab', path: '/api/v1/hooks/build/example-address', created_at: '2026-12-26T11:00:00Z' };
const created = async (p) => {
	await p.route('**/api/v1/actions/webhooks.create', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { ...webhook, secret: 'example-secret-not-a-real-one' } }) }));
	await p.getByLabel('Who calls it').selectOption('gitlab');
	await p.getByRole('button', { name: 'Create webhook' }).click();
	await p.getByTestId('webhook-secret').waitFor();
	// Room for the number badges beside the two texts.
	await p.getByTestId('webhook-secret').locator('code').evaluate((e) => Object.assign(e.style, { display: 'inline-block', paddingRight: '2rem' }));
	await p.getByTestId('webhook-url').evaluate((e) => Object.assign(e.style, { display: 'inline-block', paddingRight: '2rem' }));
	// The demo runs on localhost; on a server the address starts with the panel's name.
	await p.getByTestId('webhook-url').evaluate((e) => (e.textContent = e.textContent.replace(location.origin, 'https://panel.example.com')));
};
const tab = (name) => (p) => p.locator('main').getByRole('link', { name, exact: true }).first();
const card = (id) => (p) => [p.getByTestId(id)];

export default [
	['git-providers-1-builds', '/services/shop/web/builds', null, main, 700, [tab('Deploys'), tab('Builds'), button('Build from a git repository')]],
	['git-providers-2-token', '/settings/builds', answers({ 'git_tokens.list': { tokens: [] } }), panel('Git tokens'), undefined, [button('Add token')]],
	['git-providers-3-token-form', '/settings/builds', answers({ 'git_tokens.list': { tokens: [] } }, async (p) => {
		await p.getByRole('button', { name: 'Add token' }).click();
		await p.getByLabel('Name', { exact: true }).fill('gitlab-read');
		await p.getByLabel('Git host').fill('gitlab.example.com');
		await p.getByLabel('User name').fill('oauth2');
	}), dialog, undefined, [(p) => p.getByLabel('Git host'), (p) => p.getByLabel('Token', { exact: true }), (p) => p.getByRole('button', { name: 'Add token' }).last()]],
	['git-providers-4-source', '/services/shop/web/builds', answers({ 'git_tokens.list': tokens }, newSource), card('card-source'), 655, [(p) => p.getByLabel('Repository address'), (p) => p.getByLabel('Branch', { exact: true })]],
	['git-providers-5-access', '/services/shop/web/builds', answers({ 'git_tokens.list': tokens }, withStatus), (p) => [p.getByRole('group', { name: 'How ServerDock reaches the repository' }), p.getByRole('button', { name: 'Save and build from git' })], undefined, [(p) => p.getByLabel('Git token', { exact: true }), (p) => p.getByLabel('Status token', { exact: true }), button('Save and build from git')]],
	['git-providers-6-webhook', '/services/shop/web/builds', answers({ ...built, 'webhooks.get': { service: 'shop/web', exists: false } }, (p) => p.getByLabel('Who calls it').selectOption('gitlab')), card('card-webhook'), undefined, [(p) => p.getByLabel('Who calls it'), button('Create webhook')]],
	['git-providers-7-secret', '/services/shop/web/builds', answers({ ...built, 'webhooks.get': { service: 'shop/web', exists: false } }, created), card('card-webhook'), 900, [(p) => p.getByTestId('webhook-url'), (p) => p.getByTestId('webhook-secret').locator('code'), button('Copy secret')]],
	['git-providers-8-builds-list', '/services/shop/web/builds', answers({ ...withBuilds, 'webhooks.get': webhook }), card('card-builds'), undefined, [button('Build now')]],
	['git-providers-railpack', '/services/shop/web/builds', answers({ 'git_tokens.list': tokens }, async (p) => {
		await newSource(p);
		await p.getByRole('radio', { name: /Railpack/ }).check();
	}), (p) => [p.getByRole('group', { name: 'Build with' })], undefined, [(p) => p.getByRole('radio', { name: /Railpack/ })]]
];
