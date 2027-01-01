import { button } from './_helpers.mjs';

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
// The demo's apps run from an image: for these pictures shop/web is built from git and has a file.
const git = { repo_url: 'https://github.com/example/shop-web', branch: 'main', dockerfile: 'Dockerfile', method: 'dockerfile', kind: 'git', auto_deploy: true };
const file = {
	service: 'shop/web', git: true, enabled: true, path: '', read_at: 'serverdock.toml',
	live: { commit: '1a2b3c4d5e6f7a8b9c0d1a2b3c4d5e6f7a8b9c0d', keys: ['app.port', 'app.memory', 'health.path'], lowered: [], not_used: [] },
	live_values: { 'app.port': '3000', 'app.memory': '512 MB', 'health.path': '/healthz' },
	text: 'version = 1\n\n[app]\nport   = 3000\nmemory = "512MB"\n\n[health]\npath = "/healthz"\n'
};
const section = (p) => [p.locator('section[aria-labelledby="h-config"]')];
const url = '/services/shop/web';

export default [
	['config-file-1-source', '/services/new?from=git&project=hello', null, (p) => [p.getByRole('heading', { name: 'Repository and name' }).locator('xpath=ancestor-or-self::*[@data-card][1]')], undefined, [(p) => p.getByText(/ServerDock reads serverdock\.toml from the repository/)]],
	['config-file-2-switch', url, answers({ 'services.get': (d) => ({ ...d, git }), 'services.config_file': file }, async (p) => {
		// A window tall enough that the card is not under the line about ServerDock itself.
		await p.setViewportSize({ width: 1100, height: 5000 });
		await p.getByLabel('File path in the repository').waitFor();
		// Room for the ring between the button and the line under it.
		await p.getByText(/^The next build looks for/).evaluate((e) => (e.style.marginTop = '0.75rem'));
	}), section, undefined, [(p) => section(p)[0].getByRole('switch'), (p) => p.getByLabel('File path in the repository'), button('Save config file')]],
	['config-file-3-live', url, answers({ 'services.get': (d) => ({ ...d, git }), 'services.config_file': file }, (p) => p.getByText('Show the file').click()), (p) => [p.getByTestId('config-live')], undefined, [(p) => p.getByTestId('config-live').locator('ul')]]
];
