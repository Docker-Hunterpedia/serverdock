import type { Page, WebSocketRoute } from '@playwright/test';
import { expect, expectNoAxeViolations, QUIET_MAINTENANCE, signIn, tab, test } from './fixtures';
import { deployFixture, mockAction, mockActionError, mockServiceDetail, serviceFixture } from './seed';
import type { TestServer } from './server';

// Plan 0047 A4: the terminal's page. The actions and the socket are faked (no Docker here); what the page sends is what
// is checked.
test.use({ storageState: { cookies: [], origins: [] } });

const DATA = 1,
	ANSWER = 2,
	RESIZE = 3,
	END = 5,
	NOTICE = 7,
	ATTACH = 8;
const KEY = 'k'.repeat(43);
const ID = 'abcdefghijklmnopqrstuvwx';
const live = [deployFixture({ number: 1, active: true, was_live: true })];

type Sent = { type: number; text: string };
type Fake = { sent: Sent[]; sockets: number; socket?: WebSocketRoute; say: (type: number, payload: string) => void };

async function fake(page: Page): Promise<Fake> {
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api' }), live);
	await mockAction(page, 'terminal.open', { id: ID, attach_key: KEY, max_seconds: 3600, idle_seconds: 900 });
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
const alarmed = (page: Page) => page.locator('p.sr[role="alert"]');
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
	// The key goes first, in the socket and not in its address.
	expect(f.sent[0]).toEqual({ type: ATTACH, text: KEY });
	expect(f.socket!.url()).not.toContain(KEY);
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
	// One message that names the app and the way out (the programmatic focus says nothing of its own).
	await expect(announced(page)).toHaveText('Terminal open in shop/api. Shift+F6 moves between the terminal and its buttons.');
	await expect(textarea(page)).toHaveAttribute('aria-label', 'Terminal input, shop/api');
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
	// Seen without colour: a mark and a thicker border.
	await expect(reader).toContainText('✓');
	await expect(reader).toHaveCSS('border-top-width', '2px');
	await expect(screen(page).locator('.xterm-accessibility')).toHaveCount(1);
	await page.keyboard.press('Shift+F6');
	await expect(textarea(page)).toBeFocused();
	await expect(announced(page)).toHaveText('In the terminal. Shift+F6 leaves it.');
	await expect(page.locator('.frame')).not.toHaveCSS('outline-style', 'none');
	expect(typed(f)).toBe('ls\t');

	// A key of the toolbar gives the focus back without saying it again.
	await announced(page).evaluate((el) => (el.textContent = 'quiet'));
	for (const name of ['Esc', 'Ctrl-C', 'Up arrow']) await page.getByRole('button', { name, exact: true }).click();
	await expect.poll(() => typed(f)).toBe('ls\t\x1b\x03\x1b[A');
	await expect(announced(page)).toHaveText('quiet');
	await page.getByRole('button', { name: 'End terminal' }).click();
	const confirm = page.getByRole('dialog', { name: 'End the terminal in shop/api?' });
	await confirm.getByRole('button', { name: 'Cancel' }).click();
	expect(f.sent.some((s) => s.type === END)).toBe(false);
	await page.getByRole('button', { name: 'End terminal' }).click();
	await confirm.getByRole('button', { name: 'End terminal' }).click();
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

test('By keyboard: the buttons before the terminal in their order, the link past it, and the paste question', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	await page.keyboard.press('Shift+F6');
	for (const name of ['Easier for screen readers', 'Esc', 'Tab', 'Ctrl-C', 'Left arrow', 'Up arrow', 'Down arrow', 'Right arrow', 'End terminal']) {
		await expect(page.getByRole('button', { name, exact: true })).toBeFocused();
		if (name !== 'End terminal') await tab(page);
	}
	await tab(page);
	const skip = page.getByRole('link', { name: 'Skip the terminal' });
	await expect(skip).toBeFocused();
	await page.keyboard.press('Enter');
	await expect(page.locator('#after-terminal')).toBeFocused();
	expect(typed(f)).toBe('');

	// The toolbar's keys by keyboard: each gives the focus back to the shell.
	await page.getByRole('button', { name: 'Ctrl-C', exact: true }).focus();
	await page.keyboard.press('Enter');
	await expect(textarea(page)).toBeFocused();
	await expect.poll(() => typed(f)).toBe('\x03');

	// The paste question by keyboard: no with Escape, and the shell has the focus again.
	await page.keyboard.insertText('rm a\nrm b');
	const ask = page.getByRole('dialog', { name: 'Paste 2 lines into shop/api?' });
	await expect(ask).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(ask).toBeHidden();
	await expect(textarea(page)).toBeFocused();
	expect(typed(f)).toBe('\x03');
});

