import { readFileSync } from 'node:fs';
import { main, win, panel, dialog, button, inDialog } from './_helpers.mjs';

const json = (data) => ({ contentType: 'application/json', body: JSON.stringify({ audit: 'ok', data }) });
const noBar = (p) => p.addStyleTag({ content: 'aside.status { display: none !important; }' });
const link = (name) => (p) => p.getByRole('link', { name, exact: true }).first();
const APP = '/services/shop/web';
const PAGE = `${APP}/terminal`;
const card = panel('Terminal');
const screen = (p) => p.getByTestId('terminal-screen');

// The demo's dev server refuses xterm.js (the style rewrite in web/vite-xterm-csp.ts only fits a build), so the
// package's own file is served for the picture.
const xterm = readFileSync(new URL('../../../web/node_modules/@xterm/xterm/lib/xterm.mjs', import.meta.url));

// A terminal that only looks open: the request and the WebSocket are answered here, nothing runs anywhere.
const opened = (then, send) => async (p) => {
	await noBar(p);
	await p.route('**/node_modules/@xterm/xterm/lib/xterm.mjs*', (r) => r.fulfill({ contentType: 'text/javascript', body: xterm }));
	await p.route('**/api/v1/actions/terminal.open', (r) => r.fulfill(json({ id: 'example', attach_key: 'EXAMPLE', max_seconds: 3600 })));
	await p.routeWebSocket('**/api/v1/terminals/**', (ws) => {
		let said = false;
		ws.onMessage(() => {
			if (said) return;
			said = true;
			ws.send(Buffer.concat([Buffer.from([1]), Buffer.from('/app $ ls\r\nnode_modules  package.json  public  server.js\r\n/app $ ')]));
			if (send) ws.send(Buffer.concat([Buffer.from([send[0]]), Buffer.from(JSON.stringify(send[1]))]));
		});
	});
	await p.reload();
	await p.getByRole('button', { name: 'Open terminal' }).click();
	if (send?.[0] !== 5) await p.waitForFunction(() => document.querySelector('.xterm-rows')?.textContent.includes('server.js'));
	await then?.(p);
};
const ask = (name) => async (p) => {
	await p.getByRole('button', { name, exact: true }).click();
	await p.getByRole('dialog').waitFor();
};
const paste = async (p) => {
	await screen(p).locator('textarea').evaluate((el) => {
		const data = new DataTransfer();
		data.setData('text/plain', 'cd /app\nls -la\n');
		el.dispatchEvent(new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true }));
	});
	await p.getByRole('dialog').waitFor();
};

const grid = async (p) => {
	await noBar(p);
	await p.getByText('Grid', { exact: true }).first().click();
	await webCard(p).waitFor();
};
const webCard = (p) => p.locator('main').getByRole('link', { name: 'web', exact: true }).first();

export default [
	['terminal-1-project', '/projects', noBar, win, 1060, [link('Projects'), (p) => p.locator('main [data-project="shop"]')]],
	['terminal-2-app', '/projects/shop', grid, win, 760, [(p) => webCard(p).locator('xpath=ancestor::*[.//*[contains(text(),"shop.example.com")]][1]')]],
	['terminal-3-button', APP, noBar, win, 460, [link('Terminal')]],
	['terminal-4-open', PAGE, noBar, card, undefined, [button('Open terminal')]],
	['terminal-5-typing', PAGE, opened(), card, 520, [(p) => p.locator('figcaption')]],
	['terminal-6-keys', PAGE, opened(), card, 520, [(p) => p.getByRole('group', { name: 'Terminal keys' })]],
	['terminal-7-paste', PAGE, opened(paste), dialog, undefined, [inDialog('Paste')]],
	['terminal-8-end', PAGE, opened(), card, 520, [button('End terminal')]],
	['terminal-9-confirm', PAGE, opened(ask('End terminal')), dialog, undefined, [inDialog('End terminal')]],
	['terminal-10-ended', PAGE, opened((p) => p.getByTestId('terminal-end').waitFor(), [5, { reason: 'closed', may_still_run: false }]), card, undefined, [button('Open a new one')]],
];
