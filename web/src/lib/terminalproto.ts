// The terminal's messages (plan 0047), the same types as internal/agentops: one binary message, its first byte the type.
// Nothing here imports xterm.js at run time: the page loads that only when a terminal is opened.
import type { Terminal } from './terminal/xterm';

export const DATA = 1;
export const ANSWER = 2;
export const RESIZE = 3;
export const ACK = 4;
export const END = 5;
export const NOTICE = 7;
/** The socket's first message: the attach key that opened the terminal (never in the address, which a proxy may log). */
export const ATTACH = 8;

/** The most one message carries; a paste is split. */
export const MAX_PAYLOAD = 16 * 1024;

export function frame(type: number, payload: Uint8Array = new Uint8Array()): Uint8Array<ArrayBuffer> {
	const out = new Uint8Array(1 + payload.length);
	out[0] = type;
	out.set(payload, 1);
	return out;
}

/** What was typed or pasted as data messages of at most MAX_PAYLOAD bytes each. */
export function dataFrames(text: string): Uint8Array<ArrayBuffer>[] {
	const bytes = new TextEncoder().encode(text);
	const out: Uint8Array<ArrayBuffer>[] = [];
	for (let i = 0; i < bytes.length; i += MAX_PAYLOAD) out.push(frame(DATA, bytes.subarray(i, i + MAX_PAYLOAD)));
	return out;
}

export function ackFrame(taken: number): Uint8Array<ArrayBuffer> {
	const p = new Uint8Array(4);
	new DataView(p.buffer).setUint32(0, taken);
	return frame(ACK, p);
}

export function sizeFrame(cols: number, rows: number): Uint8Array<ArrayBuffer> {
	const p = new Uint8Array(4);
	const view = new DataView(p.buffer);
	view.setUint16(0, Math.min(500, Math.max(2, cols)));
	view.setUint16(2, Math.min(200, Math.max(2, rows)));
	return frame(RESIZE, p);
}

export type End = { reason: string; message?: string; may_still_run: boolean };
export type Notice = { warning: string; seconds: number };

const inMinutes = (s: number) => (s >= 90 ? `${Math.round(s / 60)} minutes` : s >= 45 ? '1 minute' : `${s} seconds`);

export function noticeText(n: Notice): string {
	switch (n.warning) {
		case 'idle':
			return `Nothing was typed for a while: the terminal ends in ${inMinutes(n.seconds)}.`;
		case 'limit':
			return `The terminal ends in ${inMinutes(n.seconds)}.`;
		case 'input_dropped':
			return 'The program is not taking input: some of what you typed or pasted was not delivered.';
	}
	return '';
}

export function endText(e: End): string {
	switch (e.reason) {
		case 'closed':
			return 'You ended the terminal.';
		case 'exited':
			return 'The shell exited.';
		case 'idle':
			return 'It ended because nothing was typed for too long.';
		case 'time_limit':
			return 'It ended because it reached the longest a terminal runs.';
		case 'signed_out':
			return 'It ended because your sign-in or your role changed.';
		case 'ended_by_admin':
			return 'An administrator ended it.';
		case 'container_stopped':
			return 'The container was stopped, restarted or replaced by a new deploy.';
		case 'not_opened':
			return 'The terminal could not be opened.';
		case 'panel_restarted':
			return 'ServerDock restarted.';
		case 'failed':
			return e.message || 'The terminal failed.';
	}
	return 'The connection was lost.';
}

/** This long without a word from the server, which speaks every 30 seconds, and the connection is lost. */
export const SILENT_MS = 90_000;

/** The most one paste may hold: what the server keeps for a program that has not read it yet. */
export const MAX_PASTE = 64 * 1024;
export const TOO_MUCH = 'That is too much to paste at once: at most 64 KB. Nothing was pasted.';

/** Said instead of nothing when it could not be confirmed that the shell is gone. */
export const MAY_STILL_RUN = 'A process may still run in the container. Restart the app to be sure. Programs started as another user may go on.';

/**
 * A program can ask the terminal questions, and xterm.js answers them the way it sends keys. So the page's handlers run
 * first: the three answers full-screen programs need are sent as answers, which the server never counts as typing, and
 * every other question is swallowed. Titles, links, window commands and the clipboard do nothing.
 */
export function guardQueries(term: Terminal, answer: (text: string) => void) {
	const p = term.parser;
	const first = (params: (number | number[])[]) => (typeof params[0] === 'number' ? params[0] : 0);
	const swallow = () => true;
	p.registerCsiHandler({ final: 'n' }, (params) => {
		if (first(params) === 5) answer('\x1b[0n');
		if (first(params) === 6) answer(`\x1b[${term.buffer.active.cursorY + 1};${term.buffer.active.cursorX + 1}R`);
		return true;
	});
	p.registerCsiHandler({ final: 'c' }, (params) => {
		if (first(params) === 0) answer('\x1b[?1;2c');
		return true;
	});
	for (const id of [{ prefix: '?', final: 'n' }, { prefix: '>', final: 'c' }, { prefix: '=', final: 'c' }, { intermediates: '$', final: 'p' }, { prefix: '?', intermediates: '$', final: 'p' }, { final: 't' }])
		p.registerCsiHandler(id, swallow);
	p.registerDcsHandler({ intermediates: '$', final: 'q' }, swallow);
	for (const osc of [4, 10, 11, 12, 52]) p.registerOscHandler(osc, swallow);
}

/**
 * Text that arrived by any way but a single key press (a paste, a drop, a phone keyboard's clipboard bar, dictation)
 * without its control characters, tab and line breaks apart: one of them can end a bracketed paste early and another
 * run the line, without anybody having pressed Enter.
 */
export const cleanText = (text: string) => text.replace(/[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f]/g, '');

// What one key, or the mouse, sends: one character, ESC and one more (Alt), one of the sequences of the special keys, or
// arrows in a row (a click with Alt moves the cursor so).
export const isKeyPress = (data: string) =>
	data.length === 1 || /^(?:\x1b[[O][ABCD])+$/.test(data) || /^\x1b(?:[\s\S]|\[[0-9;<>?]*[A-Za-z~]|O[0-9;]*[A-Za-z]|\[M[\s\S]{3})$/.test(data);

/** Focus reports are not typing. */
export const isFocusReport = (data: string) => data === '\x1b[I' || data === '\x1b[O';
