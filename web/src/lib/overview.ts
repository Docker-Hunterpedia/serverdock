// The Overview's view models (plan 0016 D9, D10, D15 to D17; plan 0017 D4 to D7): what needs attention (computed once),
// the usage rings, the header and the facts with their unknown rules, Busiest services and the Recent activity labels.
// Pure functions, no I/O: every string from the server is rendered as text by the page.
import { runAction } from './api';
import type { components } from './api-types';
import { domainPath, splitHeading, type Domain, type DomainList, type PanelStatus } from './domains';
import { diskFix, hostFix, type Fix } from './fixes';
import type { HostStatus } from './hostupdates';
import { checkState, byLabel, deployWord, kindLabel, reasonLabel, statusWord } from './labels';
import { currentHref } from './settings';
import { attentionLinkText, attentionIcon, type Maintenance } from './maintenance';
import type { IconName } from './mark';
export { checkState };
import { severalMark } from './processes';
import { attentionChecks, attentionOf, deployPath, formatBytes, servicePath, stateInfo, DOCKER_N13_URL, type DockerInfo, type Service, type SystemCheck, type SystemChecks } from './services';
import type { Database } from './databases';
import type { ShieldStatus } from './shield';
import { needsAttention, serverPath, statusMark, type ServerRow } from './servers';

type Schemas = components['schemas'];
export type SystemHost = Schemas['SystemHostOutput'];
export type ActivityItem = Schemas['ActivityRecentOutput']['items'][number];

export const getHost = (signal?: AbortSignal) => runAction<SystemHost>('system.host', {}, signal);
export const getActivity = (signal?: AbortSignal) => runAction<Schemas['ActivityRecentOutput']>('activity.recent', {}, signal).then((r) => r.items);

// ---- times ------------------------------------------------------------------------------------------

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
/** "10:04 UTC", or "8 Dec, 10:04 UTC" when it is not from today ("8 Dec 2025, 10:04 UTC" from another year) (UTC days, like every time in the panel). Never "3 hours ago". */
export function clockText(iso: string, now: Date = new Date()): string {
	const d = new Date(iso);
	if (Number.isNaN(d.getTime())) return 'unknown time';
	const hm = d.toISOString().slice(11, 16) + ' UTC';
	if (d.toISOString().slice(0, 10) === now.toISOString().slice(0, 10)) return hm;
	const year = d.getUTCFullYear() === now.getUTCFullYear() ? '' : ` ${d.getUTCFullYear()}`;
	return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}${year}, ${hm}`;
}

// ---- Needs attention (D10) ----------------------------------------------------------------------------

export type Entry = {
	key: string;
	kind: 'service' | 'docker' | 'engine' | 'check' | 'shield' | 'exposure' | 'domain' | 'proxy' | 'panel' | 'maintenance' | 'server';
	symbol?: string;
	icon?: IconName;
	text: string;
	service?: Service;
	check?: SystemCheck;
	domain?: Domain;
	href?: string;
	hrefText?: string;
	replace?: boolean;
	/** The link leaves the panel (opens in a new tab). */
	external?: boolean;
	/** The button of the panel page that fixes it, or why there is none (lib/fixes.ts). */
	fix?: Fix;
	/** A how-to guide (https) shown after the link. */
	guide?: string;
	/** The symbol is hidden from a screen reader, so a "Warning" is said for it. */
	warning?: boolean;
	/** A notice (the server sent severity info): the only kind that can be dismissed, with this key (plan 0020 D7). */
	notice?: boolean;
	dismissKey?: string;
};

/** At most n characters, cut at a word, with an ellipsis when something was left out. */
function shorten(s: string, n: number): string {
	if (s.length <= n) return s;
	const cut = s.slice(0, n);
	return cut.slice(0, Math.max(cut.lastIndexOf(' '), n / 2)).trimEnd() + '…';
}

const rank = (d: Domain) => (d.state === 'expired' ? 0 : d.code === 'byo_expiring' && d.state === 'needs_action' ? 1 : d.state === 'needs_action' ? 2 : d.state === 'paused' ? 3 : 4);

function domainEntries(list: DomainList | undefined): Entry[] {
	const out: { r: number; days: number; e: Entry }[] = [];
	for (const d of list?.domains ?? []) {
		const worry = d.state === 'needs_action' || d.state === 'paused' || d.state === 'expired' || (d.state === 'secure' && d.code === 'byo_expiring');
		if (!worry || !d.message) continue;
		const m = splitHeading(d.message.heading, d.message.code);
		const mark = d.state === 'secure' ? { symbol: '◇' } : { symbol: m.symbol, icon: m.icon };
		out.push({ r: rank(d), days: d.days_left ?? 999, e: { key: `domain:${d.name}`, kind: 'domain', ...mark, domain: d, text: `${d.name}: ${m.word}. ${d.message.happened.trim()}`, replace: d.source === 'upload' } });
	}
	return out.sort((a, b) => a.r - b.r || a.days - b.days).map((x) => x.e);
}

function panelEntries(p: PanelStatus | undefined): Entry[] {
	const out: Entry[] = [];
	if (!p) return out;
	if (p.domain && !p.trusted && (p.state === 'needs_action' || p.state === 'paused') && p.message) {
		const m = splitHeading(p.message.heading, p.message.code);
		out.push({ key: 'panel', kind: 'panel', symbol: m.symbol, icon: m.icon, text: `${p.domain} (the panel's own certificate): ${m.word}. ${p.message.happened.trim()} The IP address keeps working.`, href: '/settings/panel', hrefText: 'Open Panel address' });
	}
	if (p.checklist?.pending) out.push({ key: 'checklist', kind: 'panel', symbol: '◆', text: `Your sign-in was set up over a self-signed connection, which someone on the network could have watched. Set it up again at https://${p.checklist.domain}.`, href: '/settings/security', hrefText: 'Open the checklist' });
	if (p.domain && p.trusted && p.keep_ip) out.push({ key: 'keepip', kind: 'panel', symbol: '◇', text: 'Panel on the IP address: The IP address still opens the panel, because "Keep the panel working on the IP address" is on. Turn it off to send it to the domain.', href: '/settings/panel', hrefText: 'Open Panel address' });
	return out;
}

