import { main, win, panel, button } from './_helpers.mjs';

const menu = (p) => p.getByRole('link', { name: 'Projects', exact: true }).first();
const shop = (p) => p.locator('[data-project="shop"]');
const logsTab = (p) => p.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Logs' });
const label = (name) => (p) => p.getByLabel(name, { exact: true });

// The output of the app, as it comes: the demo has no live output of its own.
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

// The output of the app, as it comes: the demo has no live output of its own.
const live = async (p) => {
	await p.routeWebSocket(/\/logs/, (ws) => {
		const lines = ['GET /healthz 200 1ms', 'GET / 200 14ms', 'GET /products 200 22ms', 'POST /cart 201 31ms', 'cache hit products:list', 'GET /products/42 200 18ms'];
		ws.send(lines.map((l, i) => `2026-12-26T10:59:5${i}.000Z ${l}`).join('\n') + '\n');
	});
	await p.reload();
	await p.getByRole('button', { name: 'Start live output' }).click();
	await p.getByText('GET /products/42').waitFor();
};

// What a search for a text finds: the demo answers only a search by time.
const search = async (p) => {
	await p.route('**/api/v1/actions/logs.search', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'not_audited', data: { truncated: false, services: [{ service: 'shop/web', searched: 6 }], matches: ['POST /import 202 8ms', 'import: 40000 rows read', 'warning: import holds 231 MB', 'import: 90000 rows read'].map((line) => ({ service: 'shop/web', line })) } }) }));
	await p.getByLabel('Look for').fill('import');
};
const searchButton = (p) => p.getByRole('button', { name: 'Search', exact: true });
const times = async (p) => {
	// The page says what the time is on the clock of the person: the same in every picture.
	await (await p.context().newCDPSession(p)).send('Emulation.setTimezoneOverride', { timezoneId: 'Europe/Berlin' });
	await p.getByLabel('From (UTC)').fill('2026-12-26T09:57:00');
	await p.getByLabel('To (UTC)').fill('2026-12-26T10:02:09');
};

// The app that exited, as one that ran out of memory: the demo has none.
const outOfMemory = async (p) => {
	// Wide enough that the line about the memory does not break around its link.
	await p.setViewportSize({ width: 1400, height: 2600 });
	await p.route('**/api/v1/actions/services.list', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		const admin = body.data.services.find((s) => s.service === 'internal/admin');
		admin.oom = { live: true, deploy: 6, at: '2026-12-26T10:02:00Z', logs_from: '2026-12-26T09:57:00Z', logs_until: '2026-12-26T10:02:10Z' };
		await r.fulfill({ response: res, json: body });
	});
	await p.reload();
	await p.getByRole('link', { name: 'See the output before it' }).waitFor();
};
const attention = panel('Needs attention');

export default [
	['app-logs-1-open', '/projects', null, win, 975, [menu, shop]],
	['app-logs-2-service', '/projects/shop', canvas, main, 900, [(p) => p.locator('[data-service="web"]')]],
	['app-logs-3-tab', '/services/shop/web', null, main, 420, [logsTab]],
	['app-logs-4-start', '/services/shop/web/logs', null, panel('Live output'), undefined, [button('Start live output')]],
	['app-logs-5-live', '/services/shop/web/logs', live, panel('Live output'), undefined, [button('Stop live output'), (p) => p.getByTestId('live-output')]],
	['app-logs-6-search', '/services/shop/web/logs', search, panel('Read or search output'), undefined, [label('Look for'), searchButton]],
	['app-logs-7-found', '/services/shop/web/logs', async (p) => (await search(p), await searchButton(p).click(), await p.getByText('90000 rows').first().waitFor()), panel('Read or search output'), undefined, [(p) => p.getByTestId('search-status')]],
	['app-logs-8-time', '/services/shop/web/logs', times, panel('Read or search output'), undefined, [label('From (UTC)'), label('To (UTC)'), button('Read')]],
	['app-logs-9-by-time', '/services/shop/web/logs?since=2026-12-26T09:57:00Z&until=2026-12-26T10:02:10Z#search', (p) => p.getByText('Read 6 lines').waitFor(), panel('Read or search output'), undefined, [(p) => p.getByTestId('search-status')]],
	['app-logs-10-crash', '/', null, attention, undefined, [(p) => p.getByRole('link', { name: /Open its output/ })]],
	['app-logs-11-memory', '/', outOfMemory, attention, undefined, [(p) => p.getByRole('link', { name: /See the output before it/ })]],
	['app-logs-12-failed', '/services/monitoring/grafana/deploys/3', null, main, 560, [(p) => p.getByRole('link', { name: 'Go to its last output' })]],
];
