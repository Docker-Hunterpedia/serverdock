import type { Page } from '@playwright/test';
// @ts-expect-error the demo's answers are plain JavaScript
import { SERVER_READS } from '../scripts/demo-server.mjs';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockHost } from './seed';

// Plan 0060 S6: SSH protection. A test server has no root helper, so host.* is answered here.
test.use({ storageState: { cookies: [], origins: [] } });

const CHANGE = { id: '0123456789abcdef0123456789abcdef', password: 'off', root: 'off', seconds_left: 180 };
type State = { waiting: boolean; unfinished?: boolean; kept: boolean; proof: boolean; sent: { name: string; body: Record<string, unknown> }[] };

async function fake(page: Page): Promise<State> {
	const s: State = { waiting: false, kept: false, proof: false, sent: [] };
	await mockHost(page, { hostname: 'vps-1', os_name: 'Ubuntu 24.04', uptime_seconds: 9 * 86_400, time_zone: 'Europe/Berlin', sampled_at: new Date().toISOString() });
	const answers: Record<string, () => unknown> = {
		...SERVER_READS,
		'host.jobs_status': () => ({ state: 'on', can_enable: false, job: s.sent.some((x) => x.name === 'host.ssh_set') ? { id: 41, job: 'ssh.set', state: 'succeeded', outcome: 'succeeded' } : undefined }),
		'host.ssh_set': () => ((s.waiting = true), { job: 41, status: 'queued' }),
		'host.ssh_wait': () => ({ mine: true, last_id: s.kept || !s.waiting ? CHANGE.id : '', last_kept: s.kept, password: 'off', root: 'keys', console_off: false, ...(s.waiting ? { change: { ...CHANGE, unfinished: s.unfinished } } : {}) }),
		'host.ssh_signins': () => ({
			known: true, since: Math.floor(Date.now() / 1000) - 86_400, failed: 214, more: false, judged: true, top: [{ address: '203.0.113.77', count: 96 }], guessed: [], keys: [], password_accounts: [], password_since: Math.floor(Date.now() / 1000) - 30 * 86_400,
			...(s.proof ? { proof: { at: Date.now() * 1000, mono: 1, boot: 'b', pid: 2, account: 'deploy', address: '198.51.100.7', fingerprint: 'SHA256:x' } } : {})
		}),
		'host.ssh_keep': () => ((s.waiting = false), (s.kept = true), { done: true }),
		'host.ssh_back': () => ((s.waiting = false), { done: true })
	};
	await page.route(/\/api\/v1\/actions\/host\./, (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!;
		s.sent.push({ name, body: route.request().postDataJSON() ?? {} });
		const f = answers[name];
		if (!f) return route.fulfill({ status: 404, contentType: 'application/json', body: JSON.stringify({ error: { code: 'not_found', message: `no answer for ${name}` } }) });
		return route.fulfill({ contentType: 'application/json', body: JSON.stringify({ audit: 'recorded', data: f() }) });
	});
	return s;
}
const bodies = (s: State, name: string) => s.sent.filter((x) => x.name === name).map((x) => x.body);
const noScroll = async (page: Page) => expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

async function turnRootOff(page: Page) {
	await page.getByRole('button', { name: 'Turn root sign-in off' }).click();
	const dlg = page.getByRole('dialog');
	await expect(dlg).toContainText('sudo serverdock ssh reset');
	await expect(dlg).toContainText('within 3 minutes');
	await expect(dlg).toContainText('deploy: laptop');
	await expect(dlg).toContainText('Check that one of these keys is on your computer.');
	await expect(dlg).toContainText('use sudo, not your password for it');
	await expect(dlg).toContainText('signed in with a password since');
	await dlg.getByRole('button', { name: 'Turn root sign-in off' }).click();
	// The question closes by itself, and the bar has the focus.
	await expect(dlg).toBeHidden();
	await expect(page.getByTestId('keep-bar').getByRole('button', { name: 'Keep' })).toBeFocused();
}

