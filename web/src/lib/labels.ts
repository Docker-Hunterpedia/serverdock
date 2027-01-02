// Fixed English words for the Overview (plan 0016 D12, D16). A leaf file with no imports, so a plain node test can load it.
// Every table is read through own(): a key such as "constructor" or "__proto__" from the server finds nothing, and never
// reaches Object.prototype.
import type { Mark } from './mark';
function own<T>(table: Record<string, T>, key: string | undefined): T | undefined {
	return key !== undefined && Object.hasOwn(table, key) ? table[key] : undefined;
}

const CHECK_STATE: Record<string, Mark> = {
	ok: { symbol: '●', word: 'OK' },
	warning: { icon: 'warn', word: 'Warning' },
	problem: { symbol: '✕', word: 'Problem' },
	unknown: { symbol: '◌', word: 'Unknown' }
};
/** The glyph and the state word at the end of a check row (word and glyph, never colour alone); unknown for anything else. */
export const checkState = (state: string) => own(CHECK_STATE, state) ?? CHECK_STATE.unknown;

const KINDS: Record<string, string> = {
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
	restore_started: 'restore of ServerDock started',
	restored: 'ServerDock restored from a backup',
	restore_returned: 'restore of ServerDock did not finish',
	project_cloned: 'project cloned',
	service_created: 'service created',
	service_deleted: 'service deleted',
	environment_changed: 'environment changed',
	files_changed: 'config files changed',
	resources_changed: 'resources changed',
	volumes_changed: 'volumes changed',
	processes_changed: 'processes changed',
	port_opened: 'public TCP or UDP port saved',
	port_closed: 'public TCP or UDP port closed',
	port_confirmed: 'public TCP or UDP port confirmed',
	database_access_opened: 'access from outside set up for a database',
	database_access_closed: 'database access from outside closed',
	source_changed: 'image source changed',
	public_port_changed: 'public port changed',
	service_restarted: 'service restarted',
	service_stopped: 'service stopped',
	deploys_locked: 'deploys locked',
	deploys_unlocked: 'deploy lock lifted',
	service_started: 'service started',
	// A rollback and a create with a first deploy each leave two items: this audit one (the request) and the deploy
	// one (what it did). They are labelled so both read sensibly and are not merged.
	service_rolled_back: 'rollback requested',
	domain_added: 'domain added',
	domain_removed: 'domain removed',
	domain_moved: 'domain moved',
	certificate_uploaded: 'certificate uploaded',
	certificate_event: 'certificate event',
	internal_ca_created: 'internal CA made',
	internal_ca_replaced: 'internal CA replaced',
	internal_ca_removed: 'old internal CA removed',
	internal_ca_server_confirmed: 'server confirmed for the internal CA',
	internal_ca_confirmed: 'internal CA confirmed after a restore',
	internal_ca_used: 'domain switched to the internal CA',
	panel_domain_changed: 'panel domain changed',
	keep_ip_changed: 'panel address setting changed',
	acme_changed: 'HTTPS (ACME) settings changed',
	registry_saved: 'registry saved',
	registry_deleted: 'registry deleted',
	docker_acknowledged: 'Docker version acknowledged',
	lifecycle: 'ServerDock installed or upgraded',
	docker_restarted: 'Docker restarted',
	docker_reconnected: 'Docker connection lost and restored (ServerDock could not tell whether Docker restarted)',
	server_restarted: 'Server restarted',
	environment_added: 'environment added',
	environment_set: 'environment changed for a project',
	environment_deleted: 'environment deleted',
	project_deleted: 'project deleted',
	person_invited: 'person invited',
	terminal_opened: 'terminal opened in an app',
	server_shell_opened: 'shell opened on the server',
	terminal_ended: 'terminal ended by an administrator',
	explorer_enabled: 'data explorer turned on for a database',
	explorer_disabled: 'data explorer turned off for a database',
	device_added: 'phone or browser added for notifications',
	device_removed: 'phone or browser removed from notifications',
	server_removed: 'server removed',
	database_loaded: 'dump loaded',
	files_loaded: 'files loaded',
	person_joined: 'joined',
	role_changed: 'role changed',
	person_removed: 'person removed'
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
	command_failed: 'the command before going live failed',
	command_timeout: 'the command before going live took too long',
	oom: 'the app ran out of memory',
	superseded: 'replaced by a newer deploy',
	cancelled: 'cancelled',
	shutdown: 'ServerDock was shutting down',
	timeout: 'it took too long',
	db: 'ServerDock could not save its state',
	denied: 'not allowed',
	versions_kept: 'two versions may be running',
	database_open: 'the database accepted a wrong password',
	switch_failed: 'traffic could not be switched',
	site_files: 'the site’s files could not be published',
	no_index: 'the folder has no index.html',
	image_gone: 'the image is no longer on the app\'s server',
	wrong_arch: 'the image is for another processor',
	commit_failed: 'the switch could not be saved',
	bad_snapshot: 'the saved settings could not be read',
	env_lost: 'the variables were lost with the master key',
	env_gone: 'the variables were not found',
	env_unreadable: 'the variables cannot be read right now',
	config_unreadable: 'the serverdock.toml of this version cannot be read; build again',
	files_lost: 'the config files were lost with the master key',
	files_gone: 'the config files were not found',
	files_unreadable: 'the config files cannot be read right now',
	files_failed: 'the config files could not be written',
	internal: 'an internal error',
	docker: 'Docker reported an error',
	ip_pool_exhausted: 'no free addresses for the app',
	app_subnet: 'the app network could not be set up'
};
const BY: Record<string, string> = { you: 'by you', api_token: 'by an API token', serverdock: 'by ServerDock', password_only: 'by someone with your password' };
const STATUS: Record<string, string> = { succeeded: 'succeeded', failed: 'failed', running: 'is running', queued: 'is queued', cancelled: 'was cancelled', superseded: 'was superseded' };
const DEPLOY: Record<string, string> = { deploy: 'deploy', redeploy: 'redeploy', rollback: 'rollback', auto_update: 'auto-update' };