test('Every warning is announced and written; a lost connection never says only that it ended', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	for (const [warning, seconds, text] of [
		['limit', 300, 'ends in 5 minutes'],
		['limit', 60, 'ends in 1 minute'],
		['input_dropped', 0, 'was not delivered']
	] as const) {
		f.say(NOTICE, JSON.stringify({ warning, seconds }));
		await expect(warning === 'input_dropped' ? announced(page) : alarmed(page)).toContainText(text);
		await expect(page.getByTestId('terminal-warning')).toContainText(text);
	}
	// Typing restarts the idle time, so its warning goes; the time limit's stays.
	f.say(NOTICE, JSON.stringify({ warning: 'idle', seconds: 60 }));
	await expect(alarmed(page)).toContainText('the terminal ends in 1 minute');
	await textarea(page).press('a');
	await expect(page.getByTestId('terminal-warning')).toHaveCount(0);
	f.say(NOTICE, JSON.stringify({ warning: 'limit', seconds: 60 }));
	await textarea(page).press('b');
	await expect(page.getByTestId('terminal-warning')).toContainText('ends in 1 minute');
	await f.socket!.close();
	await expect(page.getByTestId('terminal-end')).toHaveText('The connection was lost.');
	await expect(page.getByTestId('terminal-unsure')).toContainText('A process may still run in the container. Restart the app to be sure. Programs started as another user may go on.');
	await expect(announced(page)).toContainText('A process may still run');
	await page.waitForTimeout(500);
	expect(f.sockets, 'no silent reconnect').toBe(1);
});

test('A database says what can make it restart, before and while the terminal is open, and after it', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await fake(page);
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', database: true, database_engine: 'postgres' }), live);
	await open(page, server);
	await openButton(page).click();
	await expect.poll(() => f.sent.some((s) => s.type === RESIZE)).toBe(true);
	await expect(page.getByTestId('terminal-keep')).toHaveText('Quit what you started before you leave: PostgreSQL usually restarts if a program, psql included, still runs here when the terminal ends.');
	await page.getByRole('button', { name: 'End terminal' }).click();
	const confirm = page.getByRole('dialog', { name: 'End the terminal in shop/api?' });
	await expect(confirm).toContainText('PostgreSQL usually restarts if a program');
	await confirm.getByRole('button', { name: 'Cancel' }).click();
	f.say(END, JSON.stringify({ reason: 'exited', may_still_run: false }));
	await expect(page.getByTestId('terminal-end')).toHaveText('The shell exited. If a program was still running, the database may have restarted.');
});

test('The page acknowledges the output it has taken, or the terminal would stop', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	f.say(DATA, 'y'.repeat(40 * 1024));
	await expect.poll(() => f.sent.some((s) => s.type === 4)).toBe(true);
});

test('Another database than PostgreSQL says nothing of a restart', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await fake(page);
	await mockServiceDetail(page, serviceFixture({ project: 'shop', name: 'api', database: true, database_engine: 'mysql' }), live);
	await open(page, server);
	await expect(openButton(page)).toBeVisible();
	await expect(page.getByTestId('terminal')).not.toContainText('restarts');
});

test('A connection that went silent is said to be lost, also before the browser notices', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await page.clock.install();
	const f = await running(page, server);
	// The server's word at each of its checks keeps the terminal open, and warns of nothing.
	for (let i = 0; i < 3; i++) {
		await page.clock.fastForward(60_000);
		f.say(NOTICE, JSON.stringify({ warning: 'alive', seconds: 0 }));
		f.say(DATA, `.${i}`);
		await expect(screen(page)).toContainText(`.${i}`);
	}
	await expect(page.getByTestId('terminal-warning')).toHaveCount(0);
	await page.clock.fastForward(120_000);
	await expect(page.getByTestId('terminal-end')).toHaveText('The connection was lost.');
	await expect(page.getByTestId('terminal-unsure')).toBeVisible();
});

