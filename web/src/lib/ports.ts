// Public ports and database access from outside (plan 0043 D): the words both screens use. The server's own reasons are
// shown as they are; only a state gets a word and a mark here.
import type { components } from './api-types';
import type { Mark } from './mark';

export type Port = components['schemas']['PortsListOutput']['ports'][number];
export type PortChange = { port: Port; applied: boolean; notice?: string };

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

/** What became of a change: "open" only on the server's word. */
export function changeWords(out: PortChange): string {
	const name = portName(out.port);
	if (!out.applied) return `${name}: ${out.notice || 'saved, but the server has not confirmed it'}.`;
	const reason = out.port.reason ? `: ${out.port.reason}` : '';
	return `${name} is saved. It is ${portMark(out.port.state).word.toLowerCase()}${reason}.`;
}
