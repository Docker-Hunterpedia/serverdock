// The server's firewall as the page shows it (plan 0050): the rules in words, and Keep, which is sent again on a new
// connection until the server took it or the change went back.
import { ApiError, runAction } from '../api';
import type { components } from '../api-types';
import { limited } from './keep';

export type Firewall = components['schemas']['HostFirewallOutput'];
export type FwPort = Firewall['ports'][number];
export type FwSet = { on: boolean; ssh: string; addresses: string[]; keep: string[]; replace_ufw?: boolean; ufw_seen?: string; ufw_wider?: string[]; ufw_lost?: number };

export const readFirewall = (signal: AbortSignal) => runAction<Firewall>('host.firewall', {}, limited(signal));
export const goBackFirewall = (id: string, signal: AbortSignal) => runAction('host.firewall_back', { id }, limited(signal));

export const portName = (p: { proto: string; port: number }) => `${p.proto}/${p.port}`;
export const addressList = (text: string) => text.split(/[\s,]+/).filter(Boolean);

/** What a port is, in words; a program's own name proves nothing and is shown as text. */
export function portWords(p: FwPort): { title: string; detail: string } {
	if (p.app) return { title: p.app.service, detail: p.app.database ? 'Database access from outside' : 'Public port of this app' };
	switch (p.owner) {
		case 'ssh':
			return { title: 'SSH', detail: '' };
		case 'serverdock':
			if (p.port === 80 && p.proto === 'tcp') return { title: 'Websites', detail: 'ServerDock’s proxy' };
			if (p.port === 443 && p.proto === 'tcp') return { title: 'Websites, encrypted', detail: 'ServerDock’s proxy' };
			return { title: 'ServerDock', detail: 'ServerDock’s own port' };
		case 'docker':
			return { title: 'Docker', detail: 'A port Docker passes on to a container' };
		case 'wireguard':
			return { title: 'WireGuard', detail: 'VPN' };
		default:
			return { title: p.name || 'The server’s kernel', detail: 'Another program' };
	}
}

/** The rules of a choice, in plain lines. */
export function ruleLines(f: Firewall, next: FwSet): string[] {
	if (!next.on) return ['firewall off'];
	const out: string[] = [];
	for (const p of f.ssh_ports) {
		if (next.ssh === 'these') for (const a of next.addresses) out.push(`allow  ${p}/tcp  from ${a}  (SSH)`);
		else out.push(`allow  ${p}/tcp  from anywhere  (SSH)`);
	}
	const seen = new Set<string>();
	for (const p of f.ports) {
		if (p.owner !== 'serverdock' && p.owner !== 'docker' && p.owner !== 'wireguard') continue;
		seen.add(portName(p));
		out.push(`allow  ${portName(p)}  from anywhere  (${portWords(p).title})`);
	}
	for (const n of ['tcp/80', 'tcp/443']) if (!seen.has(n)) out.push(`allow  ${n}  from anywhere  (web)`);
	for (const n of next.keep) out.push(`allow  ${n}  from anywhere  (kept open)`);
	out.push('allow  this server itself, its containers and your VPN', 'allow  ping, and answers to what the server asked for', 'deny   everything else coming in', 'allow  everything going out');
	return out;
}

/** What listens and would be closed by turning this on. */
export const closing = (f: Firewall, keep: string[]) => f.ports.filter((p) => p.owner === 'other' && !keep.includes(portName(p)));

const TRIES = 20;

/**
 * Keep, sent again while the connection is older than the new rules (the server closes it, so the next one is new), while
 * the server is busy, or when nothing answered.
 */
export async function keepChange(id: string, signal: AbortSignal, stillWaiting: () => boolean, pause = 1000): Promise<string> {
	for (let i = 1; ; i++) {
		try {
			return (await runAction<{ done: boolean; message?: string }>('host.firewall_keep', { id }, limited(signal))).message ?? '';
		} catch (e) {
			const again = e instanceof ApiError && (e.code === 'keep_retry' || e.code === 'rate_limited' || e.code === 'network');
			if (!again || i >= TRIES || !stillWaiting()) throw e;
			await new Promise((res) => setTimeout(res, pause));
		}
	}
}
