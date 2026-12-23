// The proof page of plan 0047 A1. It is built by e2e/xterm-proof.spec.ts alone, is no route of the panel and is in
// no release. It uses the panel's own loader, so what is shown here is what the panel would get.
import type { ITerminalOptions } from '../../src/lib/terminal/xterm';

const load = () => import('../../src/lib/terminal/xterm');

async function open(options: ITerminalOptions = {}, width = 640) {
	const { Terminal, FitAddon } = await load();
	const box = document.createElement('div');
	// CSSOM, which style-src 'self' allows.
	box.style.width = `${width}px`;
	box.style.height = '320px';
	document.getElementById('terminals')!.append(box);
	const term = new Terminal(options);
	const fit = new FitAddon();
	term.loadAddon(fit);
	term.open(box);
	fit.fit();
	return {
		term,
		write: (data: string) => new Promise<void>((done) => term.write(data, done)),
		resize(to: number) {
			box.style.width = `${to}px`;
			fit.fit();
		},
		close() {
			term.dispose();
			box.remove();
		}
	};
}

export type Proof = typeof open;
Object.assign(window, { openTerminal: open });
