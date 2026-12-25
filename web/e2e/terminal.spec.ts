import type { Page, WebSocketRoute } from '@playwright/test';
import { expect, expectNoAxeViolations, QUIET_MAINTENANCE, signIn, test } from './fixtures';
import { deployFixture, mockAction, mockServiceDetail, serviceFixture } from './seed';
import type { TestServer } from './server';

// Plan 0047 A4: the terminal's page. The actions and the socket are faked (no Docker here); what the page sends is what
// is checked.
test.use({ storageState: { cookies: [], origins: [] } });

const DATA = 1,
	ANSWER = 2,
	RESIZE = 3,
	END = 5,
	NOTICE = 7;
const ID = 'abcdefghijklmnopqrstuvwx';
const live = [deployFixture({ number: 1, active: true, was_live: true })];

type Sent = { type: number; text: string };
type Fake = { sent: Sent[]; sockets: number; socket?: WebSocketRoute; say: (type: number, payload: string) => void };

async function fake(page: Page): Promise<Fake> {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api' }), live);
	await mockAction(page, 'terminal.open', { id: ID, max_seconds: 3600, idle_seconds: 900 });
	const f: Fake = {
		sent: [],
		sockets: 0,
		say: (type, payload) => f.socket!.send(Buffer.concat([Buffer.from([type]), Buffer.from(payload)]))
	};
	await page.routeWebSocket(/\/terminals\/[^/]+\/attach/, (ws) => {
		f.sockets++;
		f.socket = ws;
		ws.onMessage((m) => {
			const b = Buffer.from(m as Buffer);
			f.sent.push({ type: b[0], text: b.subarray(1).toString('latin1') });
		});
	});
	return f;
}

const open = async (page: Page, server: TestServer) => page.goto(`${server.baseURL}/services/shop/api/terminal`);
const openButton = (page: Page) => page.getByRole('button', { name: 'Open terminal' });
const screen = (page: Page) => page.getByTestId('terminal-screen');
const textarea = (page: Page) => screen(page).locator('textarea');
const announced = (page: Page) => page.locator('p.sr[role="status"]').last();
const typed = (f: Fake) => f.sent.filter((s) => s.type === DATA).map((s) => s.text).join('');

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

async function running(page: Page, server: TestServer): Promise<Fake> {
	const f = await fake(page);
	await open(page, server);
	await openButton(page).click();
	await expect.poll(() => f.sent.some((s) => s.type === RESIZE)).toBe(true);
	f.say(DATA, 'ready$ ');
	await expect(screen(page)).toContainText('ready$');
	return f;
}

test('xterm.js is loaded only when a terminal is opened, and the page passes before and after', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const loaded: Promise<boolean>[] = [];
	page.on('response', (r) => {
		if (r.url().endsWith('.js')) loaded.push(r.text().then((t) => t.includes('xterm-helper-textarea'), () => false));
	});
	await fake(page);
	await open(page, server);
	await expect(openButton(page)).toBeVisible();
	await expect(page.getByTestId('terminal')).toContainText('not what you type');
	expect((await Promise.all(loaded)).filter(Boolean)).toHaveLength(0);
	await sound(page, 'the terminal page before opening');
	await openButton(page).click();
	await expect(screen(page)).toBeVisible();
	await expect.poll(async () => (await Promise.all(loaded)).filter(Boolean).length).toBe(1);
	await sound(page, 'the open terminal');
});

