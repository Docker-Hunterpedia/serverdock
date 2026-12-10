// The Overview's view models (plan 0016 D9 to D13, D16, D18): what needs attention (computed once), the
// "This server" facts with their unknown rules, the services table's rows and the Recent activity labels.
// Pure functions, no I/O: every string from the server is rendered as text by the page.
import { runAction } from './api';
import type { components } from './api-types';
import { domainPath, splitHeading, type Domain, type DomainList, type PanelStatus } from './domains';
import { attentionChecks, attentionOf, deployPath, formatBytes, servicePath, stateInfo, type DockerInfo, type Service, type SystemCheck, type SystemChecks } from './services';

type Schemas = components['schemas'];
export type SystemHost = Schemas['SystemHostOutput'];
export type ActivityItem = Schemas['ActivityRecentOutput']['items'][number];

export const getHost = (signal?: AbortSignal) => runAction<SystemHost>('system.host', {}, signal);
export const getActivity = (signal?: AbortSignal) => runAction<Schemas['ActivityRecentOutput']>('activity.recent', {}, signal).then((r) => r.items);

// ---- times ------------------------------------------------------------------------------------------

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];
/** "10:04 UTC", or "8 Dec, 10:04 UTC" when it is not from today (UTC days, like every time in the panel). Never "3 hours ago". */
export function clockText(iso: string, now: Date = new Date()): string {
	const d = new Date(iso);
	if (Number.isNaN(d.getTime())) return 'unknown time';
	const hm = d.toISOString().slice(11, 16) + ' UTC';
	return d.toISOString().slice(0, 10) === now.toISOString().slice(0, 10) ? hm : `${d.getUTCDate()} ${MONTHS[d.getUTCMonth()]}, ${hm}`;
}

// ---- Needs attention (D10) ----------------------------------------------------------------------------

export type Entry = {
	key: string;
	kind: 'service' | 'docker' | 'check' | 'exposure' | 'domain' | 'proxy' | 'panel';
	symbol: string;
	text: string;
	service?: Service;
	check?: SystemCheck;
	domain?: Domain;
	href?: string;
	hrefText?: string;
	replace?: boolean;
};

const rank = (d: Domain) => (d.state === 'expired' ? 0 : d.code === 'byo_expiring' && d.state === 'needs_action' ? 1 : d.state === 'needs_action' ? 2 : d.state === 'paused' ? 3 : 4);

function domainEntries(list: DomainList | undefined): Entry[] {
	const out: { r: number; days: number; e: Entry }[] = [];
	for (const d of list?.domains ?? []) {
		const worry = d.state === 'needs_action' || d.state === 'paused' || d.state === 'expired' || (d.state === 'secure' && d.code === 'byo_expiring');
		if (!worry || !d.message) continue;
		const m = splitHeading(d.message.heading);
		const symbol = d.state === 'secure' ? '◇' : m.symbol;
		out.push({ r: rank(d), days: d.days_left ?? 999, e: { key: `domain:${d.name}`, kind: 'domain', symbol, domain: d, text: `${d.name}: ${m.word}. ${d.message.happened.trim()}`, replace: d.source === 'upload' } });
	}
	return out.sort((a, b) => a.r - b.r || a.days - b.days).map((x) => x.e);
}

