// App protection and the request log (plan 0040, section G): the types, the words for a
// state, and the settings form. The state shown is always the one the server confirmed.
import { tick } from 'svelte';
import { ApiError, actionCall, giveUpAfter, runAction, withStepUp, type ActionInput, type ActionName } from './api';
import type { components } from './api-types';

type S = components['schemas'];
export type Guard = S['GuardGetOutput'];
export type Settings = NonNullable<Guard['settings']>;
export type Status = Guard['status'];
export type Rule = Guard['rules'][number];
export type Counters = NonNullable<Guard['counters']>;

export const getGuard = (service: string, signal?: AbortSignal) => runAction<Guard>('guard.get', service ? { service } : {}, signal);

/** A change: asks for a fresh code when the server wants one, and gives up on an answer that never comes. */
type Change = { [N in ActionName]: [name: N, input: ActionInput<N>, why: string, verb?: string] }[ActionName];
export const guardChange = <T>(...[name, input, why, verb = 'Confirm']: Change) => withStepUp(() => runAction<T>(...actionCall(name, input, giveUpAfter(60_000))), why, verb);

/** The result of a change is at the top of the page and its button may be far down: focus goes to it. */
export const focusStatus = () =>
	tick().then(() => {
		const el = document.querySelector<HTMLElement>('main .alerts [role="status"]');
		el?.focus();
		// what arrives with the message can push it off the screen again, and focus() does not scroll twice
		requestAnimationFrame(() => el?.scrollIntoView({ block: 'nearest' }));
	});

/** `serverdock shield off`: a save of the settings, or Under attack, switches the protection on again. */
export const consoleOff = (s: Status) => s.state === 'off' && !!s.reason?.startsWith('switched off at the console');
export const OFF_SENTENCE = 'The protection was switched off at the console.';

/** A name for a rule made from a visitor's line: members see rule names, so it holds no address. */
export const neutralName = (what: string) => `${what} ${new Date().toISOString().slice(0, 16).replace('T', ' ')}`;

export const lost = (e: unknown) => e instanceof ApiError && e.code === 'network';

// ---- the state ------------------------------------------------------------------

const STATES: Record<string, { symbol: string; word: string }> = {
	off: { symbol: '○', word: 'Off' },
	watching: { symbol: '◐', word: 'Watching' },
	enforcing: { symbol: '●', word: 'Enforcing' },
	partly_enforced: { symbol: '◆', word: 'Partly enforced' },
	not_enforced: { symbol: '✕', word: 'Not enforced' }
};
export const stateMark = (state: string) => (Object.hasOwn(STATES, state) ? STATES[state] : { symbol: '◌', word: 'Unknown' });
/** "Not enforced: not confirmed by web1 since ServerDock started." */
export const stateSentence = (s: Status) => `${stateMark(s.state).word}${s.reason ? `: ${s.reason.replace(/\.$/, '')}` : ''}.`;

const REASONS: Record<string, string> = {
	cf_only: 'Not through Cloudflare',
	block: 'Blocked by a rule',
	only: 'Not on the "only these" list',
	country_unchecked: 'Country could not be checked',
	banned: 'Banned',
	slowed: 'Slowed',
	probe: 'Probe path',
	sensitive: 'Sensitive path',
	limit: 'Over the visitor limit',
	app_limit: 'Over the app limit',
	check: 'Browser check',
	ban: 'Ban made (or, in watch, would have been)',
	guard_error: 'Protection had an error'
};
export const reasonWord = (r: string) => (Object.hasOwn(REASONS, r) ? REASONS[r] : r);
export const DECISIONS = Object.keys(REASONS);

const BAN_REASONS: Record<string, string> = { probes: 'Probe paths', missing_pages: 'Many missing pages', slow_scan: 'Slow scan' };
export const banReason = (r: string) => (Object.hasOwn(BAN_REASONS, r) ? BAN_REASONS[r] : r);

export const RESTART_SENTENCE =
	'After a restart of a server while ServerDock cannot reach it, and if the last change could not be saved there, apps may run without the newest blocks and limits until the connection is back. Restricted apps stay closed.';
export const CHECK_SENTENCE = 'The browser check stops only simple scripts; a browser-driven bot passes. Scripts that do not pose as page views meet only the limits, not the browser check.';
export const DBIP_URL = 'https://db-ip.com';

// ---- the settings form ----------------------------------------------------------

