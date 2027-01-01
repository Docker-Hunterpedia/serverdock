import { readFileSync } from 'node:fs';
import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const tab = (name) => (p) => p.getByRole('navigation', { name: 'This server pages' }).getByRole('link', { name, exact: true });
const PAGE = '/servers/local/terminal';
const card = (p) => [p.getByTestId('host-shell')];
// The demo's dev server refuses xterm.js (the style rewrite in web/vite-xterm-csp.ts only fits a build), so the
// package's own file is served for the picture.
const xterm = readFileSync(new URL('../../../web/node_modules/@xterm/xterm/lib/xterm.mjs', import.meta.url));

const shell = { enabled: true, account: 'deploy', server_name: 'demo-server' };
// The card in a state of its own: on, with or without an open terminal, or off at the server itself.
const state = (list, then, consoleOff) => async (p) => {
	await noBar(p);
	await p.route('**/api/v1/actions/terminal.list', (r) => r.fulfill(json(list)));
	if (consoleOff)
		await p.route('**/api/v1/actions/host.server_settings', async (r) => {
			const res = await r.fetch();
			const body = await res.json();
			body.data.terminal.state = 'off_console';
			await r.fulfill({ response: res, json: body });
		});
	await p.reload();
	await then?.(p);
};
const on = { shell, terminals: [] };
const off = { shell: { enabled: false }, terminals: [] };
const listed = { shell, terminals: [{ id: 'example', kind: 'host', target: 'deploy', user: 'admin@example.com', state: 'open', may_still_run: false, created_at: '2026-12-26T10:52:00Z' }] };
const ready = (then) => async (p) => {
	await p.getByRole('button', { name: 'Open shell' }).waitFor();
	await then?.(p);
};

// A shell that only looks open: the request and the WebSocket are answered here, nothing runs anywhere.
const opened = async (p) => {
	await p.route('**/node_modules/@xterm/xterm/lib/xterm.mjs*', (r) => r.fulfill({ contentType: 'text/javascript', body: xterm }));
	await p.route('**/api/v1/actions/terminal.open_host', (r) => r.fulfill(json({ id: 'example', attach_key: 'EXAMPLE', max_seconds: 1800 })));
	await p.routeWebSocket('**/api/v1/terminals/**', (ws) => {
		let said = false;
		ws.onMessage(() => {
			if (said) return;
			said = true;
			ws.send(Buffer.concat([Buffer.from([1]), Buffer.from('deploy@demo-server:~$ uptime\r\n 11:00:00 up 9 days,  4:00,  1 user,  load average: 0.64, 0.51, 0.48\r\ndeploy@demo-server:~$ ')]));
		});
	});
	await state(on, ready(async (q) => {
		await q.getByLabel('Type demo-server to confirm').fill('demo-server');
		await q.locator('#host-shell-code').first().click();
		await q.keyboard.type('000000');
		await q.getByRole('button', { name: 'Open shell' }).click();
		await q.waitForFunction(() => document.querySelector('.xterm-rows')?.textContent.includes('uptime'));
	}))(p);
};

const turnOn = (user) => async (p) => {
	await noBar(p);
	if (user) await p.getByLabel('Linux user it runs as').selectOption(user);
	await p.getByRole('button', { name: 'Turn on terminal' }).click();
	await p.getByRole('dialog').waitFor();
};

export default [
	['server-shell-1-open', PAGE, noBar, win, 760, [link('Servers'), tab('Terminal')]],
	['server-shell-2-turn-on', PAGE, noBar, card, 420, [(p) => p.getByLabel('Linux user it runs as'), button('Turn on terminal')]],
	['server-shell-3-confirm', PAGE, turnOn(), dialog, undefined, [inDialog('Turn terminal on')]],
	['server-shell-4-root', PAGE, turnOn('root'), dialog, undefined, [(p) => p.getByRole('dialog').getByRole('textbox').first()]],
	['server-shell-5-name-code', PAGE, state(on, ready()), card, 560, [(p) => p.getByLabel('Type demo-server to confirm'), (p) => p.locator('form .code'), button('Open shell')]],
	['server-shell-6-shell', PAGE, opened, card, 520, [button('End terminal')]],
	['server-shell-7-list', PAGE, state(listed, (p) => p.getByRole('button', { name: /End the terminal of/ }).waitFor()), card, undefined, [(p) => p.getByRole('button', { name: /End the terminal of/ })]],
	['server-shell-8-turn-off', PAGE, state(on, ready()), card, 260, [(p) => p.getByRole('button', { name: /^Turn off/ })]],
	['server-shell-9-console', PAGE, state(off, (p) => p.getByText('run this at the server itself').waitFor(), true), card, undefined, [(p) => p.locator('[data-testid="host-shell"] code')]],
	['server-shell-10-settings', '/servers/local/settings', noBar, win, 760, [tab('Settings'), (p) => p.getByRole('button', { name: 'Turn on the terminal' })]],
];
