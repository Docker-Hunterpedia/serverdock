import { panel, win, button } from './_helpers.mjs';

const SETTINGS = '/services/shop/web/settings?part=resources';
const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
// The status bar stays at the bottom of the window and would lie over a long page.
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });

const QUEUE = { name: 'queue', command: ['/bin/sh', '-c', 'npm run queue'], replicas: 1, memory_mb: 256, health: { kind: 'running', timeout_s: 60, passes: 3 } };
const RUN = [['web', 1], ['web', 2], ['queue', 1]];
const SHAPE = { replicas: 2, processes: [QUEUE], instances: RUN.map(([process, number]) => ({ name: `${process}.${number}`, process, number, state: 'running', ...(process === 'web' ? { visitors: 'yes' } : {}) })) };

// The app with two copies and a worker: the demo's own have one container each. For these pictures only.
const several = (then, more = {}) => async (p) => {
	await p.route('**/api/v1/actions/services.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		if (body.data?.service === 'shop/web') Object.assign(body.data, SHAPE, more);
		await r.fulfill({ response: res, json: body });
	});
	await p.route('**/api/v1/actions/services.runtime', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		body.data.containers = RUN.map(([process, n]) => ({ name: `sd-shop-web${process === 'web' ? '' : `-${process}`}-d18-a${n}`, instance: `${process}.${n}`, role: 'live', state: 'running', started_at: new Date(Date.parse(body.data.sampled_at) - 41 * 60000).toISOString(), restart_count: 0 }));
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.waitForLoadState('networkidle');
	await then?.(p);
};
const copies = (p) => p.getByLabel('Copies of the app (web)');
const fill = async (p) => {
	await noBar(p);
	await copies(p).fill('2');
	await p.getByRole('button', { name: 'Add a worker' }).click();
	const w = p.getByRole('group', { name: /^Worker 1/ });
	await w.getByLabel('Name', { exact: true }).fill('queue');
	await w.getByLabel('Command', { exact: true }).fill('npm run queue');
	await w.getByLabel('Memory limit (MB)').fill('256');
	// The page is taller than the window the pictures are taken in.
	await p.getByRole('button', { name: 'Save copies and workers' }).scrollIntoViewIfNeeded();
};
// The save is answered here, so the demo keeps one copy.
const worker = (p) => p.getByRole('group', { name: /^Worker 1/ });
// The whole form of the worker, with its name in the frame.
const workerBox = (p) => [worker(p), worker(p).locator('legend')];
const saved = async (p) => {
	await p.route('**/api/v1/actions/services.set_processes', async (r) => {
		const res = await r.fetch({ url: r.request().url().replace('set_processes', 'get'), postData: JSON.stringify({ service: 'shop/web' }) });
		const body = await res.json();
		await r.fulfill(json({ service: { ...body.data, replicas: 2, processes: [QUEUE] } }));
	});
	await fill(p);
	await p.getByRole('button', { name: 'Save copies and workers' }).click();
	await p.getByRole('button', { name: 'Redeploy now' }).waitFor();
};

export default [
	['workers-and-copies-1-open', '/projects/shop/grid', null, win, 900, [(p) => p.locator('main [data-service="web"]').first()]],
	['workers-and-copies-2-part', '/services/shop/web', null, win, 720, [(p) => p.getByRole('link', { name: 'Resources and copies' })]],
	['workers-and-copies-3-copies', SETTINGS, noBar, panel('Copies and workers'), undefined, [copies, button('Add a worker')]],
	['workers-and-copies-4-worker', SETTINGS, fill, workerBox, undefined, [(p) => p.getByRole('group', { name: /^Worker 1/ }).getByLabel('Name', { exact: true }), (p) => p.getByRole('group', { name: /^Worker 1/ }).getByLabel('Command', { exact: true })]],
	['workers-and-copies-5-save', SETTINGS, fill, (p) => [...workerBox(p), p.getByRole('button', { name: 'Save copies and workers' })], undefined, [button('Save copies and workers')]],
	['workers-and-copies-6-redeploy', SETTINGS, saved, panel('Copies and workers'), 390, [button('Redeploy now')]],
	['workers-and-copies-7-containers', '/services/shop/web', several(), panel('Containers'), undefined, [(p) => p.getByTestId('running-count')]],
	['workers-and-copies-8-logs', '/services/shop/web/logs', several(), (p) => [p.locator('main')], 455, [(p) => p.getByLabel('Container to read')]],
	['workers-and-copies-9-remove', SETTINGS, several(async (p) => { await noBar(p); await p.getByRole('button', { name: /Remove worker/ }).scrollIntoViewIfNeeded(); }), workerBox, undefined, [button(/Remove worker/)]],
];