/** The paths of the probe pack (internal/guard/probes.go; a node test keeps the two alike). */
export const PROBE_PATHS = [
	'/.env', '/.env.local', '/.env.production', '/.env.backup', '/.git/config', '/.git/head', '/.git/index',
	'/.aws/credentials', '/.ssh/id_rsa', '/id_rsa', '/.ds_store', '/.vscode/sftp.json', '/.svn/entries',
	'/wp-login.php', '/xmlrpc.php', '/wp-admin/setup-config.php', '/wp-config.php', '/wp-config.php.bak',
	'/wp-includes/wlwmanifest.xml', '/phpmyadmin', '/pma', '/phpinfo.php', '/vendor/phpunit',
	'/cgi-bin', '/boaform', '/hnap1', '/solr/admin', '/actuator/env', '/server-status',
	'/owa/auth/logon.aspx', '/backup.sql', '/dump.sql'
];
export const SIGN_IN_PATHS = ['/login', '/signin', '/sign-in', '/auth', '/admin'];
export const PERMISSIONS = [
	{ value: 'camera=(), microphone=(), geolocation=()', label: 'No camera, microphone or location' },
	{ value: 'camera=(), microphone=(), geolocation=(), payment=(), usb=()', label: 'No camera, microphone, location, payment or USB' }
];

export type Form = {
	cloudflare_only: boolean;
	proxy_header: string;
	proxy_cidrs: string;
	request_id: string;
	log_mode: string;
	log_sample: string;
	log_days: string;
	log_address: string;
	log_country: boolean;
	log_show_uuids: boolean;
	log_hide: string;
	visitor_per_min: string;
	visitor_burst: string;
	app_per_min: string;
	probes: string;
	probes_skip: string;
	bans: string;
	sensitive_paths: string;
	sensitive_tor: boolean;
	sensitive_hosting: boolean;
	sensitive_tools: boolean;
	signin_detect: boolean;
	browser_check: boolean;
	excluded: string;
	nosniff: boolean;
	referrer: string;
	frame: string;
	permissions: string;
	hsts_days: string;
};

export const FIELD_LABELS: Record<keyof Form, string> = {
	cloudflare_only: 'Only through Cloudflare',
	proxy_header: 'Your own proxy: header',
	proxy_cidrs: 'Your own proxy: addresses',
	request_id: 'Request ID',
	log_mode: 'Request log',
	log_sample: 'Keep 1 in N successful requests',
	log_days: 'Days kept',
	log_address: 'Visitor addresses in the log',
	log_country: 'Country in the log',
	log_show_uuids: 'UUIDs in paths',
	log_hide: 'Hidden path prefixes',
	visitor_per_min: 'Requests a minute per visitor',
	visitor_burst: 'Burst per visitor',
	app_per_min: 'Requests a minute for the whole app',
	probes: 'Probe pack',
	probes_skip: 'Probe paths switched off',
	bans: 'Bans',
	sensitive_paths: 'Sensitive paths',
	sensitive_tor: 'Refuse Tor on sensitive paths',
	sensitive_hosting: 'Refuse hosting networks on sensitive paths',
	sensitive_tools: 'Refuse tools on sensitive paths',
	signin_detect: 'Sign-in abuse detection',
	browser_check: 'Browser check',
	excluded: 'Excluded prefixes',
	nosniff: 'X-Content-Type-Options',
	referrer: 'Referrer-Policy',
	frame: 'Framing',
	permissions: 'Permissions-Policy',
	hsts_days: 'HSTS days'
};

const lines = (s: string) => s.split(/[\n,]/).map((x) => x.trim()).filter(Boolean);
const num = (n: number | undefined) => (n ? String(n) : '');

export function toForm(s: Settings): Form {
	return {
		cloudflare_only: !!s.cloudflare_only,
		proxy_header: s.proxy?.header ?? '',
		proxy_cidrs: (s.proxy?.cidrs ?? []).join('\n'),
		request_id: s.request_id || 'off',
		log_mode: s.log.mode || 'off',
		log_sample: String(s.log.sample || 1),
		log_days: String(s.log.days || 7),
		log_address: s.log.address || 'full',
		log_country: !!s.log.country,
		log_show_uuids: !!s.log.show_uuids,
		log_hide: (s.log.hide ?? []).join('\n'),
		visitor_per_min: num(s.visitor_per_min),
		visitor_burst: num(s.visitor_burst),
		app_per_min: num(s.app_per_min),
		probes: s.probes || 'off',
		probes_skip: [...(s.probes_skip ?? [])].sort().join('\n'),
		bans: s.bans || 'off',
		sensitive_paths: (s.sensitive.paths ?? []).join('\n'),
		sensitive_tor: !!s.sensitive.tor,
		sensitive_hosting: !!s.sensitive.hosting,
		sensitive_tools: !!s.sensitive.tools,
		signin_detect: !!s.signin_detect,
		browser_check: !!s.browser_check,
		excluded: (s.excluded ?? []).join('\n'),
		nosniff: !!s.headers.nosniff,
		referrer: s.headers.referrer ?? '',
		frame: s.headers.frame ?? '',
		permissions: s.headers.permissions ?? '',
		hsts_days: num(s.headers.hsts_days)
	};
}

