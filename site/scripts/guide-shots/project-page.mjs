import { main, win, dialog, panel, button, press } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const tab = (name) => (p) => p.getByRole('navigation', { name: 'Project pages' }).getByRole('link', { name, exact: true });

// The canvas with the cards in two rows, so that their words can be read; the demo has no saved places. The window is
// made as high as the picture and the cards are fitted to it.
const canvas = (then, height = 900) => async (p) => {
	await p.route('**/api/v1/actions/projects.links', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.positions = [['web', 0, 0], ['api', 380, 0], ['worker', 0, 260], ['db', 380, 260]].map(([service, x, y]) => ({ service, x, y }));
		await r.fulfill({ response: res, json: body });
	});
	await p.setViewportSize({ width: 1100, height });
	await p.reload();
	await p.locator('[data-service="web"]').waitFor();
	await p.getByRole('button', { name: 'Fit to screen' }).click();
	await p.waitForTimeout(600);
	await then?.(p);
};
const item = (name) => (p) => p.getByRole('menuitem', { name });
const dots = (p) => p.getByRole('button', { name: 'Actions for web' }).click();

export default [
	['project-page-1-open', '/projects', null, win, 975, [menu, shop]],
	['project-page-2-canvas', '/projects/shop', canvas(), main, 900, [(p) => p.locator('[data-service="web"]')]],
	['project-page-3-zoom', '/projects/shop', canvas(), main, 900, [(p) => p.getByRole('group', { name: 'Zoom', exact: true }), button('Arrange')]],
	['project-page-4-menu', '/projects/shop', canvas(dots, 1200), main, 1100, [item('View logs')]],
	['project-page-5-window', '/projects/shop', canvas(async (p) => (await dots(p), await item('View logs')(p).click(), await p.getByRole('dialog').getByRole('button', { name: 'Start live output' }).waitFor())), dialog, 560, [(p) => p.getByRole('dialog').getByRole('link', { name: 'Open full page' })]],
	['project-page-6-create', '/projects/shop', canvas(press('Create')), main, 900, [button('Create'), button('Application')]],
	['project-page-7-tabs', '/services/shop/web', null, main, 620, [(p) => p.getByRole('navigation', { name: 'Service sections' })]],
	['project-page-8-filter', '/services/shop/web', (p) => p.getByLabel('Filter settings').fill('port'), (p) => [p.getByLabel('Filter settings'), ...panel('Public port')(p)], undefined, [(p) => p.getByLabel('Filter settings')]],
	['project-page-9-grid', '/projects/shop/grid', null, main, 900, [tab('Grid'), (p) => p.getByRole('searchbox', { name: 'Search services' })]],
	['project-page-10-previews', '/projects/shop/previews', null, main, 640, [tab('Previews')]],
];