test.describe('SSH protection', () => {
	test('the page fits, axe finds nothing, and the Guide is there', async ({ page, server, admin }) => {
		await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		await expect(page.getByRole('heading', { name: 'SSH protection', exact: true })).toBeVisible();
		await expect(page.getByRole('heading', { name: 'Password sign-in' })).toBeVisible();
		await expect(page.getByText('214 connections did not get in.')).toBeVisible();
		await expect(page.locator('#main').getByRole('link', { name: /Guide/ })).toHaveAttribute('href', /\/docs\/guides\/ssh-protection\/$/);
		await noScroll(page);
		await expectNoAxeViolations(page, 'SSH protection');
	});

	test('with a change that waits, what has the focus is never under the bar, tabbing backwards', async ({ page, server, admin }) => {
		const s = await fake(page);
		s.waiting = true;
		await page.setViewportSize({ width: 1456, height: 660 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('Keep your open terminal open.');
		await expect(page.getByRole('link', { name: 'Add or remove keys' })).toBeVisible();
		await page.getByRole('button', { name: 'Copy command' }).last().focus();
		for (let i = 0; i < 30; i++) {
			await page.keyboard.press('Shift+Tab');
			// once the smooth scroll to it has ended
			await page.waitForTimeout(500);
			const covered = await page.evaluate(() => {
				const e = document.activeElement!, k = document.querySelector('[data-testid="keep-bar"]')!;
				const a = e.getBoundingClientRect(), b = k.getBoundingClientRect();
				return !k.contains(e) && a.top < b.bottom && a.bottom > b.top && a.left < b.right && a.right > b.left ? e.outerHTML.slice(0, 80) : '';
			});
			expect(covered, `step ${i}`).toBe('');
		}
	});

	test('a sign-in seen while the box has the focus moves it to Keep', async ({ page, server, admin }) => {
		const s = await fake(page);
		s.waiting = true;
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		const box = page.getByRole('checkbox', { name: /I did not test SSH/ });
		await box.focus();
		s.proof = true;
		await expect(box).toHaveCount(0, { timeout: 12_000 });
		await expect(page.getByTestId('keep-bar').getByRole('button', { name: 'Keep' })).toBeFocused();
	});

	test('large text at 320 px does not scroll sideways, and the link to the keys is a target on a phone', async ({ page, server, admin }) => {
		const s = await fake(page);
		s.waiting = true;
		await page.setViewportSize({ width: 320, height: 568 });
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		await expect(page.getByTestId('keep-bar')).toContainText('Go back');
		const keys = page.getByRole('link', { name: 'Add or remove keys' });
		expect((await keys.boundingBox())!.height).toBeGreaterThanOrEqual(44);
		await page.evaluate(() => (document.documentElement.style.fontSize = '200%'));
		await noScroll(page);
		// The system font differs by machine: a wide one must fit too.
		await page.evaluate(() => document.querySelectorAll<HTMLElement>('body, body *').forEach((e) => (e.style.fontFamily = 'Verdana, DejaVu Sans, sans-serif')));
		await noScroll(page);
	});

	test('a change waits; Keep works only after the tick, and says what was kept', async ({ page, server, admin }) => {
		const s = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		await turnRootOff(page);
		expect(bodies(s, 'host.ssh_set')).toEqual([{ password: 'off', root: 'off', seen: 'demo' }]);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('root sign-in off');
		await expect(bar).toContainText('Keep this change?');
		await expect(bar).toContainText('new terminal window on your computer (not a browser window)');
		await expect(bar).toContainText('ssh deploy@<server address>');
		await expect(bar.getByRole('button', { name: 'Keep' })).toHaveAccessibleDescription(/after a new sign-in is seen/);
		await expect(page.getByText('Keep this change? It goes back by itself in 180 seconds.')).toBeAttached();
		await noScroll(page);
		await expectNoAxeViolations(page, 'a change that waits');
		const keep = bar.getByRole('button', { name: 'Keep' });
		await expect(keep).toHaveAttribute('aria-disabled', 'true');
		await keep.click({ force: true });
		expect(bodies(s, 'host.ssh_keep')).toEqual([]);
		await bar.getByRole('checkbox', { name: /I did not test SSH/ }).check();
		await keep.focus();
		await page.keyboard.press('Enter');
		await expect(bar).toBeHidden();
		await expect(page.getByText('The change is kept.')).toBeVisible();
		expect(bodies(s, 'host.ssh_keep')).toEqual([{ id: CHANGE.id, proof: 'tick' }]);
	});

	test('a sign-in that was seen lets it be kept; Go back is never said to be kept', async ({ page, server, admin }) => {
		const s = await fake(page);
		s.proof = true;
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		await turnRootOff(page);
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('account deploy, from 198.51.100.7. Was that you? If it was not you, press Go back.');
		await expect(page.getByTestId('ssh-signin-said')).toContainText('A new sign-in was seen: account deploy');
		await expect(bar.getByRole('button', { name: 'Keep' })).not.toHaveAttribute('aria-disabled', 'true');
		await bar.getByRole('button', { name: 'Go back' }).click();
		await expect(bar).toBeHidden();
		await expect(page.getByText('The change was not kept.')).toBeVisible();
		await expect(page.getByText('The change is kept.')).toBeHidden();
	});

	test('a server that stops answering is said so, and nothing is claimed', async ({ page, server, admin }) => {
		const s = await fake(page);
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		await turnRootOff(page);
		await page.route(/\/api\/v1\/actions\/host\.ssh_wait/, (route) => route.abort());
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('ServerDock is not answering. Whether the change was kept is not known.', { timeout: 9000 });
		await expect(page.getByText(/old settings are back|change is kept/)).toBeHidden();
		expect(s.waiting).toBe(true);
	});

	test('a change that SSH was not seen to load has only Go back, and says why', async ({ page, server, admin }) => {
		const s = await fake(page);
		s.unfinished = true;
		await signIn(page, server, admin);
		await page.goto(`${server.baseURL}/shield/ssh`);
		s.waiting = true;
		const bar = page.getByTestId('keep-bar');
		await expect(bar).toContainText('A change of SSH is not finished.', { timeout: 15_000 });
		await expect(bar).toContainText('It is not finished, so it cannot be kept. You can press Go back.');
		await expect(bar).not.toContainText('Another session');
		await expect(bar).not.toContainText('Keep works after');
		await expect(bar.getByRole('button', { name: 'Keep' })).toHaveCount(0);
		await expect(bar.getByRole('button', { name: 'Go back' })).toBeVisible();
	});
});