export type AttentionInput = {
	services?: Service[];
	docker?: DockerInfo;
	checks?: SystemChecks;
	/** The number of other containers that publish ports on this server's address. */
	exposed?: number;
	domains?: DomainList;
	panel?: PanelStatus;
	/** State backups and the self-update (plan 0010): the server words each item. */
	maintenance?: Maintenance;
	/** ShieldDock's checks and open alerts (plan 0017 D7). */
	shield?: ShieldStatus;
	/** host.updates_status, read only when an updates or restart warning shows; undefined when it could not be read. */
	host?: HostStatus;
	/** The servers (plan 0031): one entry per server that needs attention. */
	servers?: ServerRow[];
	/** How many change requests of AI clients wait for a decision (plan 0038). */
	requests?: number;
};

/**
 * Everything that needs attention, in one list (the card shows it if and only if it is not empty; Refresh's status
 * counts it). The clock is never here (it stays in Server checks on ShieldDock), and neither is "a courtesy check could not be read":
 * that is said in the card of the thing that failed.
 */
export function attentionEntries(i: AttentionInput): Entry[] {
	const out: Entry[] = [];
	// A service on a server that is not connected has one entry for the server, not one per service (its state is not current).
	const listed = new Set((i.servers ?? []).filter(needsAttention).map((x) => x.name));
	for (const s of i.services ?? []) if (!s.server_status || s.server_status === 'connected' || !listed.has(s.server)) for (const it of attentionOf(s)) {
		// A failed deploy's row opens that deploy.
		const link = it.link ?? (it.text.startsWith('Last deploy #') ? { href: `${servicePath(s)}/deploys/${s.last_deploy!.number}`, text: 'Open the deploy' } : undefined);
		out.push({ key: `service:${s.service}:${it.text}`, kind: 'service', symbol: it.symbol, icon: it.icon, text: it.text, service: s, ...(link ? { href: link.href, hrefText: link.text } : {}) });
	}
	if (i.docker?.changed && i.docker.engine) {
		out.push({ key: 'docker', kind: 'docker', symbol: '◆', text: `Docker changed from ${i.docker.acknowledged || 'an earlier version'} to ${i.docker.engine} since you last acknowledged it. Check that your services still run as expected.` });
	}
	for (const c of attentionChecks(i.checks)) {
		const w = checkState(c.state);
		const fix = diskFix(c);
		out.push({ key: `check:${c.id}`, kind: 'check', symbol: w.symbol, icon: w.icon, text: `${w.word}: ${c.title}.`, check: c, fix, ...(fix ? {} : { href: `/shield#check-${c.id}`, hrefText: 'See the check on ShieldDock' }) });
	}
	if (i.docker?.pre_28) {
		out.push({ key: 'pre28', kind: 'engine', symbol: '◆', text: `Docker${i.docker.engine ? ` ${i.docker.engine}` : ''} is older than 28: other machines on your network may reach app ports directly.`, href: DOCKER_N13_URL, hrefText: 'Read about this (opens GitHub)', external: true });
	}
	const listedChecks = new Set<string>();
	for (const c of i.shield?.checks ?? []) {
		if (c.state !== 'warning' && c.state !== 'problem') continue;
		listedChecks.add(c.id);
		const w = checkState(c.state);
		const fix = hostFix(c, i.host);
		// A warning with its own fix says what is wrong; the others point at ShieldDock.
		const said = fix || c.id === 'restart-needed';
		out.push({ key: `shield:${c.id}`, kind: 'shield', symbol: w.symbol, icon: w.icon, text: said ? `${c.title}: ${shorten(c.detail, 160)}` : `${w.word}: ${c.title}.`, warning: !!said, fix, ...(fix ? {} : { href: '/shield', hrefText: 'Open ShieldDock' }), guide: said && c.guide?.startsWith('https://') ? c.guide : undefined });
	}
	// The alert of a check that is listed here is the same problem: it is not counted again.
	const open = i.shield?.alerts.filter((a) => a.needs_action && !(a.source === 'host_check' && listedChecks.has(a.key))).length ?? 0;
	if (open > 0) out.push({ key: 'shield-alerts', kind: 'shield', icon: 'warn', text: `${open} open ShieldDock ${open === 1 ? 'alert' : 'alerts'}.`, href: '/shield', hrefText: 'Open ShieldDock' });
	if (i.requests) out.push({ key: 'requests', kind: 'panel', symbol: '◆', text: `${i.requests} change ${i.requests === 1 ? 'request' : 'requests'} from an AI client ${i.requests === 1 ? 'waits' : 'wait'} for your decision.`, href: '/changes', hrefText: 'Open Change requests' });
	if ((i.exposed ?? 0) > 0) {
		out.push({ key: 'exposure', kind: 'exposure', icon: 'warn', text: `${i.exposed} ${i.exposed === 1 ? 'container publishes a port' : 'containers publish ports'} on this server's address, and a service there that uses HTTPS could receive your panel sign-in cookie.`, href: '/shield#exposure-row', hrefText: 'See the exposure row on ShieldDock' });
	}
	for (const sv of i.servers ?? []) {
		if (!needsAttention(sv)) continue;
		const m = statusMark(sv.status);
		const why = sv.attention ? `: ${sv.attention}` : sv.status === 'offline' ? ': not connected, so nothing can be deployed or changed on it' : sv.status === 'too_old' ? ': its agent needs an upgrade' : '';
		const text = sv.status === 'revoked' ? `Server ${sv.name} was revoked: its apps keep running unmanaged` : sv.status === 'syncing' ? `Server ${sv.name} is being checked: its services' state is not current` : `Server ${sv.name} is ${m.word.toLowerCase()}${why}`;
		out.push({ key: `server:${sv.name}`, kind: 'server', symbol: m.symbol, icon: m.icon, text, href: serverPath(sv.name), hrefText: `Open ${sv.name}` });
	}
	out.push(...domainEntries(i.domains));
	const proxy = i.domains?.config_error || i.domains?.boot_error || '';
	if (proxy) {
		out.push({ key: 'proxy', kind: 'proxy', icon: 'error', text: `Proxy configuration: The proxy couldn't apply the latest configuration: ${proxy}. Apps keep serving with the previous configuration; new domains and changes wait.`, href: i.domains?.domains[0] ? `/services/${i.domains.domains[0].service}/domains` : '/services', hrefText: 'Open Domains' });
	}
	out.push(...panelEntries(i.panel));
	for (const a of i.maintenance?.attention ?? []) {
		// A server can send "/" for a port and nothing for IPv6: the nearest page then.
		const link = a.link === '/' && a.code.startsWith('port_') ? '/services' : a.link === '/' && a.code === 'database_unchecked' ? '/databases' : !a.link && a.code === 'app_ipv6' ? '/servers/local' : a.link;
		// The text is part of the key: there is one line per port that could not be opened.
		out.push({ key: `maintenance:${a.code}:${a.text}`, kind: 'maintenance', icon: attentionIcon(a), text: a.text, href: currentHref(link), hrefText: attentionLinkText({ ...a, link }), notice: a.severity === 'info' && !!a.dismiss_key, dismissKey: a.severity === 'info' ? a.dismiss_key : undefined });
	}
	return out;
}

