// ShieldDock in the panel (plan 0015 P1-4): the Overview card and the ShieldDock page.
// Everything the server sends is shown as text, never as HTML.
import { runAction } from './api';
import type { components } from './api-types';
import { checkState } from './labels';
import { absolute } from './time';
import type { Mark } from './mark';

type Schemas = components['schemas'];
export type ShieldStatus = Schemas['ShieldStatusOutput'];
export type HostCheck = ShieldStatus['checks'][number];
export type ShieldAlert = ShieldStatus['alerts'][number];
export type AccessGet = Schemas['AccessGetOutput'];
export type AccessEntry = AccessGet['active'][number];
export type AccessSet = Schemas['AccessSetOutput'];
export type Warning = Schemas['AccessCheckOutput']['warnings'][number];

export const DOCS = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/shielddock.md';

export const getShield = (signal?: AbortSignal) => runAction<ShieldStatus>('shield.status', {}, signal);
export const getAccess = (signal?: AbortSignal) => runAction<AccessGet>('access.get', {}, signal);
type Entries = { cidr: string; label?: string }[];
export const checkAccess = (entries: Entries) => runAction<Schemas['AccessCheckOutput']>('access.check', { entries });
export const setAccess = (entries: Entries, ack?: boolean) => runAction<AccessSet>('access.set', ack ? { entries, ack_warnings: true } : { entries });
export const confirmAccess = (cidrs: string[]) => runAction<{ active: AccessEntry[] }>('access.confirm', { cidrs });
export const disableAccess = () => runAction<{ removed: number }>('access.disable', {});
export const setHooksStrict = (strict: boolean) => runAction<Schemas['AccessSetHooksOutput']>('access.set_hooks', { strict });

/** The glyph and word of a check state (unknown for anything else). */
export { checkState };

const COMMANDS = /(sudo serverdock doctor|sudo -u serverdock serverdock access reset --data \/var\/lib\/serverdock|sudo apt upgrade|sudo reboot|sudo serverdock host-updates enable|sudo serverdock upgrade|apt list --upgradable|sudo ss -tlnp)/;
/** A text in pieces: the commands in it are shown as code. */
export const withCommands = (text: string): { text: string; code: boolean }[] => text.split(COMMANDS).map((t, i) => ({ text: t, code: i % 2 === 1 })).filter((p) => p.text !== '');

/** The guide link has this text everywhere it is shown. */
export const GUIDE_TEXT = 'How to update the server safely (opens the website)';

/** Only an https link from the server is ever used. */
export const safeDocs = (u: string | undefined): string | undefined => (u && u.startsWith('https://') ? u : undefined);

/** How a check got its answer, in words. */
export function sourceText(c: HostCheck): string {
	if (c.source === 'doctor') return c.checked_at ? `From sudo serverdock doctor, ${clock(c.checked_at)}` : 'From sudo serverdock doctor';
	return 'Read by ServerDock just now';
}

/** "2026-12-10 09:00 UTC" for an RFC 3339 time; the input itself when it does not parse. */
export function clock(iso: string): string {
	const a = absolute(iso);
	return a === 'unknown' ? iso : a;
}

/** The summary line of the Overview card. */
export function summary(s: ShieldStatus): Mark & { text: string } {
	const bad = s.checks.filter((c) => c.state === 'warning' || c.state === 'problem').length;
	const unknown = s.checks.filter((c) => c.state !== 'ok' && c.state !== 'warning' && c.state !== 'problem').length;
	if (bad > 0) return { ...checkState('warning'), text: `${bad} of ${s.checks.length} host checks ${bad === 1 ? 'needs' : 'need'} attention.` };
	if (unknown > 0) return { ...checkState('unknown'), text: `${unknown} of ${s.checks.length} host checks could not be read.` };
	return { ...checkState('ok'), text: `All ${s.checks.length} host checks are OK.` };
}

/** Where an open alert came from, in words. */
const SOURCES: Record<string, string> = { host_check: 'Host check', sign_in_surge: 'Failed sign-ins', allowlist_reverted: 'Allowlist reverted', allowlist_reset: 'Allowlist reset', protection_weakened: 'Protection weakened' };

/** The honest state lines of the ShieldDock page (plan 0018 E7, Phase 1): each a glyph and a word, never "working" when it is not. */
export function stateLines(s: ShieldStatus): (Omit<Mark, 'word'> & { text: string })[] {
	const a = s.access;
	const out: (Omit<Mark, 'word'> & { text: string })[] = [
		a.unreadable
			? { symbol: '✕', text: 'Unreadable: only an SSH tunnel reaches the panel.' }
			: a.pending
				? { symbol: '◆', text: `On trial until ${a.deadline ? clock(a.deadline) : 'its deadline'}: reverts unless kept.` }
				: a.enabled
					? { symbol: '●', text: `On: ${a.entries} ${a.entries === 1 ? 'address range' : 'address ranges'} may reach the panel.` }
					: { symbol: '○', text: 'Off: every address can reach the sign-in page.' }
	];
	if (!s.alerts_delivered) out.push({ icon: 'warn', text: 'Alerts show here only: no notification channel is set up.' });
	if (s.app_protection === 'not_available') out.push({ symbol: '○', text: 'App protection: not available yet; ShieldDock does not filter app traffic.' });
	else if (s.app_protection === 'off') out.push({ symbol: '○', text: 'App protection: no app is protected.' });
	else if (s.app_protection === 'on') out.push({ symbol: '●', text: 'App protection: on, confirmed by the servers.' });
	else out.push({ icon: 'warn', text: 'App protection: some protection is not enforced. See App protection.' });
	for (const x of s.alerts) out.push({ icon: x.needs_action ? 'warn' : 'ok', text: `${SOURCES[x.source] ?? x.source}: ${x.title}${x.needs_action ? '' : ' (handled)'}` });
	return out;
}

/** One line per entry the admin types: "203.0.113.7 office" (address, then an optional label). */
export function parseEntries(text: string): { entries: { cidr: string; label?: string }[]; error?: string } {
	const entries: { cidr: string; label?: string }[] = [];
	for (const raw of text.split('\n')) {
		const line = raw.trim();
		if (!line) continue;
		const [cidr, ...rest] = line.split(/\s+/);
		const label = rest.join(' ');
		entries.push(label ? { cidr, label } : { cidr });
	}
	if (entries.length === 0) return { entries, error: 'Add at least one address.' };
	if (entries.length > 64) return { entries, error: 'At most 64 addresses.' };
	return { entries };
}

/** The list as the text box shows it. */
export const entriesText = (list: AccessEntry[]) => list.map((e) => (e.label ? `${e.cidr} ${e.label}` : e.cidr)).join('\n');

/** Seconds until an RFC 3339 deadline (never negative). */
export const secondsLeft = (iso: string | undefined, now = Date.now()) => (iso ? Math.max(0, Math.round((new Date(iso).getTime() - now) / 1000)) : 0);