test('A program cannot make the terminal type: three questions are answered apart, all others are swallowed', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	const before = f.sent.length;
	const queries = [
		'\x1b[5n', '\x1b[6n', '\x1b[c', '\x1b[0c', // the three that are answered
		'\x1b[?6n', '\x1b[?15n', '\x1b[>c', '\x1b[=c', '\x1bZ', '\x05',
		'\x1b[?1$p', '\x1b[4$p', '\x1b[14t', '\x1b[16t', '\x1b[18t', '\x1b[21t', '\x1b[>q',
		'\x1bP$qm\x1b\\', '\x1bP$qr\x1b\\', '\x1bP+q544e\x1b\\',
		'\x1b]4;1;?\x07', '\x1b]10;?\x07', '\x1b]11;?\x07', '\x1b]12;?\x07', '\x1b]52;c;?\x07', '\x1b]52;c;aGk=\x07',
		'\x1b[?1004h', '\x1b]0;a title\x07', '\x1b]8;;https://example.com\x07link\x1b]8;;\x07'
	];
	f.say(DATA, queries.join('') + '\r\nasked');
	await expect(screen(page)).toContainText('asked');
	// Focus reports were turned on: moving the focus away and back is no typing either.
	await page.getByRole('button', { name: 'Esc', exact: true }).focus();
	await textarea(page).focus();
	await page.waitForTimeout(500);
	const after = f.sent.slice(before).filter((s) => s.type !== RESIZE && s.type !== 4);
	expect(after.filter((s) => s.type !== ANSWER)).toEqual([]);
	expect(after.map((s) => s.text).join('|')).toMatch(/^\x1b\[0n\|\x1b\[\d+;\d+R\|\x1b\[\?1;2c\|\x1b\[\?1;2c$/);
	await expect(page).toHaveTitle(/Terminal/);
});

test('By keyboard: open, type, leave with Shift+F6 and come back, the screen reader button, end, open a new one', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await fake(page);
	await open(page, server);
	await openButton(page).focus();
	await page.keyboard.press('Enter');
	await expect(textarea(page)).toBeFocused();
	await expect(announced(page)).toContainText('Shift+F6');
	await expect(textarea(page)).toHaveAttribute('aria-describedby', 'terminal-keys');
	await page.keyboard.type('ls');
	await page.keyboard.press('Tab');
	await expect.poll(() => typed(f)).toBe('ls\t');
	await expect(textarea(page)).toBeFocused();

	await page.keyboard.press('Shift+F6');
	const reader = page.getByRole('button', { name: 'Easier for screen readers' });
	await expect(reader).toBeFocused();
	await expect(reader).toHaveAttribute('aria-pressed', 'false');
	await page.keyboard.press('Enter');
	await expect(reader).toHaveAttribute('aria-pressed', 'true');
	await expect(screen(page).locator('.xterm-accessibility')).toHaveCount(1);
	await page.keyboard.press('Shift+F6');
	await expect(textarea(page)).toBeFocused();
	expect(typed(f)).toBe('ls\t');

	for (const name of ['Esc', 'Ctrl-C', 'Up arrow']) await page.getByRole('button', { name, exact: true }).click();
	await expect.poll(() => typed(f)).toBe('ls\t\x1b\x03\x1b[A');
	await page.getByRole('button', { name: 'End', exact: true }).click();
	await expect.poll(() => f.sent.some((s) => s.type === END)).toBe(true);
	f.say(END, JSON.stringify({ reason: 'closed', may_still_run: false }));
	await expect(page.getByRole('heading', { name: 'The terminal ended' })).toBeFocused();
	await expect(page.getByTestId('terminal-end')).toHaveText('You ended the terminal.');
	await expect(page.getByTestId('terminal-unsure')).toHaveCount(0);
	await sound(page, 'the ended terminal');
	expect(f.sockets).toBe(1);
	await page.getByRole('button', { name: 'Open a new one' }).click();
	await expect.poll(() => f.sockets).toBe(2);
	// The setting is remembered on the device.
	await expect(page.getByRole('button', { name: 'Easier for screen readers' })).toHaveAttribute('aria-pressed', 'true');
});

test('Every warning is announced and written; a lost connection never says only that it ended', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	for (const [warning, seconds, text] of [
		['idle', 60, 'the terminal ends in 1 minute'],
		['limit', 300, 'ends in 5 minutes'],
		['limit', 60, 'ends in 1 minute'],
		['input_dropped', 0, 'was not delivered']
	] as const) {
		f.say(NOTICE, JSON.stringify({ warning, seconds }));
		await expect(announced(page)).toContainText(text);
		await expect(page.getByTestId('terminal-warning')).toContainText(text);
	}
	await f.socket!.close();
	await expect(page.getByTestId('terminal-end')).toHaveText('The connection was lost.');
	await expect(page.getByTestId('terminal-unsure')).toContainText('A process may still run in the container. Restart the app to be sure. Programs started as another user may go on.');
	await expect(announced(page)).toContainText('A process may still run');
	await page.waitForTimeout(500);
	expect(f.sockets, 'no silent reconnect').toBe(1);
});

test('A paste of several lines is asked about first, with their number', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	const paste = (text: string) =>
		textarea(page).evaluate((el, t) => {
			const data = new DataTransfer();
			data.setData('text/plain', t);
			el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
		}, text);
	await paste('echo one');
	await expect.poll(() => typed(f)).toBe('echo one');
	await paste('\nrm a\nrm b\nrm c\n');
	const dialog = page.getByRole('dialog', { name: 'Paste 4 lines?' });
	await expect(dialog).toBeVisible();
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	expect(typed(f)).toBe('echo one');
	// A long one goes in messages of at most 16 KiB.
	await paste('x\n'.repeat(20000));
	await page.getByRole('dialog').getByRole('button', { name: 'Paste' }).click();
	await expect.poll(() => typed(f).length).toBe('echo one'.length + 40000);
	expect(Math.max(...f.sent.map((s) => s.text.length))).toBeLessThanOrEqual(16 * 1024);
});

test('The update dialog says how many terminals the update ends', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'system.maintenance', { ...QUIET_MAINTENANCE, update: { ...QUIET_MAINTENANCE.update, newer: true, latest: 'v9.9.9', self_update: true } });
	await mockAction(page, 'terminal.list', { terminals: [{ state: 'open' }, { state: 'waiting' }, { state: 'ended' }] });
	await page.goto(`${server.baseURL}/settings/updates`);
	await page.getByRole('button', { name: 'Update to v9.9.9' }).click();
	await expect(page.getByRole('dialog')).toContainText('2 terminals are open: the update ends them.');
});
