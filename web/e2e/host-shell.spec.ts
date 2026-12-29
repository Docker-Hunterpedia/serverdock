import type { Page, Request } from '@playwright/test';
import { expect, expectNoAxeViolations, signIn, test } from './fixtures';
import { mockAction, mockActionError } from './seed';
import type { TestServer } from './server';

// Plan 0047 B3: the server page's shell on the server. The actions and the socket are faked (nothing is installed
// here); what the page shows and sends is what is checked.
test.use({ storageState: { cookies: [], origins: [] } });

const DATA = 1,
	RESIZE = 3,
	END = 5;
const ID = 'abcdefghijklmnopqrstuvwx';
const ON = { enabled: true, account: 'deploy', server_name: 'box.example.com' };
const row = { id: ID, kind: 'host', user: 'ada', target: 'deploy', state: 'open', created_at: '2026-01-01T10:00:00Z', may_still_run: false };

const list = (page: Page, shell: object, terminals: object[] = []) => mockAction(page, 'terminal.list', { shell, terminals });
const open = async (page: Page, server: TestServer) => page.goto(`${server.baseURL}/servers/local/terminal`);
const card = (page: Page) => page.getByTestId('host-shell');
const nameBox = (page: Page) => page.getByLabel('Type box.example.com to confirm');
const codeBox = (page: Page) => card(page).getByLabel('Code from your authenticator');
const openShell = (page: Page) => page.getByRole('button', { name: 'Open shell' });

async function sound(page: Page, what: string) {
	await expectNoAxeViolations(page, what);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `horizontal overflow on ${what}`).toBeLessThanOrEqual(0);
}

test('Off: the card says how root turns it on, and asks for nothing', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await list(page, { enabled: false });
	await open(page, server);
	await expect(card(page)).toContainText('sudo serverdock host-shell enable --user NAME');
	await expect(card(page)).toContainText('No terminal is open.');
	await expect(openShell(page)).toHaveCount(0);
	await sound(page, 'the shell on the server, off');
});

test('On: each shell takes the server name and a code of its own', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await list(page, ON);
	const asked: Request[] = [];
	await page.route('**/api/v1/actions/terminal.open_host', (route) => {
		asked.push(route.request());
		return route.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ data: { id: ID, attach_key: 'k'.repeat(43), max_seconds: 1800, idle_seconds: 600 }, audit: 'recorded' }) });
	});
	const sent: { type: number; text: string }[] = [];
	await page.routeWebSocket(/\/terminals\/[^/]+\/attach/, (ws) => {
		ws.onMessage((m) => {
			const b = Buffer.from(m as Buffer);
			sent.push({ type: b[0], text: b.subarray(1).toString('latin1') });
			if (b[0] === END) ws.send(Buffer.concat([Buffer.from([END]), Buffer.from('{"reason":"closed","may_still_run":false}')]));
		});
	});
	await open(page, server);
	await expect(card(page)).toContainText('as deploy. Everything you start here ends with this shell, except work handed to cron');
	await expect(page.getByTestId('host-shell-root')).toHaveCount(0);
	await expect(card(page)).toContainText('A command that must not be cut off: sudo systemd-run --unit=NAME COMMAND');
	await sound(page, 'the shell on the server, on');

	await nameBox(page).fill('box');
	await codeBox(page).fill('123456');
	await openShell(page).click();
	// Each refusal is at its field, which has the focus.
	await expect(nameBox(page)).toBeFocused();
	await expect(nameBox(page)).toHaveAttribute('aria-invalid', 'true');
	await expect(nameBox(page)).toHaveAccessibleDescription('Type box.example.com exactly.');
	await nameBox(page).fill('box.example.com');
	// The field keeps the caret at the end when it gets the focus: focus first, so that fill replaces.
	await codeBox(page).focus();
	await codeBox(page).fill('12');
	await openShell(page).click();
	await expect(codeBox(page)).toBeFocused();
	await expect(codeBox(page)).toHaveAttribute('aria-invalid', 'true');
	await expect(codeBox(page)).toHaveAccessibleDescription('Enter the 6 digits of your authenticator.');
	expect(asked).toHaveLength(0);

	await codeBox(page).fill('123456');
	await openShell(page).click();
	await expect.poll(() => sent.some((s) => s.type === RESIZE)).toBe(true);
	expect(asked[0].headers()['sd-confirm']).toBe('box.example.com');
	expect(asked[0].postDataJSON()).toEqual({ code: '123456' });
	// The socket is attached with the key of the action's answer, before anything else.
	expect(sent[0]).toEqual({ type: 8, text: 'k'.repeat(43) });
	await expect(card(page).locator('figcaption')).toHaveText('this server as deploy');
	await page.keyboard.type('id');
	await expect.poll(() => sent.filter((s) => s.type === DATA).map((s) => s.text).join('')).toBe('id');
	await sound(page, 'the open shell on the server');

	await page.getByRole('button', { name: 'End terminal' }).click();
	await page.getByRole('dialog').getByRole('button', { name: 'End terminal' }).click();
	await expect(page.getByTestId('terminal-end')).toHaveText('You ended the terminal.');
	await page.getByRole('button', { name: 'Open a new one' }).click();
	// The code was used up: the form asks again.
	await expect(codeBox(page)).toHaveValue('');
	await expect(codeBox(page)).toBeFocused();
	expect(asked).toHaveLength(1);
});

