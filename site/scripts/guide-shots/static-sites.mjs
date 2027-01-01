import { win, button } from './_helpers.mjs';

const answers = (routes, then) => async (p) => {
	for (const [name, change] of Object.entries(routes)) {
		await p.route(`**/api/v1/actions/${name}`, async (r) => {
			const data = change((await (await r.fetch()).json()).data);
			await r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data }) });
		});
	}
	await p.reload({ waitUntil: 'networkidle' });
	await then?.(p);
};
// The demo has no static site: for these pictures shop/web is one, built from a folder of its repository.
const site = (d) => ({ ...d, static: { dir: 'public', spa: false }, state: 'published', git: { repo_url: 'https://github.com/example/shop-web', branch: 'main', dockerfile: 'Dockerfile', method: 'dockerfile', kind: 'git', auto_deploy: true } });

const form = async (p) => {
	await p.getByRole('radio', { name: 'A git repository' }).check();
	await p.getByLabel('Name', { exact: true }).fill('www');
	await p.getByLabel('Repository address').fill('https://github.com/example/website');
	await p.getByLabel('Branch', { exact: true }).fill('main');
	await p.getByLabel('Folder with the files').fill('public');
};
const url = '/services/new?from=static&project=hello';
const card = (p) => [p.getByRole('heading', { name: 'Repository and name' }).locator('xpath=ancestor-or-self::*[@data-card][1]')];

export default [
	['static-sites-1-choose', '/projects/hello?new=1', null, win, 760, [(p) => p.locator('main').getByText('Static site', { exact: true }).locator('xpath=ancestor::*[self::a or self::button][1]')]],
	['static-sites-2-files', url, form, card, 900, [(p) => p.getByRole('radio', { name: 'A git repository' }), (p) => p.getByLabel('Repository address'), (p) => p.getByLabel('Folder with the files')]],
	['static-sites-3-create', url, form, (p) => [p.getByRole('checkbox', { name: /Single-page app/ }).locator('xpath=ancestor::label[1]'), p.locator('details.more').last(), p.getByRole('button', { name: 'Create and deploy' })], undefined, [(p) => p.getByRole('checkbox', { name: /Single-page app/ }), button('Create and deploy')]],
	['static-sites-4-published', '/services/shop/web', answers({ 'services.get': site }), (p) => [p.getByTestId('card-site')], undefined, [(p) => p.getByText(/^Published:/)]],
	['static-sites-5-settings', '/services/shop/web', answers({ 'services.get': site }), (p) => [p.getByRole('heading', { name: 'Static site', exact: true }).last().locator('xpath=ancestor-or-self::*[@data-card][1]')], undefined, [(p) => p.getByLabel('Folder with the files'), (p) => p.getByRole('checkbox', { name: /Single-page app/ }), button('Save settings')]]
];
