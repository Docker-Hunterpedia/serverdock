import { main, win, panel, dialog, button, inDialog, press } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const tab = (p) => p.getByRole('navigation', { name: 'Project pages' }).getByRole('link', { name: 'Settings', exact: true });
const label = (name) => (p) => p.getByLabel(name);
const copy = (p) => p.getByRole('link', { name: 'Copy production into a new environment' });

// A project that has a staging environment with no service yet: the demo's projects have only production.
const withStaging = (then) => async (p) => {
	await p.route('**/api/v1/actions/environments.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.environments.push({ project: 'shop-staging', environment: 'staging', server: 'local', services: [] });
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: 'Actions for staging' }).waitFor();
	await then?.(p);
};
const actions = (p) => p.getByRole('button', { name: 'Actions for staging' }).click();
const entry = (name) => (p) => p.getByRole('list', { name: 'Actions for staging' }).getByRole('button', { name });

// A database with a volume, so that the question before a delete offers to delete it: the demo's has none listed.
const deleting = async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		if (body.data.service === 'shop/db') body.data.volumes = [{ kind: 'volume', name: 'data', target: '/var/lib/postgresql/data' }];
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('button', { name: 'Delete project' }).click();
	await p.getByRole('dialog').getByLabel('Type shop to confirm').fill('shop');
};

export default [
	['project-settings-1-open', '/projects', null, win, 975, [menu, shop]],
	['project-settings-2-tab', '/projects/shop/settings', null, main, 420, [tab]],
	['project-settings-3-title', '/projects/shop/settings', null, panel('General'), undefined, [label('Title (only a label)'), label('Description'), button('Save changes')]],
	['project-settings-4-new', '/projects/shop/settings', null, panel('Environments'), undefined, [button('New environment')]],
	['project-settings-5-name', '/projects/shop/settings', async (p) => (await press('New environment')(p), await p.getByRole('dialog').getByLabel('Environment name').fill('staging')), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Environment name'), inDialog('Create environment')]],
	['project-settings-6-copy', '/projects/shop/settings', null, panel('Environments'), undefined, [copy]],
	['project-settings-7-menu', '/projects/shop/settings', withStaging(actions), (p) => [...panel('Environments')(p), p.getByRole('region', { name: 'Danger zone' })], undefined, [entry('Rename'), entry('Delete')]],
	['project-settings-8-rename', '/projects/shop/settings', withStaging(async (p) => (await actions(p), await entry('Rename')(p).click(), await p.getByRole('dialog').getByLabel('Environment name').fill('test'))), dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Environment name'), inDialog('Rename')]],
	['project-settings-9-remove', '/projects/shop/settings', withStaging(async (p) => (await actions(p), await entry('Delete')(p).click())), dialog, undefined, [inDialog('Delete shop-staging')]],
	['project-settings-10-delete', '/projects/shop/settings', null, (p) => [p.getByRole('region', { name: 'Danger zone' })], undefined, [button('Delete project')]],
	['project-settings-11-confirm', '/projects/shop/settings', deleting, dialog, undefined, [(p) => p.getByRole('dialog').getByLabel('Also delete volumes'), (p) => p.getByRole('dialog').getByLabel('Type shop to confirm'), inDialog(/^Delete shop/)]],
];
