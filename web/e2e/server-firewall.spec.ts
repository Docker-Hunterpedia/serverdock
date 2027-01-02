import type { Page } from '@playwright/test';
// @ts-expect-error the demo's answers are plain JavaScript
import { SERVER_READS } from '../scripts/demo-server.mjs';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockHost } from './seed';

// Plan 0050: the server's firewall. A test server has no root helper, so host.* is answered here.
test.use({ storageState: { cookies: [], origins: [] } });

type Answer = (body: Record<string, unknown>) => unknown;
type Sent = { name: string; body: Record<string, unknown> }[];
const DONE = { id: 41, job: 'firewall_set', state: 'succeeded', outcome: 'succeeded' };
const queued = () => ({ job: 41, status: 'queued' });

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
const bodies = (s: Sent, name: string) => s.filter((x) => x.name === name).map((x) => x.body);
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

test.describe('The firewall of the server', () => {
	test('it fits, axe finds nothing, and Turn on waits for Keep, which is sent again on a new connection', async ({ page, server, admin }) => {
		let state: Record<string, unknown> = fw();
		let tries = 0;
		const s = await fake(page, {
			'host.firewall': () => state,
			'host.firewall_set': () => {
				state = waiting();
				return queued();
			},
			'host.firewall_keep': () => {
				if (++tries < 2) return { refuse: [409, 'keep_retry', 'This connection is older than the new rules.'] };
				state = fw({ state: 'on', on: true });
				return { done: true };
			}
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		await expect(page.getByTestId('fw-ports')).toContainText('redis-server');
		await expect(page.getByRole('navigation', { name: 'This server pages' }).locator('[aria-current="page"]')).toHaveText('Firewall');
		await expect(page.locator('.server-head').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/firewall\/$/);
		await noScroll(page);
		await expectNoAxeViolations(page, 'the firewall, off');

		await page.getByRole('button', { name: 'Turn firewall on' }).click();
		const dlg = page.getByRole('dialog');
		await expect(dlg).toContainText('allow  22/tcp  from anywhere  (SSH)');
		await expect(dlg).toContainText('This closes tcp/6379');
		await expect(dlg).toContainText('within 60 seconds');
		await dlg.getByRole('button', { name: 'Turn firewall on' }).click();

		const keep = page.getByTestId('keep-bar').getByRole('button', { name: 'Keep' });
		await expect(keep).toBeFocused();
		await expect(page.getByTestId('keep-bar')).toContainText(/goes back by itself in 0:\d\d/);
		await noScroll(page);
		await expectNoAxeViolations(page, 'a change that waits');
		await keep.press('Enter');
		await expect(page.getByText('The change is kept.')).toBeVisible();
		await expect(page.getByTestId('fw-state')).toContainText('Only the ports listed below get in.');
		await expect(page.getByTestId('keep-bar')).toHaveCount(0);
		expect(bodies(s, 'host.firewall_keep')).toHaveLength(2);
		expect(bodies(s, 'host.firewall_set')).toEqual([{ on: true, ssh: 'everybody', addresses: [], keep: [] }]);
	});

	test('the bar that stays in view never hides what has the focus', async ({ page, server, admin }) => {
		await fake(page, { 'host.firewall': () => waiting() });
		await page.setViewportSize({ width: 1456, height: 660 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toHaveCSS('position', 'sticky');
		await page.locator('main').getByRole('button', { name: 'Save' }).focus();
		for (let i = 0; i < 12; i++) {
			await page.keyboard.press('Shift+Tab');
			await page.waitForTimeout(500);
			const hidden = await page.evaluate(() => {
				const e = document.activeElement!, k = document.querySelector('[data-testid="keep-bar"]')!;
				const a = e.getBoundingClientRect(), b = k.getBoundingClientRect();
				return !!e.closest('main') && !k.contains(e) && a.top < b.bottom && a.bottom > b.top ? e.outerHTML.slice(0, 80) : '';
			});
			expect(hidden, `step ${i}`).toBe('');
		}
		// A button of the bar is in view: focusing it does not move the page.
		await page.evaluate(() => window.scrollTo({ top: 300, behavior: 'instant' }));
		const at = await page.evaluate(() => scrollY);
		await bar.getByRole('button', { name: 'Go back' }).focus();
		await page.waitForTimeout(500);
		expect(await page.evaluate(() => scrollY)).toBe(at);
	});

	test('Go back, and another session is offered no Keep', async ({ page, server, admin }) => {
		let state: Record<string, unknown> = waiting({ can_keep: false });
		const s = await fake(page, {
			'host.firewall': () => state,
			'host.firewall_back': () => {
				state = fw();
				return { done: true };
			}
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('Another session made this change. Only it can keep it.');
		await expect(bar.getByRole('button', { name: 'Keep' })).toHaveCount(0);
		await bar.getByRole('button', { name: 'Go back' }).click();
		await expect(page.getByText('The old settings are back.')).toBeVisible();
		await expect(bar).toHaveCount(0);
		expect(bodies(s, 'host.firewall_back')).toEqual([{ id: 'c'.repeat(32) }]);
	});

	test('with another firewall on, no port is said to be reachable', async ({ page, server, admin }) => {
		await fake(page, { 'host.firewall': () => fw({ blocker: 'other', warnings: ['firewalld is on.'], ports: [port(6379, 'other', 'redis-server', 'open', { kept: true })] }) });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		await expect(page.getByTestId('fw-state')).toContainText('it decides what gets in');
		await expect(page.getByTestId('fw-ports')).toContainText('Unknown');
		await expect(page.getByTestId('fw-ports')).not.toContainText('Open ●');
		await page.getByRole('button', { name: 'Do not keep open port 6379' }).click();
		await expect(page.getByRole('dialog')).toContainText('stays reachable now');
	});

	test('SSH addresses need one address, and saving while off waits for no Keep', async ({ page, server, admin }) => {
		const s = await fake(page, { 'host.firewall': () => fw({ address: undefined }), 'host.firewall_set': queued });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const card = page.getByTestId('fw-ssh');
		await card.getByLabel('These addresses only').check();
		await expect(card).toContainText('ServerDock cannot see your address.');
		await card.getByRole('button', { name: 'Save' }).click();
		await expect(card.getByLabel('Addresses', { exact: true })).toHaveAttribute('aria-invalid', 'true');
		await expect(card.getByLabel('Addresses', { exact: true })).toBeFocused();
		await card.getByLabel('Addresses', { exact: true }).fill('203.0.113.4, 2001:db8::/64');
		await card.getByRole('button', { name: 'Save' }).click();
		const dlg = page.getByRole('dialog');
		await expect(dlg).not.toContainText('60 seconds');
		await dlg.getByRole('button', { name: 'Change SSH access' }).click();
		await expect(page.getByTestId('run-result')).toContainText('Saved.');
		await expect(page.getByTestId('keep-bar')).toHaveCount(0);
		expect(bodies(s, 'host.firewall_set')).toEqual([{ on: false, ssh: 'these', addresses: ['203.0.113.4', '2001:db8::/64'], keep: [] }]);
	});

	test('a change seen only after its minute says it went back, never "press Keep"', async ({ page, server, admin }) => {
		await fake(page, { 'host.firewall': () => fw(), 'host.firewall_set': queued });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		await page.getByRole('button', { name: 'Turn firewall on' }).click();
		await expect(page.getByRole('dialog')).toContainText('on vps-1?');
		await page.getByRole('dialog').getByRole('button', { name: 'Turn firewall on' }).click();
		await expect(page.getByText('The change was not kept. The old settings are back.')).toBeVisible();
		await expect(page.getByRole('dialog')).toHaveCount(0);
		await expect(page.getByTestId('keep-bar')).toHaveCount(0);
	});

	test('the Keep bar says it is only on this tab and does not cover a small screen', async ({ page, server, admin }) => {
		await fake(page, { 'host.firewall': () => waiting() });
		await signIn(page, server, admin);
		await page.setViewportSize({ width: 320, height: 256 });
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('Keep is only on this tab.');
		await expect(bar).toContainText('new rules are in place');
		await expect(bar).toHaveCSS('position', 'static');
		await noScroll(page);
	});

	test('the Keep bar appears also when another tab was open while the change was made', async ({ page, server, admin }) => {
		let state: Record<string, unknown> = fw();
		let job: Record<string, unknown> = DONE;
		await fake(page, {
			'host.firewall': () => state,
			'host.firewall_set': () => {
				job = { ...DONE, state: 'running' };
				return queued();
			},
			'host.jobs_status': () => ({ state: 'on', can_enable: false, job })
		});
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		await page.getByRole('button', { name: 'Turn firewall on' }).click();
		const dlg = page.getByRole('dialog');
		await dlg.getByRole('button', { name: 'Turn firewall on' }).click();
		await dlg.getByRole('button', { name: 'Close' }).click();
		const tabs = page.getByRole('navigation', { name: 'This server pages' });
		await tabs.getByRole('link', { name: 'Services' }).click();
		await tabs.getByRole('link', { name: 'Firewall' }).click();
		await expect(page.getByTestId('fw-state')).toContainText('Every open port');
		state = waiting();
		job = DONE;
		await expect(page.getByTestId('keep-bar').getByRole('button', { name: 'Keep' })).toBeVisible({ timeout: 15_000 });
	});

	test('turning off says that ufw stays off', async ({ page, server, admin }) => {
		await fake(page, { 'host.firewall': () => fw({ state: 'on', on: true, ufw_off: true }) });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		await page.getByRole('button', { name: 'Turn firewall off' }).click();
		await expect(page.getByRole('dialog')).toContainText('ufw is off too and stays off.');
	});

	test('ufw: what gets wider or is lost takes its own tick, and the states that are not fine say so', async ({ page, server, admin }) => {
		const ufw = { seen: 'a'.repeat(64), keep: [], addresses: [], closing: [], ports: [{ port: 'tcp/22', everybody: false, from: ['203.0.113.0/24'] }], lost: ['ufw limit 2000/tcp'], blocked: [], docker: false };
		let state: Record<string, unknown> = fw({ ufw });
		const s = await fake(page, { 'host.firewall': () => state, 'host.firewall_set': queued });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/servers/local/firewall`);
		const card = page.getByTestId('fw-ufw');
		// Audited once the page is there: a busy machine draws it after the load.
		await expect(card).toBeVisible();
		await noScroll(page);
		await expectNoAxeViolations(page, 'ufw is on');
		await card.getByRole('button', { name: 'Turn ufw off and use this firewall' }).click();
		await expect(card).toContainText('Tick each line above that you accept.');
		await card.getByLabel(/tcp\/22 \(SSH\) becomes open to everybody/).check();
		await card.getByLabel('ufw limit 2000/tcp').check();
		await card.getByRole('button', { name: 'Turn ufw off and use this firewall' }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'Use this firewall' }).click();
		await expect.poll(() => bodies(s, 'host.firewall_set')).toEqual([{ on: true, ssh: 'everybody', addresses: [], keep: [], replace_ufw: true, ufw_seen: 'a'.repeat(64), ufw_wider: ['tcp/22'], ufw_lost: 1 }]);

		state = fw({ ufw: { ...ufw, blocked: ['before.rules: -A ufw-before-input -s 198.51.100.9 -j DROP'] } });
		await page.reload();
		await expect(page.getByTestId('fw-ufw')).toContainText('-s 198.51.100.9 -j DROP');
		await expect(page.getByTestId('fw-ufw').getByRole('button')).toHaveCount(0);

		state = fw({ ufw: { ...ufw, docker: true } });
		await page.reload();
		await expect(card).toContainText('ufw is not turned off from the dashboard.');
		await expect(card.getByRole('button')).toHaveCount(0);

		state = fw({ state: 'console_off', ports: [] });
		await page.reload();
		await expect(page.getByTestId('fw-state')).toContainText('sudo serverdock firewall enable');
		await expect(page.getByRole('button', { name: 'Turn firewall on' })).toHaveAttribute('aria-disabled', 'true');
		await noScroll(page);
		await expectNoAxeViolations(page, 'turned off at the server');
	});
});
