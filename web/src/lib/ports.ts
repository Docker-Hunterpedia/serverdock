// Public ports and database access from outside (plan 0043 D): the words both screens use. The server's own reasons are
// shown as they are; only a state gets a word and a mark here.
import type { components } from './api-types';
import type { Mark } from './mark';

export type Port = components['schemas']['PortsListOutput']['ports'][number];
export type PortChange = components['schemas']['PortsSetOutput'];

const STATES: Record<string, Mark> = {
	open: { symbol: '●', word: 'Open' },
	closed: { icon: 'warn', word: 'Closed' },
	held: { symbol: '◆', word: 'Held' },
	checking: { symbol: '…', word: 'Checking' },
	unknown: { symbol: '◌', word: 'Unknown' }
};
export const portMark = (state: string) => STATES[state] ?? STATES.unknown;

export const portName = (p: { proto: string; public_port: number }) => `${p.proto.toUpperCase()} ${p.public_port}`;
export const whoMayConnect = (p: { public: boolean; allow: string[] }) => (p.public ? 'Everyone on the internet' : p.allow.join(', '));
/** One address or range per line; commas and spaces separate too. */
export const linesOf = (text: string) => text.split(/[\s,]+/).filter(Boolean);
export const portNumber = (t: string, min = 1) => (/^\d+$/.test(t.trim()) && +t >= min && +t <= 65535 ? +t : undefined);

/** A range as its first and last address; undefined for text that is not read here (the server checks everything). */
function span(text: string): { v6: boolean; bits: number; first: bigint; last: bigint } | undefined {
	const [address, length, extra] = text.split('/');
	const v6 = address.includes(':');
	const size = v6 ? 128 : 32;
	const width = v6 ? 16 : 8;
	let parts: number[];
	if (v6) {
		const [head, tail] = address.split('::').map((s) => (s ? s.split(':') : []));
		parts = [...head, ...(tail ? [...Array(Math.max(0, 8 - head.length - tail.length)).fill('0'), ...tail] : [])].map((p) => (/^[0-9a-f]{1,4}$/i.test(p) ? parseInt(p, 16) : NaN));
	} else parts = address.split('.').map((p) => (/^\d{1,3}$/.test(p) && +p < 256 ? +p : NaN));
	const bits = length === undefined ? size : /^\d{1,3}$/.test(length) ? +length : NaN;
	if (extra !== undefined || parts.length !== size / width || parts.some(Number.isNaN) || !(bits <= size)) return;
	const value = parts.reduce((n, p) => (n << BigInt(width)) | BigInt(p), 0n);
	const host = (1n << BigInt(size - bits)) - 1n;
	return { v6, bits, first: value & ~host, last: value | host };
}

/** Whether the list is everyone in other words: a range of everything, or ranges that add up to it. */
export function isEveryone(list: string[]): boolean {
	return [false, true].some((v6) => {
		let next = 0n; // the lowest address not yet covered
		for (const r of list.map(span).filter((r) => r?.v6 === v6).sort((a, b) => (a!.first < b!.first ? -1 : a!.first > b!.first ? 1 : 0))) {
			if (r!.first > next) break;
			if (r!.last >= next) next = r!.last + 1n;
		}
		return next === 1n << BigInt(v6 ? 128 : 32);
	});
}

/** Ranges wider than /8 (IPv6: /16). */
export const wideRanges = (list: string[]) => list.filter((t) => {
	const r = span(t);
	return !!r && r.bits < (r.v6 ? 16 : 8);
});

/** What became of a change: "open" only on the server's word. */
export function changeWords(out: PortChange): string {
	const name = portName(out.port);
	if (!out.applied) return `${name}: ${out.notice || 'saved, but the server has not confirmed it'}.`;
	const reason = out.port.reason ? `: ${out.port.reason}` : '';
	return `${name} is saved. It is ${portMark(out.port.state).word.toLowerCase()}${reason}.`;
}
