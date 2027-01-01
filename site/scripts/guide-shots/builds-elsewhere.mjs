import { panel, button } from './_helpers.mjs';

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
// web1 of the demo, as a connected server that was made a builder.
const builder = { 'servers.list': (d) => ({ ...d, servers: d.servers.map((s) => (s.name === 'web1' ? { ...s, arch: 'amd64', builder: true } : s)) }) };
const choose = (p) => p.getByLabel('Builder for amd64').selectOption('web1');

// GitHub Actions. The demo's shop/web runs an image of ghcr.io already.
const hook = (exists) => ({ exists, repository: 'ghcr.io/example/shop-web', registry_credential: true, ...(exists ? { path: '/api/v1/hooks/image/example-address', created_at: '2026-12-26T11:00:00Z' } : {}) });
const workflow = { ...hook(true), environment: 'serverdock', secrets: ['SERVERDOCK_HOOK_URL', 'SERVERDOCK_HOOK_SECRET'], file: '.github/workflows/serverdock-deploy.yml', warnings: ['ServerDock cannot see whether the environment is limited to the branch.'], workflow: 'name: deploy\non:\n  push:\n    branches: [main]\n# the rest of the file is written by ServerDock\n' };
const steps = (over, then) => answers({ 'image_hooks.get': hook(false), ...over }, async (p) => {
	// With a hook the steps are open already.
	const start = p.getByRole('button', { name: 'Build in GitHub Actions' });
	await start.or(p.getByRole('heading', { name: '3. Say what to build' })).first().waitFor();
	if (await start.count()) await start.click();
	await p.getByRole('heading', { name: '3. Say what to build' }).waitFor();
	await then?.(p);
});
const made = async (p) => {
	await p.route('**/api/v1/actions/image_hooks.create', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { ...hook(true), secret: 'example-secret-not-a-real-one' } }) }));
	await p.getByRole('button', { name: 'Make hook' }).click();
	await p.getByTestId('ci-secret').waitFor();
};
const written = async (p) => {
	await p.route('**/api/v1/actions/ci.workflow', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: workflow }) }));
	await p.getByRole('button', { name: 'Write the workflow' }).click();
	await p.getByTestId('ci-url').waitFor();
	// The demo runs on localhost; on a server the address starts with the panel's name.
	// Room for the ring around the button beside the address.
	await p.getByRole('button', { name: 'Copy address' }).evaluate((e) => (e.style.marginLeft = '0.75rem'));
	await p.getByTestId('ci-url').evaluate((e) => (e.textContent = e.textContent.replace(location.origin, 'https://panel.example.com')));
};
const page = '/services/shop/web/builds';
const step = (title) => (p) => p.getByRole('heading', { name: title }).locator('xpath=ancestor::li[1]');

export default [
	['builds-elsewhere-1-builds-card', '/settings/builds', answers(builder, choose), panel('Builder servers'), undefined, [(p) => p.getByLabel('Builder for amd64'), button('Save builders')]],
	['builds-elsewhere-2-open', page, null, (p) => [p.locator('main')], 700, [button('Build in GitHub Actions')]],
	['builds-elsewhere-3-image', page, steps({ 'image_hooks.get': { exists: false, repository: 'nginx', registry_credential: false } }), (p) => [step('1. Name the image on GitHub\'s registry')(p)], undefined, [(p) => p.getByLabel('Image', { exact: true }), button('Save image')]],
	['builds-elsewhere-4-hook', page, steps({}), (p) => [step('2. Make the deploy hook')(p)], undefined, [button('Make hook')]],
	['builds-elsewhere-5-secret', page, steps({}, made), (p) => [step('2. Make the deploy hook')(p)], undefined, [button('Copy secret')]],
	['builds-elsewhere-6-what', page, steps({ 'image_hooks.get': hook(true) }), (p) => [step('3. Say what to build')(p)], undefined, [(p) => p.getByLabel('Branch', { exact: true }), button('Write the workflow')]],
	['builds-elsewhere-7-secrets', page, steps({ 'image_hooks.get': hook(true) }, written), (p) => [step('4. Make the GitHub environment and limit it to the branch')(p), step('5. Add the two secrets')(p)], undefined, [(p) => p.getByRole('button', { name: 'Copy address' })]],
	['builds-elsewhere-8-file', page, steps({ 'image_hooks.get': hook(true) }, written), (p) => [step('6. Save the workflow file')(p)], undefined, [button('Download the file'), button('Copy the text')]]
];
