// Domains and HTTPS in the SPA (plan 0006 steps 12 and 13): the types of the domain and
// panel actions (docs/api/openapi.json), the state words with their symbols (word plus
// symbol, never colour alone), and the helpers the Domains pages, Settings and the
// Overview share. Every message the server sends (heading, what happened, what to do) is
// plain text from internal/domains/copy.go: the SPA renders it as text and never builds
// HTML from it.
import { runAction } from './api';
import { absolute as absoluteUTC } from './time';
import type { components } from './api-types';
import type { Mark } from './mark';
import { splitHeading } from './heading';
export { splitHeading, ERROR_CODES } from './heading';

type Schemas = components['schemas'];
export type Domain = Schemas['DomainsListOutput']['domains'][number];
export type DomainList = Schemas['DomainsListOutput'];
export type DomainMessage = NonNullable<Domain['message']>;
export type DnsCheck = Schemas['DomainsCheckOutput'];
export type DomainChange = Schemas['DomainsAddOutput'];
export type PanelStatus = Schemas['PanelStatusOutput'];
export type PanelSet = Schemas['PanelSetDomainOutput'];
export type KeepIPSet = Schemas['PanelSetKeepIpOutput'];
export type AcmeInfo = Schemas['AcmeGetOutput'];
export type AcmeSet = Schemas['AcmeSetOutput'];

export const DOMAINS_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/tree/main/docs';

export const listDomains = (service?: string, signal?: AbortSignal) => runAction<DomainList>('domains.list', service ? { service } : {}, signal);
export const checkDomain = (name: string, signal?: AbortSignal) => runAction<DnsCheck>('domains.check', { name }, signal);
export const panelStatus = (signal?: AbortSignal) => runAction<PanelStatus>('panel.status', {}, signal);
export const getAcme = (signal?: AbortSignal) => runAction<AcmeInfo>('acme.get', {}, signal);

export const domainPath = (service: string, name: string) => {
	const [project, svc] = service.split('/');
	return `/services/${encodeURIComponent(project)}/${encodeURIComponent(svc)}/domains/${encodeURIComponent(name)}`;
};
export const domainsPath = (service: string) => {
	const [project, svc] = service.split('/');
	return `/services/${encodeURIComponent(project)}/${encodeURIComponent(svc)}/domains`;
};

import { serverAddrs } from './domainflow.svelte';
export { serverAddrs };
export function rememberAddrs(r: DnsCheck) {
	if (r.server_addrs?.length) serverAddrs.list = r.server_addrs;
}

// ---- states ---------------------------------------------------------------------

const STATES: Record<string, Mark> = {
	secure: { symbol: '●', word: 'Secure' },
	setting_up: { symbol: '…', word: 'Setting up HTTPS' },
	test: { symbol: '◇', word: 'Test certificate' },
	not_public: { symbol: '◇', word: 'Not publicly trusted' },
	paused: { symbol: '⏸', word: 'Paused' },
	needs_action: { icon: 'warn', word: 'Needs action' },
	expired: { symbol: '✕', word: 'Expired' },
	unknown: { symbol: '◌', word: 'Unknown' }
};

/**
 * The check codes whose heading starts with the warning glyph: DNS is not ready, so a certificate request would fail.
 * Kept equal to internal/domaincheck (TestDNSNotReadyCodesMatchWeb).
 */
export const DNS_NOT_READY = ['dns_none', 'dns_nxdomain', 'dns_elsewhere', 'dns_aaaa_elsewhere', 'dns_private', 'caa_blocks', 'served_mismatch', 'byo_origin_not_proxied'];

/** The HTTPS state of a domain as a symbol and a word. The uploaded-certificate codes name themselves ("Expires in 14 days"). */
export function stateMark(d: Pick<Domain, 'state' | 'code' | 'message'>): Mark {
	if (d.message && (d.code === 'byo_waiting' || d.code === 'byo_expiring' || d.code === 'waits_for_ports')) return splitHeading(d.message.heading, d.message.code);
	return STATES[d.state] ?? STATES.unknown;
}

/** The reason a state has, as one short phrase, when it is not the state word itself. */
export function reasonWord(d: Domain): string {
	if (!d.message) return '';
	if (d.state === 'needs_action' || d.state === 'unknown') return splitHeading(d.message.heading).word;
	return '';
}

/** A name still waiting for its first certificate from Let's Encrypt (what the polling watches). An upload that waits for the user does not count. */
export const isSettingUp = (d: Domain) => d.state === 'setting_up' && d.code !== 'byo_waiting' && d.code !== 'waits_for_ports';

export const isPausedName = (d: Domain) => d.code === 'acme_paused' || d.code === 'acme_paused_untried' || d.code === 'acme_rate_limited' || d.code === 'acme_identifier_paused';

/** "Try again now" is offered on a paused name (and on one Let's Encrypt paused), only while it is available. */
export function retryAvailable(d: Domain, now = Date.now()): boolean {
	if (!isPausedName(d)) return false;
	if (!d.retry_available_at) return true;
	const t = Date.parse(d.retry_available_at);
	return Number.isNaN(t) || t <= now;
}

/** "Nothing." in copy.go reads "Nothing to do." in the UI (the mockups' build spec). */
export function todoText(todo: string): string {
	return todo.replace(/^Nothing\.(\s|$)/, 'Nothing to do.$1').trim();
}

