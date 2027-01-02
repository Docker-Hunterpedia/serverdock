import { main, win, panel, dialog, button, inDialog, press } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const action = (name) => (p) => p.getByRole('button', { name, exact: true }).first();
const banner = (id) => (p) => p.getByTestId(id);
// The canvas with the cards in two rows, so that their words can be read; the demo has no saved places.
const canvas = async (p) => {
	await p.route('**/api/v1/actions/projects.links', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.positions = [['web', 0, 0], ['api', 380, 0], ['worker', 0, 260], ['db', 380, 260]].map(([service, x, y]) => ({ service, x, y }));
		await r.fulfill({ response: res, json: body });
	});
	await p.setViewportSize({ width: 1100, height: 900 });
	await p.reload();
	await p.locator('[data-service="web"]').waitFor();
	await p.getByRole('button', { name: 'Fit to screen' }).click();
	await p.waitForTimeout(600);
};

// shop/web in a given state, for one picture: the demo's own service stays as it is.
const state = (over, wait, then) => async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, over);
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByTestId(wait).waitFor();
	await then?.(p);
};
const at = '2026-12-26T10:58:00Z';
const STOPPING = { state: 'stopping', stop: { at, by_admin: true, progress: { elapsed_s: 4, longest_s: 30, over: false } } };
const STOPPED = { state: 'stopped', stop: { at, by_admin: true } };
const STOP_FAILED = { state: 'stop_failed', stop: { at, by_admin: true, reason: 'Docker did not answer' } };
const START_FAILED = { state: 'start_failed', stop: { reason: 'the health check did not pass' } };

// Redeploy is one of the things behind the "⋯" button.
const redeploy = async (p) => {
	await p.getByRole('button', { name: 'More for shop/web' }).click();
	await p.getByRole('button', { name: /^Redeploy/ }).or(p.getByRole('menuitem', { name: /^Redeploy/ })).first().click();
};

export default [
	['stop-and-start-1-open', '/projects', null, win, 975, [menu, shop]],
	['stop-and-start-2-service', '/projects/shop', canvas, main, 900, [(p) => p.locator('[data-service="web"]')]],
	['stop-and-start-3-stop', '/services/shop/web', null, main, 300, [action('Stop')]],
	['stop-and-start-4-dialog', '/services/shop/web', press(/^Stop$/), dialog, undefined, [inDialog('Stop')]],
	['stop-and-start-5-stopping', '/services/shop/web', state(STOPPING, 'stopping'), main, 300, [banner('stopped')]],
	['stop-and-start-6-stopped', '/services/shop/web', state(STOPPED, 'stopped'), main, 300, [banner('stopped'), action('Start')]],
	['stop-and-start-7-redeploy', '/services/shop/web', state(STOPPED, 'stopped', redeploy), dialog, undefined, [(p) => p.getByRole('dialog').getByText('It is stopped: this also starts it.')]],
	['stop-and-start-8-stop-failed', '/services/shop/web', state(STOP_FAILED, 'stopped'), main, 300, [banner('stopped'), action('Retry stop')]],
	['stop-and-start-9-start-failed', '/services/shop/web', state(START_FAILED, 'start-failed'), main, 300, [banner('start-failed')]],
	// The card is at the bottom of a long page: the window is made tall enough to hold it.
	['stop-and-start-10-danger', '/services/shop/web', (p) => p.setViewportSize({ width: 1100, height: 9500 }), (p) => [p.getByRole('region', { name: 'Danger zone' })], undefined, [action('Stop service')]],
	['stop-and-start-11-list', '/projects', null, main, 975, [(p) => p.getByRole('link', { name: 'List' })]],
	['stop-and-start-12-row', '/services', null, (p) => [p.getByRole('button', { name: 'Stop shop/web' }).locator('xpath=ancestor::*[self::section or self::details or self::article][1]')], undefined, [(p) => p.getByRole('button', { name: 'Stop shop/web' })]],
];