// ---- Server usage: the rings, the header and the facts strip (plan 0017 D4 to D6) ---------------------

/** From this share of a ring's total, it says "High" in words and draws a thicker arc (never colour alone). */
export const HIGH = 90;
const GIB = 1024 ** 3;
const gib = (n: number) => (n / GIB).toFixed(1);
const num = (n: number | null | undefined): n is number => typeof n === 'number' && Number.isFinite(n);
const pair = (a: number | null | undefined, b: number | null | undefined): a is number => num(a) && num(b) && a > 0 && b >= 0 && b <= a;

export type Ring = {
	key: string;
	/** The heading. */
	name: string;
	/** The image's label: the whole reading in one sentence, ending ", high" at High. */
	label: string;
	/** Rounded percent of the total, or undefined when unknown or not applicable (no swap). */
	pct?: number;
	high: boolean;
	unknown: boolean;
	value: string;
	note: string;
	note2?: string;
};

const ringOf = (key: string, name: string, title: string, raw: number | undefined, value: string, note: string, why: string, window = ''): Ring => {
	if (raw === undefined) return { key, name, label: `${title}: unknown`, high: false, unknown: true, value, note: why };
	const pct = Math.round(raw);
	const high = pct >= HIGH;
	return { key, name, label: `${title}: ${pct} percent used${window}${high ? ', high' : ''}`, pct, high, unknown: false, value, note };
};

