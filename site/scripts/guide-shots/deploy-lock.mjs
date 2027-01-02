import { main, win, dialog, press, inDialog, link } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const more = (p) => p.getByRole('button', { name: 'More for shop/web' });
const open = async (p) => {
	await more(p).click();
};
const ask = async (p) => {
	await open(p);
	await p.getByRole('button', { name: 'Lock deploys…' }).first().click();
	await p.getByLabel('Reason').fill('No deploys before the fair');
};

// shop/web locked, with a push that was refused, for one picture: the demo's own service stays as it is.
const locked = (then) => async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, {
			lock: { at: '2026-12-23T09:00:00Z', by: 'anna', by_admin: true, reason: 'No deploys before the fair' },
			refused_push: { at: '2026-12-25T15:00:00Z', commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0', reason: 'locked' }
		});
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByTestId('locked').waitFor();
	await then?.(p);
};

export default [
	['deploy-lock-1-open', '/projects', null, win, 975, [menu, shop]],
	['deploy-lock-2-menu', '/services/shop/web', open, main, 420, [more, (p) => p.getByRole('button', { name: 'Lock deploys…' }).first()]],
	['deploy-lock-3-dialog', '/services/shop/web', ask, dialog, undefined, [(p) => p.getByLabel('Reason'), inDialog('Lock deploys')]],
	['deploy-lock-4-locked', '/services/shop/web', locked(), main, 420, [(p) => p.getByTestId('locked'), (p) => p.getByRole('button', { name: 'Deploy', exact: true })]],
	['deploy-lock-5-push', '/services/shop/web', locked(), main, 560, [(p) => p.getByTestId('refused-push')]],
	['deploy-lock-6-list', '/services', null, (p) => [p.locator('details[data-project="blog"]')], undefined, [(p) => p.getByTestId('svc-locked').filter({ visible: true })]],
	['deploy-lock-general', '/services/shop/web?section=deploy', async (p) => p.getByTestId('lock-setting').scrollIntoViewIfNeeded(), (p) => [p.getByLabel('Versions kept for rollback'), p.getByTestId('lock-setting')], undefined, [(p) => p.getByRole('button', { name: 'Lock deploys…' }).filter({ visible: true }).first()]],
	['deploy-lock-view', '/projects', null, main, 640, [link('List')]],
	['deploy-lock-7-lift', '/services/shop/web', locked(press(/^Lift the lock$/)), dialog, undefined, [inDialog('Lift the lock')]]
];
