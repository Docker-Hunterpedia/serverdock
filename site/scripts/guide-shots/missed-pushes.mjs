import { main, win, panel, dialog, button, inDialog, press } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const subTab = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const banner = (id) => (p) => p.getByTestId(id);

const git = { repo_url: 'https://git.example.com/example/shop.git', branch: 'main', dockerfile: 'Dockerfile', method: 'dockerfile', kind: 'git', auto_deploy: true };
const check = (over) => ({ checked_at: '2026-12-26T10:02:00Z', host: 'git.example.com', branch: 'main', running: 'f0e1d2c3b4a5968778695a4b3c2d1e0f12345678', ...over });
const NEWER = check({ commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0' });
const UNSURE = check({ commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0', identity: 'hidden_id' });
const OTHER = check({ warning: 'other', warning_at: '2026-12-26T10:02:00Z' });
const NO_ANSWER = check({ problem: 'no_answer' });

const LABEL = 'Caught up after a restart: no delivery was received';
const CAUGHT = { number: 5, source: 'git', status: 'succeeded', stage: 'done', ref: 'main', commit: 'a1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0', trigger: 'webhook', triggered_by: 'webhook', caught_up: true, deploy: 18, created_at: '2026-12-26T10:02:00Z', started_at: '2026-12-26T10:02:00Z', finished_at: '2026-12-26T10:05:00Z' };

// A push missed while ServerDock was down: the demo has none, and its apps run from an image. Each answer is changed
// for one picture.
const answers = (routes, ready, then) => async (p) => {
	for (const [name, change] of Object.entries(routes)) {
		await p.route(`**/api/v1/actions/${name}`, async (r) => {
			const res = await r.fetch();
			const body = await res.json();
			change(body.data);
			await r.fulfill({ response: res, json: body });
		});
	}
	await p.reload({ waitUntil: 'networkidle' });
	await ready(p).first().waitFor();
	await then?.(p);
};
const app = (push_check, testid, then) => answers({ 'services.get': (d) => Object.assign(d, { git, push_check }) }, banner(testid), then);

const wide = (then) => async (p) => {
	await p.setViewportSize({ width: 1400, height: 2600 });
	await then(p);
};
const notice = wide(answers({ 'system.maintenance': (d) => d.attention.push({ code: 'missed_pushes', severity: 'info', link: '/services', dismiss_key: 'missed_pushes:2026-12-26T10:00:00Z', text: '1 app has a newer commit that was not built here. 1 app could not be checked for newer commits.' }) }, (p) => p.getByText('could not be checked for newer commits')));
// The list reads its services when it opens.
const list = wide(answers({ 'services.list': (d) => { d.services.find((s) => s.service === 'shop/web').push_check = NEWER; d.services.find((s) => s.service === 'shop/api').push_check = NO_ANSWER; } }, banner('svc-push-check')));

export default [
	['missed-pushes-1-notice', '/', notice, win, 760, [menu, (p) => p.getByRole('link', { name: 'Open Services' }), (p) => p.getByRole('button', { name: /Dismiss: 1 app/ })]],
	['missed-pushes-2-list', '/services', list, (p) => [p.getByRole('button', { name: 'Actions for shop/web' }).locator('xpath=ancestor::*[self::section or self::details or self::article][1]')], undefined, [(p) => p.getByTestId('svc-push-check').filter({ visible: true }).first()]],
	['missed-pushes-3-line', '/services/shop/web', app(NEWER, 'newer-commit'), main, 420, [(p) => p.getByRole('button', { name: 'Deploy the newer commit' })]],
	['missed-pushes-4-confirm', '/services/shop/web', app(NEWER, 'newer-commit', press('Deploy the newer commit')), dialog, undefined, [inDialog('Build and deploy')]],
	['missed-pushes-5-unsure', '/services/shop/web', app(UNSURE, 'newer-commit'), main, 480, [banner('newer-commit')]],
	['missed-pushes-6-warning', '/services/shop/web', app(OTHER, 'repo-warning'), main, 400, [banner('repo-warning')]],
	['missed-pushes-7-not-asked', '/services/shop/web', app(NO_ANSWER, 'push-check-failed'), main, 400, [banner('push-check-failed')]],
	['missed-pushes-8-source', '/services/shop/web/builds', answers({ 'services.get': (d) => Object.assign(d, { git }) }, banner('git-repo')), (p) => [p.getByRole('navigation', { name: 'Service sections' }), ...panel('Source')(p)], undefined, [(p) => p.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }), subTab('Builds'), button('Edit source')]],
	['missed-pushes-9-caught-up', '/services/shop/web/builds', answers({ 'services.get': (d) => Object.assign(d, { git }), 'builds.list': (d) => d.builds.push(CAUGHT) }, (p) => p.getByText(LABEL)), (p) => [p.getByRole('navigation', { name: 'Service sections' }), ...panel('Builds')(p)], undefined, [(p) => p.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }), subTab('Builds'), (p) => p.getByText(LABEL).filter({ visible: true }).first()]],
];