/** The four rings. A field that is absent is unknown, never 0; `host` is undefined when system.host failed. */
export function ringsOf(host: SystemHost | undefined): Ring[] {
	const h: Partial<SystemHost> = host ?? {};
	const failed = 'Could not read the host details.';
	const win = num(h.cpu_window_ms) ? Math.round(h.cpu_window_ms / 1000) : 0;
	const cpuOk = num(h.cpu_used_pct) && win > 0;
	const load = h.load_avg?.length === 3 && h.load_avg.every(num) ? h.load_avg.map((x) => x.toFixed(2)).join(' · ') : '';
	const cores = num(h.cpu_count) && h.cpu_count > 0 ? `${h.cpu_count} ${h.cpu_count === 1 ? 'core' : 'cores'}` : '';
	const cpu = ringOf('cpu', 'CPU', 'CPU', cpuOk ? h.cpu_used_pct! : undefined, cores, load ? `Load ${load}` : '', host ? 'Not measured yet (ready 15 s after start) or could not be read.' : failed, `, average over ${win} s`);
	if (cpuOk) cpu.note2 = `average over ${win} s`;

	const usage = (key: string, name: string, title: string, total: number | null | undefined, free: number | null | undefined, rest: string, why: string): Ring => {
		const ok = pair(total, free);
		const used = ok ? total! - free! : 0;
		return ringOf(key, name, title, ok ? (used / total!) * 100 : undefined, ok ? `${gib(used)} of ${gib(total!)} GiB` : '', ok ? rest.replace('#', gib(free!)) : '', host ? why : failed);
	};
	const memory = usage('memory', 'Memory', 'Memory', h.mem_total_bytes, h.mem_available_bytes, '# GiB available', 'This system does not report its memory to ServerDock.');
	const dring = usage('disk', 'Disk', "Disk holding ServerDock's data", h.disk_total_bytes, h.disk_free_bytes, '# GiB free', "The size of the disk holding ServerDock's data could not be read.");
	const swap = h.swap_total_bytes === 0 ? { key: 'swap', name: 'Swap', label: 'Swap: no swap set up', high: false, unknown: false, value: '', note: 'No swap set up' } : usage('swap', 'Swap', 'Swap', h.swap_total_bytes, h.swap_free_bytes, '', 'This system does not report its swap to ServerDock.');
	return [cpu, memory, dring, swap];
}