export type Bad = { field: keyof Form; error: string };

/** A whole number in a range; "" is 0 where `empty` is allowed. */
function int(f: Form, field: keyof Form, min: number, max: number, empty: boolean): number | Bad {
	const text = String(f[field]).trim();
	if (!text && empty) return 0;
	const n = Number(text);
	if (!/^\d+$/.test(text) || n < min || n > max) return { field, error: `${FIELD_LABELS[field]}: a whole number from ${min} to ${max}.` };
	return n;
}

export function toSettings(f: Form): Settings | Bad {
	const paths = (field: keyof Form, max: number): string[] | Bad => {
		const l = lines(String(f[field]));
		if (l.length > max) return { field, error: `${FIELD_LABELS[field]}: at most ${max}.` };
		if (l.some((p) => !p.startsWith('/'))) return { field, error: `${FIELD_LABELS[field]}: each one starts with /.` };
		return l;
	};
	const sample = int(f, 'log_sample', 1, 1000, false);
	const days = int(f, 'log_days', 1, 30, false);
	const visitor = int(f, 'visitor_per_min', 1, 100000, true);
	const burst = int(f, 'visitor_burst', 1, 100000, true);
	const app = int(f, 'app_per_min', 1, 10000000, true);
	const hsts = int(f, 'hsts_days', 0, 730, true);
	const hide = paths('log_hide', 16);
	const sens = paths('sensitive_paths', 16);
	const excluded = paths('excluded', 32);
	for (const x of [sample, days, visitor, burst, app, hsts, hide, sens, excluded]) if (typeof x === 'object' && !Array.isArray(x)) return x;
	const cidrs = lines(f.proxy_cidrs);
	if (f.proxy_header && (cidrs.length < 1 || cidrs.length > 16)) return { field: 'proxy_cidrs', error: 'Your own proxy: give 1 to 16 addresses or ranges, or choose no proxy.' };
	return {
		cloudflare_only: f.cloudflare_only,
		proxy: f.proxy_header ? { header: f.proxy_header, cidrs } : undefined,
		request_id: f.request_id,
		log: { mode: f.log_mode, sample: sample as number, days: days as number, address: f.log_address, country: f.log_country, show_uuids: f.log_show_uuids, hide: hide as string[] },
		visitor_per_min: visitor as number,
		visitor_burst: visitor ? (burst as number) : 0,
		app_per_min: app as number,
		probes: f.probes,
		probes_skip: lines(f.probes_skip),
		bans: f.bans,
		sensitive: { paths: sens as string[], tor: f.sensitive_tor, hosting: f.sensitive_hosting, tools: f.sensitive_tools },
		signin_detect: f.signin_detect,
		browser_check: f.browser_check,
		excluded: excluded as string[],
		headers: { nosniff: f.nosniff, referrer: f.referrer, frame: f.frame, permissions: f.permissions, hsts_days: hsts as number }
	};
}

const shown = (v: string | boolean) => (typeof v === 'boolean' ? (v ? 'on' : 'off') : v.replace(/\n/g, ', ') || 'none');

/**
 * Someone else saved meanwhile. What the person did not touch takes the other's value, what they
 * changed stays; `changes` says each difference so that nothing is overwritten unseen.
 */
export function merge(base: Form, mine: Form, theirs: Form): { form: Form; changes: string[] } {
	const form = { ...theirs };
	const changes: string[] = [];
	for (const k of Object.keys(theirs) as (keyof Form)[]) {
		const kept = mine[k] !== base[k];
		if (kept) Object.assign(form, { [k]: mine[k] });
		if (theirs[k] !== base[k] && theirs[k] !== mine[k]) changes.push(`${FIELD_LABELS[k]}: they set ${shown(theirs[k])}${kept ? `; your form keeps ${shown(mine[k])}` : '; your form now has this'}.`);
	}
	return { form, changes };
}

// "View requests" from a ban. The address is a visitor's: it is handed over in memory, not in a URL.
let wanted = '';
export const viewRequestsOf = (address: string) => void (wanted = address);
export const takeViewedAddress = () => {
	const a = wanted;
	wanted = '';
	return a;
};