function panelEntries(p: PanelStatus | undefined): Entry[] {
	const out: Entry[] = [];
	if (!p) return out;
	if (p.domain && !p.trusted && (p.state === 'needs_action' || p.state === 'paused') && p.message) {
		const m = splitHeading(p.message.heading);
		out.push({ key: 'panel', kind: 'panel', symbol: m.symbol, text: `${p.domain} (the panel's own certificate): ${m.word}. ${p.message.happened.trim()} The IP address keeps working.`, href: '/settings/panel', hrefText: 'Open Panel address' });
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
};

/**
 * Everything that needs attention, in one list (the card shows it if and only if it is not empty; Refresh's status
 * counts it). The clock is never here (it stays in Server checks), and neither is "a courtesy check could not be read":
 * that is said in the card of the thing that failed.
 */
export function attentionEntries(i: AttentionInput): Entry[] {
	const out: Entry[] = [];
	for (const s of i.services ?? []) for (const it of attentionOf(s)) out.push({ key: `service:${s.service}:${it.text}`, kind: 'service', symbol: it.symbol, text: it.text, service: s });
	if (i.docker?.changed && i.docker.engine) {
		out.push({ key: 'docker', kind: 'docker', symbol: '◆', text: `Docker changed from ${i.docker.acknowledged || 'an earlier version'} to ${i.docker.engine} since you last acknowledged it. Check that your services still run as expected.` });
	}
	for (const c of attentionChecks(i.checks)) {
		const w = checkState(c.state);
		out.push({ key: `check:${c.id}`, kind: 'check', symbol: w.symbol, text: `${w.word}: ${c.title}.`, check: c });
	}
	if ((i.exposed ?? 0) > 0) {
		out.push({ key: 'exposure', kind: 'exposure', symbol: '▲', text: `${i.exposed} ${i.exposed === 1 ? 'container publishes a port' : 'containers publish ports'} on this server's address, and a service there that uses HTTPS could receive your panel sign-in cookie.`, href: '#exposure-row', hrefText: 'See the Server checks row' });
	}
	out.push(...domainEntries(i.domains));
	const proxy = i.domains?.config_error || i.domains?.boot_error || '';
	if (proxy) {
		out.push({ key: 'proxy', kind: 'proxy', symbol: '▲', text: `Proxy configuration: The proxy couldn't apply the latest configuration: ${proxy}. Apps keep serving with the previous configuration; new domains and changes wait.`, href: i.domains?.domains[0] ? `/services/${i.domains.domains[0].service}/domains` : '/services', hrefText: 'Open Domains' });
	}
	out.push(...panelEntries(i.panel));
	return out;
}

// ---- Server checks (D11, D12) -------------------------------------------------------------------------

const CHECK_STATE: Record<string, { symbol: string; word: string }> = {
	ok: { symbol: '●', word: 'OK' },
	warning: { symbol: '▲', word: 'Warning' },
	problem: { symbol: '✕', word: 'Problem' },
	unknown: { symbol: '◌', word: 'Unknown' }
};
/** The glyph and the state word at the end of a check row (word and glyph, never colour alone). */
export const checkState = (state: string) => CHECK_STATE[state] ?? CHECK_STATE.unknown;

// ---- This server (D13) --------------------------------------------------------------------------------

export type Fact = { key: string; label: string; text: string; unknown?: boolean; why?: string; meter?: { value: number; max: number } };

const unknownFact = (key: string, label: string, why: string): Fact => ({ key, label, text: '◌ Unknown', unknown: true, why });
const pair = (a: number | null | undefined, b: number | null | undefined) => typeof a === 'number' && typeof b === 'number' && a > 0 && b >= 0 && b <= a;

/**
 * The facts of the This server card. A field that cannot be read says "◌ Unknown" and why (one fixed sentence), never
 * "0": a missing, unpaired or impossible figure is unknown.
 * `host` is undefined when system.host failed; `docker` when system.docker failed.
 */
export function serverFacts(host: SystemHost | undefined, hostFailed: boolean, docker: DockerInfo | undefined, services: Service[] | undefined): Fact[] {
	const out: Fact[] = [];
	const hostWhy = 'The host details could not be read. Use Refresh to ask again.';
	if (host?.hostname) out.push({ key: 'host', label: 'Host', text: host.hostname });
	else out.push(unknownFact('host', 'Host', hostFailed ? hostWhy : "The host's name is not available here (ServerDock may be running in a container, where it cannot see it)."));

	if (host && pair(host.mem_total_bytes, host.mem_available_bytes)) {
		const total = host.mem_total_bytes!;
		const used = total - host.mem_available_bytes!;
		out.push({ key: 'memory', label: 'Memory', text: `${formatBytes(used)} of ${formatBytes(total)} used`, meter: { value: used, max: total } });
	} else out.push(unknownFact('memory', 'Memory', hostFailed ? hostWhy : 'This system does not report its memory to ServerDock.'));

	if (host && pair(host.disk_total_bytes, host.disk_free_bytes)) {
		const total = host.disk_total_bytes!;
		const used = total - host.disk_free_bytes!;
		out.push({ key: 'disk', label: 'Disk', text: `${Math.round((used / total) * 100)}% used (${formatBytes(host.disk_free_bytes!)} free)`, meter: { value: used, max: total } });
	} else out.push(unknownFact('disk', 'Disk', hostFailed ? hostWhy : "The size of the disk holding ServerDock's data could not be read."));

	const list = services ?? [];
	const running = list.filter((s) => s.state === 'running').length;
	const fleet = list.length ? `${running} of ${list.length} ${list.length === 1 ? 'service' : 'services'} running` : 'no services yet';
	if (docker?.engine) out.push({ key: 'docker', label: 'Docker', text: `${docker.engine} · ${fleet}` });
	else out.push({ ...unknownFact('docker', 'Docker', 'Docker did not answer, so its version is not known right now. Use Refresh to ask again.'), text: `◌ Unknown · ${fleet}` });

	if (docker?.ncpu) out.push({ key: 'cpus', label: 'CPUs', text: String(docker.ncpu) });
	else out.push(unknownFact('cpus', 'CPUs', 'Docker did not answer, so the number of CPUs is not known right now.'));
	return out;
}

// ---- Services table (D18) ----------------------------------------------------------------------------

/** "#127 · 1.27" from the live deploy's number and image tag; "#127" when the image is not known; "—" with no live deploy. */
export function liveVersion(s: Service): string {
	if (s.active_deploy == null) return '—';
	const l = s.last_deploy;
	const ref = l && l.number === s.active_deploy ? l.image_ref : undefined;
	if (!ref) return `#${s.active_deploy}`;
	const last = ref.split('/').pop() ?? ref;
	const at = last.indexOf('@');
	const tag = last.includes(':') ? last.slice(last.lastIndexOf(':') + 1) : at >= 0 ? last.slice(0, at) : last;
	return `#${s.active_deploy} · ${tag.length > 24 ? tag.slice(0, 24) + '…' : tag}`;
}

/** The services whose name, state word or domain contains the filter text (case-insensitive). */
export function filterServices(list: Service[], q: string, domainOf: (s: Service) => string): Service[] {
	const t = q.trim().toLowerCase();
	if (!t) return list;
	return list.filter((s) => [s.service, stateInfo(s.state).word, domainOf(s)].some((x) => x.toLowerCase().includes(t)));
}

/** What the filter's live region says (empty text clears the filter). */
export const shownText = (shown: number, total: number) => (shown === total ? `All ${total} ${total === 1 ? 'service' : 'services'} shown` : `${shown} of ${total} services shown`);

// ---- Recent activity (D15 to D17) ---------------------------------------------------------------------

const KIND_LABELS: Record<string, string> = {
	signed_in: 'signed in',
	sign_in_step_old: 'sign-in step (older record)',
	sign_in_incomplete: 'password accepted, second factor not completed',
	signed_out: 'signed out',
	password_changed: 'password changed',
	authenticator_reset: 'authenticator set up again',
	recovery_codes_regenerated: 'recovery codes regenerated',
	sessions_revoked: 'other sessions signed out',
	token_created: 'API token created',
	token_revoked: 'API token revoked',
	service_created: 'service created',
	service_deleted: 'service deleted',
	environment_changed: 'environment changed',
	resources_changed: 'resources changed',
	volumes_changed: 'volumes changed',
	source_changed: 'image source changed',
	public_port_changed: 'public port changed',
	service_restarted: 'service restarted',
	// A rollback and a create with a first deploy each leave two items: this audit one (the request) and the deploy
	// one (what it did). They are labelled so both read sensibly and are not merged.
	service_rolled_back: 'rollback requested',
	domain_added: 'domain added',
	domain_removed: 'domain removed',
	domain_moved: 'domain moved',
	certificate_uploaded: 'certificate uploaded',
	certificate_event: 'certificate event',
	panel_domain_changed: 'panel domain changed',
	keep_ip_changed: 'panel address setting changed',
	acme_changed: 'HTTPS (ACME) settings changed',
	registry_saved: 'registry saved',
	registry_deleted: 'registry deleted',
	docker_acknowledged: 'Docker version acknowledged',
	lifecycle: 'ServerDock installed or upgraded'
};

/** One fixed short label per deploy failure code; a code this panel does not know gets no extra line. */
const REASONS: Record<string, string> = {
	pull_failed: 'the image could not be pulled',
	pull_stalled: 'the image pull stalled',
	disk_full: 'the disk is full',
	policy: 'refused by a safety rule',
	network: 'a network problem',
	name_conflict: 'the name is already in use',
	start_failed: 'the container did not start',
	health_timeout: 'the health check timed out',
	exited: 'the app exited',
	oom: 'the app ran out of memory',
	superseded: 'replaced by a newer deploy',
	cancelled: 'cancelled',
	shutdown: 'ServerDock was shutting down',
	timeout: 'it took too long',
	db: 'ServerDock could not save its state',
	denied: 'not allowed',
	versions_kept: 'two versions may be running',
	switch_failed: 'traffic could not be switched',
	commit_failed: 'the switch could not be saved',
	bad_snapshot: 'the saved settings could not be read',
	env_lost: 'the variables were lost with the master key',
	env_gone: 'the variables were not found',
	env_unreadable: 'the variables cannot be read right now',
	internal: 'an internal error',
	docker: 'Docker reported an error',
	ip_pool_exhausted: 'no free addresses for the app',
	app_subnet: 'the app network could not be set up'
};
export const reasonLabel = (code: string | undefined) => (code ? REASONS[code] : undefined);

const BY: Record<string, string> = { you: 'by you', api_token: 'by an API token', serverdock: 'by ServerDock', password_only: 'by someone with your password' };
const STATUS_WORDS: Record<string, string> = { succeeded: 'succeeded', failed: 'failed', running: 'is running', queued: 'is queued', cancelled: 'was cancelled', superseded: 'was superseded' };
const DEPLOY_WORDS: Record<string, string> = { deploy: 'deploy', redeploy: 'redeploy', rollback: 'rollback' };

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
	const by = BY[it.by];
	let label = KIND_LABELS[it.kind] ?? 'activity recorded';
	let subject = it.subject || undefined;
	let subjectHref: string | undefined;
	let deployHref: string | undefined;
	const ref = serviceRef(it.subject);

	if (it.kind === 'sign_in_refused') {
		const n = it.count ?? 1;
		label = `at least ${n} refused ${n === 1 ? 'sign-in' : 'sign-ins'}`;
		subject = undefined;
	} else if (it.kind === 'deploy') {
		const number = it.number ?? 0;
		const dk = DEPLOY_WORDS[it.deploy_kind ?? ''] ?? 'deploy';
		label = `${dk} #${number} ${STATUS_WORDS[it.status ?? ''] ?? 'ended'}`;
		if (ref && number > 0) deployHref = deployPath(ref.project, ref.name, number);
		if (it.status === 'failed') {
			const why = reasonLabel(it.reason_code);
			if (why) parts.push(why);
			if (it.active_number) parts.push(`#${it.active_number} still serving`);
		}
	}
	if (ref && it.kind !== 'service_deleted' && (it.kind === 'deploy' || it.kind.startsWith('service_') || /^(environment|resources|volumes|source|public_port)_changed$/.test(it.kind))) subjectHref = servicePath(ref);
	if (it.kind.startsWith('domain_') || it.kind === 'certificate_uploaded' || it.kind === 'certificate_event') {
		const d = it.kind === 'domain_removed' ? undefined : domains?.find((x) => x.name === it.subject);
		if (d) subjectHref = domainPath(d.service, d.name);
	}
	if (it.result === 'failed' && it.kind !== 'deploy') label += ' (failed)';
	if (by) parts.push(by);
	return { key: `${i}:${it.kind}:${it.at}`, subject, subjectHref, label: subject ? label : sentence(label), deployHref, detail: parts.join(' · '), at: it.at };
}