/** "3 d 4 h" (long: "3 days 4 h"), "5 h 12 min", "7 min", "under a minute". */
export function uptimeText(sec: number, long = false): string {
	const m = Math.floor(sec / 60);
	const d = Math.floor(m / 1440);
	const h = Math.floor((m % 1440) / 60);
	if (d > 0) return `${d} ${long ? (d === 1 ? 'day' : 'days') : 'd'} ${h} h`;
	return h > 0 ? `${h} h ${m % 60} min` : `${m} min`;
}

/** "11 Mar", with the year when it is not the current one (UTC days, like every time in the panel). */
export function dateText(iso: string, now: Date): string {
	const d = new Date(iso);
	return `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}${d.getUTCFullYear() === now.getUTCFullYear() ? '' : ` ${d.getUTCFullYear()}`}`;
}

/** A piece of a fact's second line: plain text, or a time that keeps its full value in <time datetime>. */
export type Part = string | { iso: string; text: string };
export type Fact = { key: string; label: string; href: string; text: string; unknown?: boolean; sub: Part[] };

export type FactInput = {
	services?: Service[];
	databases?: Database[];
	docker?: DockerInfo;
	panel?: PanelStatus;
	/** The certificate end date of the panel's own self-signed certificate (system.panel_cert), when there is no panel domain. */
	panelCertEnd?: string;
	host?: SystemHost;
	now: Date;
};

const unknown = (key: string, label: string, href: string): Fact => ({ key, label, href, text: '◌ Unknown', unknown: true, sub: [] });

