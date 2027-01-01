import { panel, win } from './_helpers.mjs';

// web1 with what a checked server reports, and with IPv6 in one of its states: the demo's own has not been checked.
// For these pictures only.
const web1 = (ipv6) => async (p) => {
	await p.route('**/api/v1/actions/servers.get', async (r) => {
		const res = await r.fetch();
		const body = await res.json();
		Object.assign(body.data, { hub_version: '0.3.0', arch: 'amd64', app_subnet: '10.91.0.0/20', proxy_state: 'saved', clock_offset_s: 0.2, instance_id: '4f9c2b7a1d3e5f60', enrolled_at: '2026-12-20T21:03:12Z', caps: ['identity/1', 'image/1'], app_ipv6: ipv6 });
		await r.fulfill({ response: res, json: body });
	});
	await p.route('**/api/v1/actions/host.tunnel', (r) => r.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data: {} }) }));
	await p.reload();
	await p.getByText('IPv6 for apps').waitFor();
};
const line = (p) => p.locator('dt:text-is("IPv6 for apps") + dd');
// With the whole row above and below, so that nothing is cut in half.
const row = (p) => [p.locator('dt:text-is("Can do")'), line(p), p.locator('dt:text-is("Projects") + dd')];

export default [
	['ipv6-for-apps-1-open', '/servers', null, win, 620, [(p) => p.getByRole('link', { name: 'Servers', exact: true }).first(), (p) => p.locator('main').getByRole('link', { name: /web1/ }).first()]],
	['ipv6-for-apps-2-status', '/servers/web1', web1(), panel('Status'), undefined, [line]],
	['ipv6-for-apps-3-on', '/servers/web1', web1({ on: true }), row, undefined, [line]],
	['ipv6-for-apps-4-refused', '/servers/web1', web1({ on: false, reason: 'This server has no IPv6 default route.' }), row, undefined, [line]],
];
