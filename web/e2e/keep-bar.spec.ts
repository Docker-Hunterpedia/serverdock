import type { Page } from '@playwright/test';
// @ts-expect-error the demo's answers are plain JavaScript
import { SERVER_READS } from '../scripts/demo-server.mjs';
import { expect, signIn, test } from './fixtures';
import { mockHost } from './seed';

// The bar of a change that waits to be kept (web/src/lib/host/KeepBar.svelte), shown here by the firewall page. A test
// server has no root helper, so host.* is answered here.
test.use({ storageState: { cookies: [], origins: [] } });

type Answer = (body: Record<string, unknown>) => unknown;
type Sent = { name: string; body: Record<string, unknown> }[];
const DONE = { id: 41, job: 'firewall_set', state: 'succeeded', outcome: 'succeeded' };

const port = (num: number, owner: string, name: string, reach: string, more = {}) => ({ proto: 'tcp', port: num, owner, name, reach, ...more });
const fw = (over: Record<string, unknown> = {}) => ({
	state: 'off', on: false, ssh: 'everybody', addresses: [], keep: [], ssh_ports: [22], address: '198.51.100.7', warnings: [], docker: [],
	ports: [port(22, 'ssh', 'SSH', 'open'), port(443, 'serverdock', 'ServerDock', 'open'), port(6379, 'other', 'redis-server', 'open')],
	...over
});
const waiting = (over: Record<string, unknown> = {}) => fw({ state: 'waiting', on: false, change_id: 'c'.repeat(32), seconds_left: 55, can_keep: true, ...over });

async function fake(page: Page, over: Record<string, Answer>): Promise<Sent> {
	const sent: Sent = [];
	const answers: Record<string, Answer> = { ...SERVER_READS, 'host.jobs_status': () => ({ state: 'on', can_enable: false, job: DONE }), ...over };
	await mockHost(page, { hostname: 'vps-1', os_name: 'Ubuntu 24.04', uptime_seconds: 9 * 86_400, time_zone: 'Europe/Berlin', sampled_at: new Date().toISOString() });
	await page.route(/\/api\/v1\/actions\/(host\.|terminal\.list)/, (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		const body = route.request().postDataJSON() ?? {};
		sent.push({ name, body });
		const data = answers[name]?.(body) as { refuse?: [number, string, string] } | undefined;
		if (!data) return route.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ error: { code: 'not_found', message: `no answer for ${name}` } }) });
		if (data.refuse) return route.fulfill({ status: data.refuse[0], contentType: 'application/json', body: JSON.stringify({ error: { code: data.refuse[1], message: data.refuse[2] } }) });
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data }) });
	});
	return sent;
}
test.describe('The Keep bar', () => {
	test('it says what to check, a refused Keep stays said, no answer is said, and after the time Keep is inactive', async ({ page, server, admin, allow5xx }) => {
		allow5xx();
		let gone = false;
		await fake(page, { 'host.firewall': () => (gone ? { refuse: [500, 'internal', 'down'] } : waiting({ seconds_left: 12 })), 'host.firewall_keep': () => ({ refuse: [409, 'conflict', 'Another session made this change.'] }) });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('open a new terminal window');
		await expect(bar).toContainText(/It goes back by itself in 0:\d\d/);
		await bar.getByRole('button', { name: 'Keep' }).click();
		await expect(page.getByText('Not kept: Another session made this change.')).toBeVisible();
		gone = true;
		await expect(bar).toContainText('ServerDock is not answering.', { timeout: 9000 });
		// A later read does not wipe what Keep said.
		await expect(page.getByText('Not kept: Another session made this change.')).toBeVisible();
		await expect(bar).toContainText('The time is over. Waiting for the server to say what happened.', { timeout: 15_000 });
		await expect(bar.getByRole('button', { name: 'Keep' })).toHaveAttribute('aria-disabled', 'true');
	});

	test('a read that never answers is given up, and when the bar goes the focus is on the heading', async ({ page, server, admin }) => {
		let state: Record<string, unknown> = waiting({ can_keep: false });
		let hang = false;
		await fake(page, { 'host.firewall': () => state, 'host.firewall_back': () => ((state = fw()), { done: true }) });
		await page.route(/host\.firewall$/, (route) => (hang ? undefined : route.fallback()));
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('Another session made this change.');
		hang = true;
		await expect(bar).toContainText('ServerDock is not answering.', { timeout: 20_000 });
		hang = false;
		await bar.getByRole('button', { name: 'Go back' }).click();
		await expect(bar).toHaveCount(0);
		await expect(page.locator('#fw-title')).toBeFocused();
	});
});