/** The five facts. An unknown one says "◌ Unknown"; nothing is ever shown as 0 when it is not known. */
export function factsOf(i: FactInput): Fact[] {
	const out: Fact[] = [];
	const list = i.services ?? [];
	const running = list.filter((s) => s.state === 'running').length;
	// A static site runs nothing: it is counted as published, not as running or stopped.
	// A moved app does not run here by design (plan 0046).
	const apps = list.filter((s) => s.state !== 'published' && s.state !== 'moved').length;
	const published = list.filter((s) => s.state === 'published').length;
	const others = new Map<string, number>();
	for (const s of list) {
		if (s.state === 'running') continue;
		const several = severalMark(s.instances, false, s.state);
		const word = several && several.word !== 'Exited' ? 'partly running' : stateInfo(s.state).word.toLowerCase();
		others.set(word, (others.get(word) ?? 0) + 1);
	}
	out.push({ key: 'services', label: 'Services', href: '/services', text: apps ? `${running} of ${apps} running` : published ? `${published} published` : list.length ? `${list.length} moved` : 'None yet', sub: [[...others].map(([w, n]) => `${n} ${w}`).join(', ')].filter(Boolean) });

	if (!i.databases) out.push(unknown('databases', 'Databases', '/databases'));
	else {
		const dbs = i.databases;
		const last = dbs.map((d) => d.last_backup_at).filter((t): t is string => !!t).sort().pop();
		const never = dbs.filter((d) => !d.last_backup_at).length;
		const sub: Part[] = last ? ['Last backup ', { iso: last, text: clockText(last, i.now).replace(/ UTC$/, '') }] : [];
		if (dbs.length && never) sub.push(`${last ? ' · ' : ''}${never} never backed up`);
		out.push({ key: 'databases', label: 'Databases', href: '/databases', text: dbs.length ? String(dbs.length) : 'None yet', sub });
	}

	if (!i.docker?.engine) out.push(unknown('docker', 'Docker', ''));
	else {
		const r = i.docker.containers_running;
		const t = i.docker.containers_total;
		const sub = num(r) && num(t) ? [r === t ? `${t} ${t === 1 ? 'container' : 'containers'}` : `${r} of ${t} running`] : [];
		out.push({ key: 'docker', label: 'Docker', href: '', text: i.docker.engine, sub });
	}

	const p = i.panel;
	if (!p) out.push(unknown('panel', 'Panel', '/settings/panel'));
	else {
		const end = p.domain ? p.not_after : i.panelCertEnd;
		out.push({ key: 'panel', label: 'Panel', href: '/settings/panel', text: !p.domain ? 'HTTPS · self-signed' : p.trusted ? 'HTTPS' : 'HTTPS · setting up', sub: end ? ['Cert until ', { iso: end, text: dateText(end, i.now) }] : [] });
	}

	const up = i.host?.uptime_seconds;
	if (!num(up) || up < 0) out.push(unknown('uptime', 'Uptime', ''));
	else {
		const since = new Date(i.now.getTime() - up * 1000).toISOString();
		out.push({ key: 'uptime', label: 'Uptime', href: '', text: uptimeText(up), sub: ['Since ', { iso: since, text: clockText(since, i.now).replace(/ UTC$/, '').replace(', ', ' ') }] });
	}
	return out;
}

/** "srv · Ubuntu 24.04 · up 3 days 4 h · updated 12:23 UTC": the parts that are known. `updated` carries its <time>. */
export function subtitleOf(host: SystemHost | undefined): { lead: string; at?: { iso: string; text: string } } {
	if (!host?.sampled_at) return { lead: '' };
	const lead = [host.hostname, host.os_name, num(host.uptime_seconds) && host.uptime_seconds >= 0 ? `up ${uptimeText(host.uptime_seconds, true)}` : ''].filter(Boolean).join(' · ');
	return { lead, at: { iso: host.sampled_at, text: clockText(host.sampled_at, new Date(host.sampled_at)) } };
}

// ---- Busiest services (D4, D5) -------------------------------------------------------------------------

export type Top = Schemas['MetricsTopOutput'];
export const getTop = (signal?: AbortSignal) => runAction<Top>('metrics.top', {}, signal);
/** Every measured service and container, for the rings of the project cards and the Docker table. */
export const getUsage = (signal?: AbortSignal) => runAction<Top>('metrics.top', { all: true }, signal);
export type TopRow = { service: string; project: string; name: string; cpu: string; mem: string; cpuPct?: number; memPct?: number; state?: Service['state']; instances?: Service['instances'] };

/** The rows of the card; an absent figure is "◌" and a hidden-text suffix says what the CPU share is of. */
export function topRows(top: Top | undefined, services: Service[]): TopRow[] {
	return (top?.items ?? []).slice(0, 5).map((t) => {
		const [project = '', name = ''] = t.service.split('/');
		const mem = num(t.mem_bytes) ? (num(t.mem_limit_bytes) && t.mem_limit_bytes > 0 ? `${formatBytes(t.mem_bytes)} of ${formatBytes(t.mem_limit_bytes)}` : formatBytes(t.mem_bytes)) : '◌';
		return { service: t.service, project, name, cpuPct: num(t.cpu_pct) ? t.cpu_pct : undefined, memPct: num(t.mem_bytes) && num(t.mem_limit_bytes) && t.mem_limit_bytes > 0 ? (t.mem_bytes / t.mem_limit_bytes) * 100 : undefined, cpu: num(t.cpu_pct) ? `${t.cpu_pct.toFixed(1)} %` : '◌', mem, state: services.find((s) => s.service === t.service)?.state, instances: services.find((s) => s.service === t.service)?.instances };
	});
}

