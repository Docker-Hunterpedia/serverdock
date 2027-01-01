import { panel, dialog, win, main, button, inDialog } from './_helpers.mjs';

// The demo has no adoption: these answers are for one picture each. Nothing reaches the demo.
const data = (d) => (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: d }) });
const answers = (routes, then) => async (p) => {
	for (const [name, d] of Object.entries(routes)) await p.route(`**/api/v1/actions/${name}`, data(d));
	await p.reload({ waitUntil: 'networkidle' });
	await then?.(p);
};

const id = 'a'.repeat(64);
const UNREACHED = 'Published ports are not carried over: nobody outside reaches the new app until you add a domain or a public port.';
const plan = {
	project: 'analytics', source: 'analytics', ready: true, digest: 'd'.repeat(64),
	services: [{
		adopted: true, changed_files: 0, container: 'analytics', container_id: id, image: 'example/analytics:2', name: 'app', running: true,
		commands: [{ field: 'command', args: ['serve', '--port=8000', '--token=(not shown)'], hidden: [{ arg: 2, part: 0, name: '--token' }] }],
		variables: [{ name: 'DATABASE_URL', state: 'secret' }],
		ports: [{ container_port: 8000, protocol: 'tcp', host_port: 8000, web_address: true, ports_card: true }],
		mounts: [{ source: 'analytics_data', target: '/var/lib/analytics', kind: 'volume', new_volume: 'data', bytes: 240_000_000 }],
		confirm: [{ key: 'read_only', text: 'The new container will not have this protection: a read-only root' }]
	}],
	not_carried: [UNREACHED, 'The old containers, volumes, folders, images and networks stay as they are. Nothing is deleted.', 'Files changed inside a container, outside its volumes and folders, are not copied.'],
	downtime: { limit_min: 30, copy_bytes: 240_000_000, text: `The app is down from the first stop until the new one runs, at most 30 minutes; after that it goes back by itself. Data of known size to copy: at least 229 MB. ${UNREACHED}` },
	by_hand: ['docker update --restart=always analytics', 'docker start analytics']
};
const adoption = (state, stage) => ({
	id: 1, project: 'analytics', source: 'analytics', state, stage, working: state === 'copying', limit_min: 30, created_at: '2026-12-26T10:50:00Z', stopped_at: '2026-12-26T10:51:00Z',
	finished_at: state === 'adopted' ? '2026-12-26T10:56:00Z' : undefined,
	services: [{ container: 'analytics', service: 'analytics/app', deployed: state === 'adopted', was_running: true }],
	actions: state === 'adopted' ? ['go_back', 'close'] : ['go_back']
});
const list = (...a) => ({ 'adopt.list': { adoptions: a } });

// Room for the ring between a window's buttons and the line under them.
const room = (p) => p.getByText('The button works once the name above matches exactly.').evaluate((e) => (e.style.marginTop = '0.75rem'));
const tick = (p) => p.getByRole('checkbox', { name: /Compose project analytics/ });
const check = async (p) => {
	await tick(p).check();
	await p.getByRole('button', { name: 'Check what would happen' }).click();
	await p.getByRole('heading', { name: 'What adopting analytics would do' }).waitFor();
};
const answer = async (p) => {
	await check(p);
	await p.getByLabel('Variable for the hidden text after --token in argument 3').fill('API_TOKEN');
	await p.getByRole('checkbox', { name: /What the command of analytics still shows/ }).check();
	await p.getByRole('checkbox', { name: /a read-only root/ }).check();
};
const planned = (then) => answers({ ...list(), 'adopt.plan': plan }, then);
const service = (p) => [p.locator('section.svc').first()];
const goBack = async (p) => {
	await p.getByRole('button', { name: 'Go back to the old app…' }).click();
	await p.getByRole('dialog').getByRole('textbox').fill('analytics');
	await room(p);
};

export default [
	['adopting-1-docker', '/docker/containers', null, win, 620, [(p) => p.getByRole('link', { name: 'Docker', exact: true }).first(), (p) => p.getByRole('link', { name: 'Adopt running containers' })]],
	['adopting-2-choose', '/adopt', answers(list(), (p) => tick(p).check()), panel('What runs here'), undefined, [tick, (p) => p.getByLabel(/Longest time the app may be down/), button('Check what would happen')]],
	['adopting-3-plan', '/adopt', planned(check), (p) => [p.getByRole('heading', { name: 'What adopting analytics would do' }).locator('xpath=ancestor::section[1]')], 520, [(p) => p.getByText(/The app is down from the first stop/).first()]],
	['adopting-4-copied', '/adopt', planned(check), service, 520, [(p) => p.getByRole('heading', { name: 'Data that is copied' }).locator('xpath=following-sibling::ul[1]')]],
	['adopting-5-answers', '/adopt', planned(answer), (p) => [p.locator('section.svc fieldset').first(), p.getByRole('checkbox', { name: /a read-only root/ }).locator('xpath=ancestor::label[1]')], undefined, [(p) => p.getByLabel('Variable for the hidden text after --token in argument 3'), (p) => p.getByRole('checkbox', { name: /What the command of analytics still shows/ }), (p) => p.getByRole('checkbox', { name: /a read-only root/ })]],
	['adopting-6-adopt', '/adopt', planned(answer), (p) => [p.getByRole('heading', { name: 'What stays behind' }), p.getByRole('button', { name: 'Adopt analytics…' })], undefined, [button('Adopt analytics…')]],
	['adopting-7-confirm', '/adopt', planned(async (p) => {
		await answer(p);
		await p.getByRole('button', { name: 'Adopt analytics…' }).click();
		await p.getByRole('dialog').getByRole('textbox').fill('analytics');
		await room(p);
	}), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox'), inDialog('Stop the old app and adopt')]],
	['adopting-8-progress', '/adopt/analytics', answers(list(adoption('copying', 'Copying the data: 0 of 1 done'))), main, 620, [(p) => p.getByTestId('stage')]],
	['adopting-9-done', '/adopt/analytics', answers(list(adoption('adopted', 'The new app runs; the old containers are stopped and kept'))), main, 620, [button('Go back to the old app…'), button('Finish…')]],
	['adopting-go-back', '/adopt/analytics', answers(list(adoption('adopted', 'The new app runs; the old containers are stopped and kept')), goBack), dialog, undefined, [inDialog('Go back')]],
	['adopting-finish', '/adopt/analytics', answers(list(adoption('adopted', 'The new app runs; the old containers are stopped and kept')), async (p) => {
		await p.getByRole('button', { name: 'Finish…' }).click();
		await p.getByRole('dialog').getByRole('textbox').fill('analytics');
		await room(p);
	}), dialog, undefined, [inDialog('Finish')]]
];