export const kindLabel = (k: string | undefined) => own(KINDS, k);
export const reasonLabel = (code: string | undefined) => own(REASONS, code);
/** A name somebody else chose, without the characters that reorder the text around it. */
export const plain = (s: string) => s.replace(/[\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, '');
/**
 * Text that a visitor or an app chose, as it is shown: controls and invisible characters (bidi ones
 * among them) stand as `\u202E`, so that they cannot reorder or hide what is around them.
 */
export const visible = (s: string) => s.replace(/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/gu, (c) => `\\u${c.codePointAt(0)!.toString(16).toUpperCase().padStart(4, '0')}`);
/** `prefix` says that something did not happen. A lost answer (`network`) leaves that unknown, so it is left out. */
export const unlessLost = (code: string, prefix: string, message: string) => (code === 'network' ? message : prefix + message);
/** Who did it: another person or a token is named (`by_name`, plan 0039); the rest is a fixed word. */
export const byLabel = (by: string | undefined, name?: string) => (name && (by === 'user' || by === 'api_token') ? `by ${plain(name)}` : own(BY, by));
export const statusWord = (s: string | undefined) => own(STATUS, s);
export const deployWord = (k: string | undefined) => own(DEPLOY, k);

/** The Overview shows at most this many Recent activity lines. */
export const ACTIVITY_LINES = 10;

/**
 * Recent activity with runs collapsed (plan 0016 D16; a real host showed a dozen "Signed in" lines in a row): items
 * next to each other that are the same event (kind, subject, who and result; never a deploy, each has its own page)
 * become one line that keeps the newest item and says how many there were (`n`) and when the oldest was (`from`).
 * At most `max` lines; newest first, as the server sends them.
 */
export function collapseRuns<T extends { kind: string; at: string; subject?: string; by?: string; by_name?: string; result?: string }>(items: T[], max = ACTIVITY_LINES) {
	const out: (T & { n: number; from: string; run: string })[] = [];
	for (const it of items) {
		const run = it.kind === 'deploy' ? '' : [it.kind, it.subject, it.by, it.by_name, it.result].join('\u0000');
		const last = out[out.length - 1];
		if (run && last?.run === run) {
			last.n++;
			last.from = it.at;
		} else if (out.length < max) out.push({ ...it, n: 1, from: it.at, run });
		else break;
	}
	return out;
}