// ---- Recent activity (D15 to D17) ---------------------------------------------------------------------


export type ActivityLine = {
	key: string;
	/** The name in bold before the label: a service, a domain, a registry host, a token name. */
	subject?: string;
	/** Where the subject links, when something exists to open. */
	subjectHref?: string;
	label: string;
	/** The deploy's own link ("deploy #128"). */
	deployHref?: string;
	detail: string;
	at: string;
};

const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** A "project/name" subject as a service reference, or undefined when it is not one. */
function serviceRef(subject: string | undefined): { project: string; name: string } | undefined {
	const p = (subject ?? '').split('/');
	return p.length === 2 && p[0] && p[1] ? { project: p[0], name: p[1] } : undefined;
}

/**
 * One Recent activity item as fixed text. Nothing here comes from a free-text field: the labels, the reason texts and
 * the "by" words are fixed in this file, and the subject is a validated name the server already cleaned. No address
 * is ever shown (D17).
 */
export function activityLine(it: ActivityItem, i: number, domains: Domain[] | undefined): ActivityLine {
	const parts: string[] = [];
	const by = byLabel(it.by, it.by_name);
	let label = kindLabel(it.kind) ?? 'activity recorded';
	let subject = it.subject || undefined;
	let subjectHref: string | undefined;
	let deployHref: string | undefined;
	const ref = serviceRef(it.subject);

	if (it.kind === 'signed_in' || it.kind.startsWith('sign_in')) subject = undefined; // a typed user name is never shown
	if (it.kind === 'sign_in_refused') {
		const n = it.count ?? 1;
		label = `at least ${n} refused ${n === 1 ? 'sign-in' : 'sign-ins'}`;
		subject = undefined;
	} else if (it.kind === 'deploy') {
		const number = it.number ?? 0;
		const dk = deployWord(it.deploy_kind) ?? 'deploy';
		label = `${dk} #${number} ${statusWord(it.status) ?? 'ended'}`;
		if (ref && number > 0) deployHref = deployPath(ref.project, ref.name, number);
		if (it.status === 'failed') {
			const why = reasonLabel(it.reason_code);
			if (why) parts.push(why);
			if (it.active_number) parts.push(`#${it.active_number} still serving`);
		}
	}
	if (ref && it.kind !== 'service_deleted' && (it.kind === 'deploy' || it.kind.startsWith('service_') || /^(environment|resources|volumes|source|processes|public_port)_changed$/.test(it.kind) || it.kind.startsWith('port_'))) subjectHref = servicePath(ref);
	if (it.kind.startsWith('domain_') || it.kind === 'certificate_uploaded' || it.kind === 'certificate_event' || it.kind === 'internal_ca_used') {
		const d = it.kind === 'domain_removed' ? undefined : domains?.find((x) => x.name === it.subject);
		if (d) subjectHref = domainPath(d.service, d.name);
	}
	if (it.kind === 'restart_checked') {
		const n = it.count ?? 0;
		if (it.result === 'ok') label = 'every service came back healthy after the restart';
		else if (it.result === 'failed') label = n > 0 ? `${n} ${n === 1 ? 'service' : 'services'} did not come back healthy after the restart` : 'some services did not come back healthy after the restart';
		else label = 'restart check: result not known';
	} else if (it.kind === 'restart_docker_down') {
		label = 'Docker did not answer after the restart, so the services were not checked';
	} else if (it.result === 'failed' && it.kind !== 'deploy') label += ' (failed)';
	if (it.time_unknown && (it.kind === 'docker_restarted' || it.kind === 'server_restarted')) parts.push('restart time not known; this is when ServerDock noticed it');
	if (by) parts.push(by);
	return { key: `${i}:${it.kind}:${it.at}`, subject, subjectHref, label: subject ? label : sentence(label), deployHref, detail: parts.join(' · '), at: it.at };
}