test('An account that could become root is said so, and a wrong code says what is left', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await list(page, { ...ON, can_root: true });
	await page.route('**/api/v1/actions/terminal.open_host', (route) =>
		route.fulfill({ status: 403, contentType: 'application/json', body: JSON.stringify({ error: { code: 'invalid_code', message: 'That code is wrong.' }, failures_left: 4 }) })
	);
	await open(page, server);
	await expect(page.getByTestId('host-shell-root')).toContainText('When the shell was turned on');
	await nameBox(page).fill('box.example.com');
	await codeBox(page).fill('000000');
	await openShell(page).click();
	await expect(codeBox(page)).toHaveAccessibleDescription('That code is wrong. After 4 more wrong codes you are signed out.');
	await expect(codeBox(page)).toBeFocused();
	await expect(codeBox(page)).toBeFocused();
	await expect(codeBox(page)).toHaveValue('');
});

test('Busy: no second form, and the open one can be ended from the list', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await list(page, ON, [row, { ...row, id: 'b'.repeat(24), kind: 'container', target: 'shop/api' }]);
	await mockAction(page, 'terminal.end', {});
	await open(page, server);
	await expect(card(page)).toContainText('A shell on the server is open already.');
	await expect(openShell(page)).toHaveCount(0);
	await expect(card(page).getByRole('listitem')).toHaveCount(2);
	await sound(page, 'the shell on the server, busy');
	await page.getByRole('button', { name: 'End the terminal of ada in this server' }).click();
	const ended = page.waitForRequest('**/api/v1/actions/terminal.end');
	await page.getByRole('dialog').getByRole('button', { name: 'End terminal' }).click();
	expect((await ended).postDataJSON()).toEqual({ id: ID });
	await expect(card(page).getByRole('status').last().filter({ hasText: /./ })).toHaveText('The terminal was told to end.');
});

test('The name field is as large as a field, and a shell that may still run stays listed', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	const gone = { ...row, kind: 'container', target: 'shop/api', state: 'ended', may_still_run: true };
	await list(page, ON, [gone, { ...row, id: 'b'.repeat(24), kind: 'container', target: 'shop/web', state: 'waiting' }]);
	await open(page, server);
	const box = await nameBox(page).boundingBox();
	// A field of the app, as high as its targets are on this device; the phone's are 44 px with 16 px text.
	const field = await nameBox(page).evaluate((n) => ({ target: getComputedStyle(n).minHeight, font: parseFloat(getComputedStyle(n).fontSize), body: parseFloat(getComputedStyle(document.body).fontSize) }));
	expect(box!.height).toBeGreaterThanOrEqual(parseFloat(field.target) || 36);
	expect(field.font).toBeGreaterThanOrEqual(field.body);
	await expect(card(page)).toContainText('Ended; a process may still run. Restart the app to end it.');
	await expect(card(page)).toContainText('not connected yet');
	await expect(card(page).getByRole('button', { name: /^End the terminal/ })).toHaveCount(1);
	await page.getByRole('button', { name: 'Refresh the list' }).click();
	await expect(card(page).getByRole('status').last()).toHaveText('The list is up to date.');
	await sound(page, 'the list of terminals');
});

test('A failed End is shown; after one that worked the focus is on the list', async ({ page, server, admin }) => {
	await signIn(page, server, admin);
	await list(page, ON, [row]);
	await mockActionError(page, 'terminal.end', 409, 'conflict', 'It cannot be ended now');
	await open(page, server);
	const end = async () => {
		await card(page).getByRole('button', { name: /^End the terminal/ }).click();
		await page.getByRole('dialog').getByRole('button', { name: 'End terminal' }).click();
	};
	await end();
	const status = card(page).getByRole('status').last();
	await expect(status).toContainText('The terminal was not ended. It cannot be ended now');
	await expect(status).not.toHaveClass(/\bsr\b/);
	await expect(status.locator('[data-icon="error"]')).toHaveCount(1);
	await mockAction(page, 'terminal.end', {});
	await end();
	await expect(page.getByRole('heading', { name: 'Open terminals' })).toBeFocused();
});