/** A message as one string for the status region: the heading's words, what happened, the next step. */
export function messageText(m: DomainMessage): string {
	return `${splitHeading(m.heading).word}. ${m.happened.trim()} Next step: ${todoText(m.todo)}`;
}

/** The announcement for a Check DNS result. */
export function dnsAnnouncement(r: DnsCheck): string {
	return `${r.name}: ${messageText(r.message)}`;
}

/** What the "Certificate" column says. */
export function certificateText(d: Domain): { main: string; sub: string } {
	if (d.source === 'upload') {
		if (!d.certificate_id && d.site_certificate?.internal_ca) return { main: 'Internal CA', sub: 'Accepted only by devices with its root' };
		if (!d.certificate_id && d.site_certificate?.installed) return { main: 'Your own authority', sub: 'The key is on the server' };
		const has = !!d.sha256;
		return { main: 'Uploaded by you', sub: has ? (d.issuer ? `Issuer: ${d.issuer}` : '') : 'None uploaded yet' };
	}
	if (d.state === 'test') return { main: "Let's Encrypt staging", sub: 'Test certificate' };
	if (d.state === 'not_public') return { main: d.issuer || 'Another authority', sub: 'Not trusted by browsers' };
	if (d.state === 'secure') return { main: "Let's Encrypt", sub: 'Automatic, renews itself' };
	if (d.state === 'setting_up') return { main: "Let's Encrypt", sub: 'Automatic' };
	return { main: "Let's Encrypt", sub: 'Automatic, no certificate yet' };
}

/** The line under the state word in the list. */
export function stateSub(d: Domain): string {
	// A name that a wildcard's certificate serves, or will, says so under its state (plan 0045).
	if (d.message?.heading.endsWith('wildcard')) return splitHeading(d.message.heading).word;
	switch (d.state) {
		case 'setting_up':
			if (d.code === 'waits_for_ports') return 'Another panel holds them until the move is finished.';
			return d.code === 'byo_waiting' ? '' : "Asking Let's Encrypt for a certificate; this takes a few minutes.";
		case 'test':
			return 'Browsers will warn';
		case 'not_public':
			return d.issuer ? `Issuer: ${d.issuer}` : '';
		case 'paused':
			return d.paused_until ? `Tries again at ${absoluteUTC(d.paused_until)}` : '';
		case 'expired':
			return d.not_after ? `Expired ${absoluteUTC(d.not_after)}` : '';
		case 'needs_action':
		case 'unknown':
			return reasonWord(d);
		default:
			return d.code === 'byo_expiring' && d.not_after ? `Expires ${absoluteUTC(d.not_after)}` : '';
	}
}

/** "2026-12-02 14:20 UTC": the panel's one absolute-time format (lib/time.ts). */
export { absoluteUTC };

/** What the status region says when a domain changed state while the page was open. */
export function changeText(d: Domain): string {
	const mark = stateMark(d);
	if (d.state === 'secure' && !d.message) return `${d.name}: ${mark.word}. Let's Encrypt issued the certificate.`;
	if (d.message) return `${d.name}: ${splitHeading(d.message.heading).word}. ${d.message.happened.trim()}`;
	return `${d.name}: ${mark.word}.`;
}

/** The sentence the details page puts under "What this server serves". */
export function servesText(d: Domain, live: number | null | undefined, name: string): string {
	const what = d.source === 'upload' ? (d.sha256 ? 'the uploaded certificate' : 'no certificate yet (none is uploaded)') : d.state === 'test' ? "its Let's Encrypt test certificate" : d.sha256 ? "its Let's Encrypt certificate" : 'no certificate yet';
	const to = live ? `passes requests to ${name} (live deploy #${live})` : `passes requests to ${name} (it has no live deploy yet)`;
	return `${what.startsWith('no ') ? `For ${d.name} this server has ${what}` : `For ${d.name} this server sends ${what}`} and ${to}.`;
}

/** How the panel reaches the person: the address bar's own host (an IPv6 address keeps its brackets). */
export const onIPAddress = () => {
	const h = location.hostname;
	return /^\d{1,3}(\.\d{1,3}){3}$/.test(h) || h.includes(':') || h.startsWith('[');
};

/** KiB with one decimal, for the chosen-file and size messages. */
export const kib = (bytes: number) => `${(bytes / 1024).toFixed(1)} KiB`;

/** "an A record to 203.0.113.7 and, if you use IPv6, an AAAA record to 2001:db8::7" (words when no address has been learned yet). */
export function recordsHint(addrs: string[] = serverAddrs.list): string {
	const v4 = addrs.filter((a) => !a.includes(':'));
	const v6 = addrs.filter((a) => a.includes(':'));
	const a = v4.length ? v4.join(', ') : "this server's IPv4 address";
	const aaaa = v6.length ? v6.join(', ') : "this server's IPv6 address";
	return `an A record to ${a} and, if you use IPv6, an AAAA record to ${aaaa}`;
}

/** The message of a refused Check DNS (a rate limit is the common one). */
export function checkFailure(e: { status: number; code: string; message: string; retryAfter?: number }): string {
	if (e.code === 'rate_limited') return `Too many checks just now. Try again in ${e.retryAfter ?? 10} ${e.retryAfter === 1 ? 'second' : 'seconds'}.`;
	if (e.code === 'network') return 'Could not reach the server.';
	return e.message;
}