// ---- Getting started (plan 0020 D8) ------------------------------------------------------------------------

export type Setup = Schemas['OverviewSetupOutput'];
export const getSetup = (signal?: AbortSignal) => runAction<Setup>('overview.setup', {}, signal);
/** Hides one notice (or, with "getting_started", the checklist) on the server, for every browser. */
export const dismissKey = (key: string) => runAction<{ dismissed: number }>('attention.dismiss', { key });

/** What the Overview needs of the passkey list (read from auth.passkeys_list; undefined when it could not be read). */
export type PasskeyState = { count: number; available: boolean };
export const getPasskeyState = async (signal?: AbortSignal): Promise<PasskeyState> => {
	const r = await runAction<{ passkeys: unknown[]; available: boolean }>('auth.passkeys_list', {}, signal);
	return { count: r.passkeys.length, available: r.available };
};

export type SetupStep = { id: string; title: string; done: boolean; why: string; link?: { href: string; text: string; sr: string } };

const STEPS: Record<string, { title: string; todo: string; done: string; link: { href: string; text: string; sr: string } }> = {
	first_service: { title: 'Deploy your first app', todo: 'Run an image and ServerDock keeps it healthy.', done: '', link: { href: '/services/new', text: 'Deploy a service', sr: '' } },
	panel_domain: { title: 'Add a domain', todo: 'Give the panel a name: a trusted certificate, and sign-in with a passkey.', done: '', link: { href: '/settings/panel', text: 'Set a domain', sr: ' for the panel' } },
	s3_target: { title: 'Set up backups: add a target', todo: 'Database and ServerDock backups leave this server.', done: 'Saved', link: { href: '/settings/backups/storage', text: 'Set a target', sr: ' for backups' } },
	notification_channel: { title: 'Add a notification channel', todo: 'Hear about failed deploys and alerts.', done: '', link: { href: '/settings/notifications', text: 'Add a channel', sr: '' } },
	backup_passphrase: { title: 'Set up backups: set the passphrase', todo: 'ServerDock can then back up its own data.', done: 'ServerDock backs up its own data daily.', link: { href: '/settings/backups', text: 'Set a passphrase', sr: ' for state backups' } }
};

/** The checklist as the card shows it: server order, a fact only where the server sent one; null when it should not show. */
export function setupSteps(s: Setup | undefined, pk?: PasskeyState): SetupStep[] | null {
	if (!s || s.hidden) return null;
	const out: SetupStep[] = [];
	for (const st of s.steps) {
		const d = STEPS[st.id];
		if (!d) continue;
		let why = st.done ? d.done : d.todo;
		if (st.done && st.id === 'first_service' && s.facts?.service) why = `${s.facts.service} is ${stateInfo(s.facts.service_state ?? 'unknown').word.toLowerCase()}.`;
		if (st.done && st.id === 'panel_domain' && s.facts?.domain) why = s.facts.domain;
		out.push({ id: st.id, title: d.title, done: st.done, why, link: st.done ? undefined : d.link });
		// Secure sign-in follows the domain (a passkey needs one). Shown only when the list was read: never a guess.
		if (st.id === 'panel_domain' && pk) {
			const done = pk.count > 0;
			out.push({
				id: 'passkey',
				title: 'Secure sign-in with a passkey',
				done,
				why: done ? `${pk.count} ${pk.count === 1 ? 'passkey' : 'passkeys'} saved.` : pk.available ? 'Sign in without typing a code.' : 'Possible once the panel has a domain.',
				link: done ? undefined : { href: '/settings/security/passkeys', text: 'Add a passkey', sr: '' }
			});
		}
	}
	return out.length === 0 || out.every((x) => x.done) ? null : out;
}