test('Lines are asked about before they reach the shell, pasted or typed in by a phone keyboard', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	const paste = (text: string) =>
		textarea(page).evaluate((el, t) => {
			const data = new DataTransfer();
			data.setData('text/plain', t);
			el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
		}, text);
	// Control characters that would end a bracketed paste and run the line are not passed on.
	f.say(DATA, '\x1b[?2004h\r\nbracketed');
	await expect(screen(page)).toContainText('bracketed');
	await paste(' two\x1b[201~\x0f\tthree\x03\x7f');
	await expect.poll(() => typed(f)).toBe('\x1b[200~ two[201~\tthree\x1b[201~');
	await textarea(page).focus();
	await page.keyboard.insertText(' four\x1b[201~\x0f');
	await expect.poll(() => typed(f)).toContain(' four[201~');
	expect(typed(f)).not.toContain('\x0f');
	f.say(DATA, '\x1b[?2004l\r\nplain');
	await expect(screen(page)).toContainText('plain');
	f.sent.length = 0;
	await paste('echo one');
	await expect.poll(() => typed(f)).toBe('echo one');
	await paste('\nrm a\nrm b\nrm c\n');
	const dialog = page.getByRole('dialog', { name: 'Paste 4 lines into shop/api?' });
	await expect(dialog).toContainText('rm a');
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	expect(typed(f)).toBe('echo one');
	// No paste event at all: the text comes as input, as from a clipboard bar or dictation.
	await textarea(page).focus();
	await page.keyboard.insertText('rm d\nrm e');
	const inserted = page.getByRole('dialog', { name: 'Paste 2 lines into shop/api?' });
	await expect(inserted).toContainText('rm e');
	await inserted.getByRole('button', { name: 'Cancel' }).click();
	expect(typed(f)).toBe('echo one');
	// A long one goes in messages of at most 16 KiB.
	await paste('x\n'.repeat(20000));
	await page.getByRole('dialog').getByRole('button', { name: 'Paste' }).click();
	await expect.poll(() => typed(f).length).toBe('echo one'.length + 40000);
	expect(Math.max(...f.sent.map((s) => s.text.length))).toBeLessThanOrEqual(16 * 1024);
	// More than the server keeps is refused with a sentence, and nothing of it is sent.
	const sent = typed(f).length;
	await paste('y'.repeat(70000));
	await expect(page.getByTestId('terminal-warning')).toContainText('at most 64 KB');
	expect(typed(f).length).toBe(sent);
});

test('Back during the paste question answers it with no, and the next paste is asked about again', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await fake(page);
	await open(page, server);
	// A page before this one in the panel's own history, so that Back is the panel's navigation.
	const sections = page.getByRole('navigation', { name: 'Service sections' });
	await sections.getByRole('link', { name: 'Logs' }).click();
	await expect(page).toHaveURL(/\/logs$/);
	await page.getByRole('navigation', { name: 'Logs pages' }).getByRole('link', { name: 'Terminal' }).click();
	await openButton(page).click();
	await expect.poll(() => f.sent.some((s) => s.type === RESIZE)).toBe(true);
	f.say(DATA, 'ready$ ');
	await expect(screen(page)).toContainText('ready$');
	const paste = (text: string) =>
		textarea(page).evaluate((el, t) => {
			const data = new DataTransfer();
			data.setData('text/plain', t);
			el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
		}, text);
	await paste('rm a\nrm b\n');
	await expect(page.getByRole('dialog', { name: 'Paste 2 lines into shop/api?' })).toBeVisible();
	await page.goBack();
	const leave = page.getByRole('dialog', { name: 'Leave and end the terminal in shop/api?' });
	await leave.getByRole('button', { name: 'Cancel' }).click();
	await expect(page).toHaveURL(/\/terminal$/);
	await paste('rm c\nrm d\n');
	const again = page.getByRole('dialog', { name: 'Paste 2 lines into shop/api?' });
	await expect(again).toContainText('rm c');
	await again.getByRole('button', { name: 'Paste' }).click();
	await expect.poll(() => typed(f)).toContain('rm c');
	expect(typed(f)).not.toContain('rm a');
});

test('Another page is asked about, and the focus returns to Open terminal after a refusal', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	const logs = page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Logs' });
	await logs.click();
	const dialog = page.getByRole('dialog', { name: 'Leave and end the terminal in shop/api?' });
	await dialog.getByRole('button', { name: 'Cancel' }).click();
	await expect(page).toHaveURL(/\/terminal$/);
	expect(f.sent.some((s) => s.type === END)).toBe(false);
	await logs.click();
	await dialog.getByRole('button', { name: 'Leave' }).click();
	await expect(page).toHaveURL(/\/logs$/);
	await expect.poll(() => f.sent.some((s) => s.type === END)).toBe(true);

	await page.getByRole('navigation', { name: 'Logs pages' }).getByRole('link', { name: 'Terminal' }).click();
	await mockActionError(page, 'terminal.open', 409, 'conflict', 'The container is not running');
	await openButton(page).click();
	await expect(page.getByTestId('terminal').getByRole('alert').filter({ hasText: /./ })).toContainText('The container is not running');
	await expect(openButton(page)).toBeFocused();
});

test('A question that is open when the terminal ends is closed, and the focus is on the end', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	await page.getByRole('button', { name: 'End terminal' }).click();
	await expect(page.getByRole('dialog')).toBeVisible();
	f.say(END, JSON.stringify({ reason: 'exited', may_still_run: false }));
	await expect(page.getByRole('dialog')).toBeHidden();
	await expect(page.getByRole('heading', { name: 'The terminal ended' })).toBeFocused();
});

