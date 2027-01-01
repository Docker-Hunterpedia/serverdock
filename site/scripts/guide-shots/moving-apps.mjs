import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

// The demo cannot plan or move anything, so every request of a move is answered here, with example data.
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const FORM = '/services/shop/worker/move';

const stays = ['deploy history, builds, logs, metrics, old backups and kept volumes', 'audit entries, alert routing, API tokens limited to this app, automatic update rules and the log access of AI clients to this project'];
const plan = {
	service: 'shop/worker', from: 'this server', to: 'web1', project: 'shop-2', plan: 'example', ready: true, can_copy: true, can_keep_name: false,
	blocks: [], covered_names: [], domains: [], variables: 3, secrets: 1, files: 0,
	image: 'web1 pulls ghcr.io/example/shop-worker@sha256:EXAMPLE',
	volumes: ['uploads'], volume_bytes: { uploads: 1288490188 }, free_bytes: 104152956928,
	stays,
	outage: 'The app is down while its data goes from this server to web1. We don’t know how long that takes. If the copy is not done after 30 minutes, ServerDock gives up and starts the app on this server again, once this server is connected.',
	ticks: [{ key: 'siblings', text: 'DATABASE_URL names db, which stays. They will not reach each other across servers.' }],
};
const at = '2026-12-26T10:50:00Z';
const move = {
	id: 1, mode: 'move', created_at: at, from: 'shop/worker', from_was: 'shop/worker', from_server: 'local', to: 'shop-2/worker', to_was: 'shop-2/worker', to_server: 'web1', max_down_min: 30,
};
const running = { ...move, state: 'running', stopped_at: '2026-12-26T10:51:00Z', step: 'Copying the volume uploads', deploy: 1 };
const switched = { ...move, state: 'switched', stopped_at: '2026-12-26T10:51:00Z', up_at: '2026-12-26T10:58:00Z', bytes: 1288490188, deploy: 1 };
const list = [
	{ ...switched, live: 'to' },
	{ id: 2, mode: 'copy', state: 'failed', created_at: '2026-12-25T09:00:00Z', from: 'blog/site', from_was: 'blog/site', from_server: 'local', to: '', to_was: 'blog-2/site', to_server: 'web1', reason: 'the new app did not become healthy' },
];
const back = {
	ready: true, move: 1, plan: 'example', service: 'shop/worker', from: 'web1', to: 'local', moved: 'shop-2/worker', blocks: [], covered_names: [], domains: [], ticks: [],
	notes: ['What was changed on web1 since 2026-12-26 10:58 UTC stays there and is not in the old app.'],
};

const answer = (p, action, data) => p.route(`**/api/v1/actions/${action}`, (r) => r.fulfill(json(data)));

// The form of a move; `to` fills it and reads the plan.
const form = (mode, showPlan) => async (p) => {
	await noBar(p);
	await answer(p, 'moves.plan', plan);
	await p.getByLabel('Server', { exact: true }).selectOption('web1');
	if (mode === 'copy') await p.getByLabel('Copy it there; this one keeps running').check();
	if (showPlan) {
		await p.getByRole('button', { name: 'Show the plan' }).click();
		await p.getByTestId('move-plan').waitFor();
	}
};
const confirm = async (p) => {
	await form('move', true)(p);
	await p.locator('[data-tick]').check();
	await p.getByRole('button', { name: 'Move the app…' }).click();
	await p.getByRole('dialog').getByRole('textbox').fill('shop/worker');
};
// A page of a move or of the list, read again with the answers of this picture.
const show = (answers, then) => async (p) => {
	await noBar(p);
	for (const [action, data] of Object.entries(answers)) await answer(p, action, data);
	await p.reload();
	await then?.(p);
};
const one = (data, then) => show({ 'moves.get': data, 'moves.back_plan': back }, async (p) => {
	await p.getByTestId('move-state').waitFor();
	await then?.(p);
});
const backPlan = async (p) => {
	await p.getByRole('button', { name: 'Show what going back would do' }).click();
	await p.getByRole('button', { name: 'Go back…' }).waitFor();
};
const backConfirm = async (p) => {
	await backPlan(p);
	await p.getByRole('button', { name: 'Go back…' }).click();
	await p.getByRole('dialog').getByRole('textbox').fill('shop/worker');
};

export default [
	['moving-apps-1-open', '/', null, win, 975, [link('Projects'), (p) => p.locator('[data-project="shop"]')]],
	['moving-apps-2-card', '/services/shop/worker', (p) => p.setViewportSize({ width: 1100, height: 9500 }), panel('Another server'), undefined, [(p) => p.getByRole('link', { name: 'Move to another server…' })]],
	['moving-apps-3-form', FORM, form('move', false), panel('Where to'), undefined, [(p) => p.getByLabel('Server', { exact: true }), button('Show the plan')]],
	['moving-apps-4-plan', FORM, form('move', true), panel('Plan: this server to web1')],
	['moving-apps-5-yes', FORM, form('move', true), panel('Plan: this server to web1'), undefined, [(p) => p.locator('[data-tick]'), button('Move the app…')]],
	['moving-apps-6-confirm', FORM, confirm, dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Move')]],
	['moving-apps-7-running', '/moves/1', one(running), main, 620, [button('Stop the move…')]],
	['moving-apps-8-moved', '/moves/1', one(switched), main, 620, [button('Show what going back would do')]],
	['moving-apps-9-list', '/moves', show({ 'moves.list': { moves: list } }, (p) => p.getByTestId('moves-list').waitFor()), win, 620, [link('Moves')]],
	['moving-apps-10-back', '/moves/1', one(switched, backPlan), panel('Go back'), undefined, [button('Go back…')]],
	['moving-apps-11-back-confirm', '/moves/1', one(switched, backConfirm), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Go back')]],
	['moving-apps-12-copy', FORM, form('copy', false), panel('Where to'), undefined, [(p) => p.getByLabel('Copy it there; this one keeps running'), (p) => p.getByRole('group', { name: 'Secret variables and files' }), button('Show the plan')]],
];