test('A refused paste is said, goes with the next typing, and never hides that the terminal ends soon', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	const paste = () =>
		textarea(page).evaluate((node) => {
			const data = new DataTransfer();
			data.setData('text/plain', 'x'.repeat(70_000));
			node.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
		});
	const shown = page.getByTestId('terminal-warning');
	await paste();
	await expect(shown).toContainText('at most 64 KB');
	await textarea(page).press('a');
	await expect(shown).toHaveCount(0);
	f.say(NOTICE, JSON.stringify({ warning: 'limit', seconds: 60 }));
	await expect(shown).toContainText('ends in 1 minute');
	await paste();
	await expect(announced(page)).toContainText('at most 64 KB');
	await expect(shown).toContainText('ends in 1 minute');
});

test('A terminal that ends leaves nothing behind, and a socket that never opens says so', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const f = await running(page, server);
	const xterms = page.locator('textarea.xterm-helper-textarea');
	for (let i = 0; i < 2; i++) {
		if (i) {
			await page.getByRole('button', { name: 'Open a new one' }).click();
			await expect(screen(page)).toBeVisible();
			await expect.poll(() => f.sent.filter((s) => s.type === RESIZE).length).toBeGreaterThan(1);
		}
		await expect(xterms).toHaveCount(1);
		f.say(END, JSON.stringify({ reason: 'exited', may_still_run: false }));
		await expect(page.getByTestId('terminal-end')).toBeVisible();
		await expect(xterms).toHaveCount(0);
		await expect(page.locator('.xterm')).toHaveCount(0);
	}
	await page.routeWebSocket(/\/api\/v1\/terminals\//, (ws) => void ws.close());
	await page.getByRole('button', { name: 'Open a new one' }).click();
	await expect(page.getByTestId('terminal-end')).toContainText('could not be opened');
	await expect(page.getByTestId('terminal-unsure')).toHaveCount(0);
	// No terminal ran, so none is said to have ended.
	await expect(page.getByRole('heading', { name: 'The terminal did not open' })).toBeFocused();
	await expect(announced(page)).toHaveText('The terminal could not be opened.');
	await expect(page.getByRole('button', { name: 'Try again' })).toBeVisible();
});

test('The update dialog says how many terminals the update ends', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'system.maintenance', { ...QUIET_MAINTENANCE, update: { ...QUIET_MAINTENANCE.update, newer: true, latest: 'v9.9.9', self_update: true } });
	await mockAction(page, 'terminal.list', { terminals: [{ state: 'open', kind: 'host' }, { state: 'waiting', kind: 'container' }, { state: 'ended', kind: 'container' }] });
	await page.goto(`${server.baseURL}/settings/updates`);
	await page.getByRole('button', { name: 'Update to v9.9.9' }).click();
	await expect(page.getByRole('dialog')).toContainText('2 terminals are open: the update ends them.');
	await expect(page.getByRole('dialog')).toContainText('The shell on the server is open: what runs in it is cut off.');
});

test('The update dialog says when the open terminals could not be counted', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await mockAction(page, 'system.maintenance', { ...QUIET_MAINTENANCE, update: { ...QUIET_MAINTENANCE.update, newer: true, latest: 'v9.9.9', self_update: true } });
	await mockActionError(page, 'terminal.list', 409, 'conflict', 'not now');
	await page.goto(`${server.baseURL}/settings/updates`);
	await page.getByRole('button', { name: 'Update to v9.9.9' }).click();
	await expect(page.getByRole('dialog')).toContainText('The open terminals could not be counted: the update ends any there are.');
});

test('Leaving while a terminal is being opened ends it on the server', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await fake(page);
	let asked = () => {};
	const waiting = new Promise<void>((r) => (asked = r));
	let answer = () => {};
	const go = new Promise<void>((r) => (answer = r));
	await page.route('**/api/v1/actions/terminal.open', async (route) => {
		asked();
		await go;
		await route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { id: ID, attach_key: KEY, max_seconds: 3600, idle_seconds: 900 } }) });
	});
	let ended = '';
	await page.route('**/api/v1/actions/terminal.end', (route) => {
		ended = route.request().postData() ?? '';
		return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: {} }) });
	});
	await open(page, server);
	await openButton(page).click();
	await waiting;
	await page.getByRole('navigation', { name: 'Service sections' }).getByRole('link', { name: 'Deploys' }).click();
	await expect(page).toHaveURL(/\/deploys$/);
	answer();
	await expect.poll(() => ended).toContain(ID);
});
