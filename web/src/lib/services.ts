// Services in the SPA: the types of services.list and system.exposure (see
// docs/api/openapi.json), the state words with their symbols (word plus symbol,
// never colour alone), and the helpers the Services list, New service and Overview share.
import { oomLink, openLink, type OutputLink } from './crashlink';
import type { ProjectRef } from './environments';
import { goto } from '$app/navigation';
import { ApiError, NETWORK_MESSAGE, UNREACHABLE, runAction, signedOutReason } from './api';
import { plain as plainName, unlessLost } from './labels';
import type { components } from './api-types';
import { absolute } from './time';
import type { IconName, Mark } from './mark';
import { docUrl } from './site';
import { names, partlyBack, summary as containers, visitorsServed } from './processes';
import { bare } from './power';

/** The first-deploy guide (plan 0012): where every empty state about services points. */
export const DOCS_URL = docUrl('guides/first-deploy/');
/** The read-only MCP guide (plan 0012). */
export const MCP_DOCS_URL = docUrl('guides/mcp/');
export const SEC6_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/security.md';

export type ServiceState = 'published' | 'not_deployed' | 'running' | 'restarting' | 'exited' | 'missing' | 'unknown' | 'moved' | 'stopping' | 'stopped' | 'stop_failed' | 'starting' | 'start_failed';

// The shapes come from the generated API types (docs/api/openapi.json); only the
// state word is narrowed to the words the API documents.
type Schemas = components['schemas'];
type ServiceSchema = Schemas['ServicesListOutput']['services'][number];
export type Service = Omit<ServiceSchema, 'state'> & { state: ServiceState };
export type LastDeploy = NonNullable<ServiceSchema['last_deploy']>;
export type Warning = ServiceSchema['warnings'][number];
/** The warning that the saved memory limit is below what the app used (plan 0067), for the form and the deploy dialogs. */
/** Who may still keep a public port closed: ServerDock's own firewall opens it (plan 0050). */
export const PORT_FIREWALL = "ServerDock's firewall, when it is on, opens the port by itself; another firewall may still block it.";
export const memoryWarnings = (s: Pick<ServiceSchema, 'warnings'> | undefined): string[] => (s?.warnings ?? []).filter((w) => w.code === 'memory_below_use').map((w) => w.message);
export type Exposure = Schemas['SystemExposureOutput'];
export type ExposedContainer = Exposure['containers'][number];
export type CreateInput = Schemas['ServicesCreateInput'];
export type CreateOutput = Omit<Schemas['ServicesCreateOutput'], 'service'> & { service: Service };

export const listServices = (signal?: AbortSignal) => runAction<{ services: Service[] }>('services.list', {}, signal).then((r) => r.services);
export const listProjectRefs = (signal?: AbortSignal) => runAction<{ projects: ProjectRef[] }>('projects.list', {}, signal).then((r) => r.projects);
export const listProjects = (signal?: AbortSignal) => listProjectRefs(signal).then((r) => r.map((p) => p.name));
export const getExposure = (signal?: AbortSignal) => runAction<Exposure>('system.exposure', {}, signal);

// The server checks (system.checks, plan 0009 D16a): supervision, free disk space for DATA and the clock.
export type SystemChecks = Schemas['SystemChecksOutput'];
export type SystemCheck = SystemChecks['checks'][number];
export const getChecks = (signal?: AbortSignal) => runAction<SystemChecks>('system.checks', {}, signal);

const CHECK_WORDS: Record<string, Mark> = {
	warning: { icon: 'warn', word: 'Warning' },
	problem: { symbol: '✕', word: 'Problem' },
	unknown: { symbol: '◌', word: 'Unknown' }
};
/** A word and a symbol for a check state (never colour alone). */
export const checkWord = (state: string) => CHECK_WORDS[state] ?? CHECK_WORDS.unknown;
/** What "Read about ..." says for each check. */
const CHECK_TOPICS: Record<string, string> = { supervised: 'running ServerDock as a service', 'disk-data': 'free disk space' };
export const checkTopic = (id: string) => CHECK_TOPICS[id] ?? 'server checks';
/** The checks that go under Needs attention: anything not ok except the clock, which is a Server card line only. */
export const attentionChecks = (c: SystemChecks | undefined): SystemCheck[] => (c?.checks ?? []).filter((x) => x.id !== 'clock' && x.state !== 'ok');
export const clockCheck = (c: SystemChecks | undefined): SystemCheck | undefined => c?.checks.find((x) => x.id === 'clock');
/** The link is drawn only for an https address. */
export const safeDocs = (u: string | undefined): string | undefined => (u && u.startsWith('https://') ? u : undefined);
const COMMANDS = /(sudo serverdock status|docker image prune|timedatectl)/;
/** A check's text in pieces: the commands in it are shown as code. Everything is text, never HTML. */
export const withCommands = (text: string): { text: string; code: boolean }[] => text.split(COMMANDS).map((t, i) => ({ text: t, code: i % 2 === 1 })).filter((p) => p.text !== '');

const STATES: Record<ServiceState, Mark> = {
	running: { symbol: '●', word: 'Running' },
	restarting: { icon: 'warn', word: 'Restarting' },
	exited: { icon: 'error', word: 'Exited' },
	missing: { symbol: '◆', word: 'Missing' },
	unknown: { symbol: '◌', word: 'Unknown' },
	not_deployed: { symbol: '○', word: 'Not deployed' },
	published: { symbol: '●', word: 'Published' },
	// Moved to another server (plan 0046): stopped, its data kept for the way back.
	moved: { symbol: '→', word: 'Moved' },
	// Stopped by a person (plan 0052).
	stopping: { symbol: '…', word: 'Stopping' },
	stopped: { symbol: '■', word: 'Stopped' },
	stop_failed: { icon: 'error', word: 'Failed to stop' },
	starting: { symbol: '…', word: 'Starting' },
	start_failed: { icon: 'error', word: 'Failed to start' }
};
export const STATE_ORDER: ServiceState[] = ['running', 'published', 'restarting', 'exited', 'missing', 'unknown', 'not_deployed', 'moved', 'stopping', 'stopped', 'stop_failed', 'starting', 'start_failed'];
export function stateInfo(state: string): Mark {
	return STATES[state as ServiceState] ?? STATES.unknown;
}

const DEPLOY_STATUS: Record<string, Mark> = {
	queued: { symbol: '○', word: 'Queued' },
	running: { symbol: '…', word: 'Running' },
	succeeded: { symbol: '✓', word: 'Succeeded' },
	failed: { icon: 'error', word: 'Failed' },
	cancelled: { symbol: '⊘', word: 'Cancelled' },
	superseded: { symbol: '⊘', word: 'Superseded' }
};
export function deployStatusInfo(status: string): Mark {
	return DEPLOY_STATUS[status] ?? { symbol: '◌', word: 'Unknown' };
}

/** The Deploy detail route (step 14). */
export const deployPath = (project: string, name: string, number: number) => `/services/${encodeURIComponent(project)}/${encodeURIComponent(name)}/deploys/${number}`;
export const servicePath = (s: { project: string; name: string }) => `/services/${encodeURIComponent(s.project)}/${encodeURIComponent(s.name)}`;

/** The host the panel was opened on (an IPv6 address keeps its brackets). */
export const panelHost = () => location.hostname;
/** Where an app with this public port is reached, from the address the panel was opened on. */
export const appAddress = (port: number) => `http://${panelHost()}:${port}`;

/**
 * The shares_panel_address warning: the server's text (it knows no host name) plus the
 * address the panel was opened on, which is what the user sees in the address bar.
 * The docs link is rendered next to this text by the pages.
 */
export function sharesPanelText(message: string, port: number | null): string {
	const where = port ? ` This panel was opened on ${panelHost()}, so the app is at ${appAddress(port)}.` : ` This panel was opened on ${panelHost()}.`;
	return message + where;
}

/** The same wording before a service exists (the server's text is built from the port; keep in step with SharesPanelAddressMessage). */
export function sharesPanelDraft(port: number | null): string {
	return sharesPanelText(
		`This app is reachable on the same address as the panel, on ${port ? `port ${port}` : 'the port you choose'}. Browsers share cookies by host name, not by port. ServerDock serves this app over plain HTTP, so the panel's secure cookies are never sent to it. Don't run any other HTTPS service on this address. Once domains arrive, give the panel and your apps their own names.`,
		port
	);
}

/** Common web images and the port they listen on: a suggestion only, never filled in silently. */
const KNOWN_PORTS: Record<string, number> = {
	nginx: 80,
	httpd: 80,
	caddy: 80,
	whoami: 80,
	wordpress: 80,
	grafana: 3000,
	ghost: 2368,
	'uptime-kuma': 3001
};
/** The suggested container port for an image reference, if it is a well-known image. */
export function suggestedPort(imageRef: string): { image: string; port: number } | undefined {
	const ref = imageRef.trim().split('@')[0];
	const last = ref.split('/').pop() ?? '';
	const image = last.split(':')[0];
	const port = KNOWN_PORTS[image];
	return port ? { image, port } : undefined;
}

/** The database let a wrong password in (its own field, beside needs_attention): the lists and the banners say the same. */
export const DATABASE_OPEN = 'This database accepted a wrong password over the network: its own access rules let others in. Correct them inside the database, then deploy it again.';
export const DATABASE_UNCHECKED = 'Whether this database refuses a wrong password could not be checked yet. Every deploy tries it until there is an answer.';

/** What needs attention on a service, one entry per reason (the Overview list). */
export type Attention = { symbol?: string; icon?: IconName; text: string; /** Where its output can be read (plan 0069, D7). */ link?: OutputLink };
export function attentionOf(s: Service): Attention[] {
	const out: Attention[] = [];
	const l = s.last_deploy;
	if (s.restore_held) out.push({ icon: 'warn', text: 'Held after a restore: nothing of it starts by itself until an administrator confirms it or deploys it.' });
	if (l && l.status === 'failed') {
		const safe = l.app_safe === 'yes' ? 'the previous version kept serving' : l.app_safe === 'no' ? 'the app is not safe' : 'whether the app is safe is unknown';
		out.push({ icon: 'error', text: s.stop?.at && s.state !== 'stop_failed' ? `Last deploy #${l.number} failed. The service is still stopped.` : `Last deploy #${l.number} failed (${safe}).` });
	}
	if (s.instances?.length) {
		// Decided from all containers: the state alone is the worst of them.
		const c = containers(s.instances);
		if (c.down.length) out.push({ icon: c.webUp ? 'warn' : 'error', text: `${c.running} of ${c.of} containers run. Not running: ${names(c.down)}. ${visitorsServed(s.instances)}` });
	} else if (s.state === 'missing') out.push({ symbol: '◆', text: 'The live version’s container is missing.' });
	if (!s.instances?.length && s.state === 'exited') out.push({ icon: 'error', text: 'The live version has exited.', link: openLink(s) });
	if (!s.instances?.length && s.state === 'restarting') out.push({ icon: 'warn', text: 'The live version keeps restarting.', link: openLink(s) });
	if (s.state === 'unknown') out.push({ symbol: '◌', text: "ServerDock cannot confirm this service's state with Docker right now." });
	if (s.state === 'stop_failed') out.push({ icon: 'error', text: `It was asked to stop and still runs${s.stop?.reason ? `: ${bare(s.stop.reason)}.` : '.'}` });
	if (s.state === 'start_failed') out.push({ icon: 'error', text: `It was started and is not healthy${s.stop?.reason ? `: ${bare(s.stop.reason)}.` : '.'}` });
	if (s.route_error) out.push({ icon: 'error', text: `Route problem: ${s.route_error}` });
	// The server decides when this shows: until the next successful deploy, or for 24 hours.
	// It names the limit of the deploy whose container was killed (never the live one's), and
	// claims nothing about a restart. With no deploy it says nothing about a limit.
	if (s.oom) {
		const at = absolute(s.oom.at);
		let detail = '';
		if (s.oom.deploy) {
			const limit = s.oom.memory_mb ? `memory limit ${s.oom.memory_mb} MB` : 'no memory limit';
			detail = ` (${s.oom.live ? 'the live version' : `deploy #${s.oom.deploy}, not the live version`}, ${limit})`;
		}
		out.push({ icon: 'error', text: `A process in ${s.service} ran out of memory at ${at}${detail}.`, link: oomLink(s) });
	}
	if (s.database_open) out.push({ icon: 'error', text: DATABASE_OPEN });
	else if (s.database_unchecked) out.push({ icon: 'warn', text: DATABASE_UNCHECKED });
	switch (s.needs_attention) {
		case 'site_files_missing':
			out.push({ icon: 'error', text: 'The site’s files are missing and could not be published again. Open it and use Redeploy.' });
			break;
		case 'delete_interrupted':
			out.push({ icon: 'warn', text: 'A delete did not finish. Delete the service again to finish it.' });
			break;
		case 'versions_kept':
			out.push({ icon: 'warn', text: 'A deploy or an upgrade was left unfinished: two versions may be running, or a database helper could not be removed. ServerDock settles this by itself; try again once the service has settled.' });
			break;
		case 'delete_confirm_again':
			out.push({ icon: 'warn', text: 'A delete of this service did not run: the sign-in that queued it had ended. Nothing was deleted. Open the service and use Delete again.' });
			break;
		case 'restore_interrupted':
			out.push({ icon: 'error', text: 'A database restore did not finish, so the database may be partly restored. Open it under Databases and restore again.' });
			break;
		case 'previous_version_down':
			{
				const partly = partlyBack(s.instances);
				out.push(partly ? { icon: 'warn', text: partly } : { icon: 'error', text: 'A stop-first deploy failed and the previous version did not come back. Deploy again or roll back.' });
			}
			break;
		case undefined:
		case '':
			break;
		default:
			out.push({ icon: 'warn', text: 'This service needs attention.' });
	}
	return out;
}

export const VERSIONS_KEPT_FRAGMENT = 'two versions of this service may be running';
/** A refused action's message; the versions_kept refusal gets the next step added. */
export function actionMessage(message: string): string {
	if (!message.includes(VERSIONS_KEPT_FRAGMENT)) return message;
	// An older message ends with "try again afterwards": say it once, with the next step. A newer one says its own.
	const rest = message.replace(/[;,.]?\s*try again afterwards\.?\s*$/i, '');
	if (/try again/i.test(rest)) return rest;
	return `${rest.replace(/[.\s]+$/, '')}. Try again once the service has settled.`;
}

/** Maps a load error to the page's message; a 401 goes to the Signed-out screen and returns undefined. */
export async function loadErrorMessage(e: unknown): Promise<string | undefined> {
	if (e instanceof DOMException && e.name === 'AbortError') return undefined;
	if (!(e instanceof ApiError)) throw e;
	if (e.status === 401) {
		await goto(`/signed-out?reason=${signedOutReason(e.code)}`);
		return undefined;
	}
	return e.code === 'network' ? UNREACHABLE : e.message;
}

// ---- the service detail page (plan 0004 step 13) --------------------------------

export type DeployItem = Schemas['DeploysListOutput']['deploys'][number];
export type QueuedDeploy = Schemas['ServicesDeployOutput'];
export type ServiceChange = Omit<Schemas['ServicesSetPublicPortOutput'], 'service'> & { service: Service };

export const getService = (ref: string, signal?: AbortSignal) => runAction<Service>('services.get', { service: ref }, signal);
export const listDeploys = (ref: string, signal?: AbortSignal) => runAction<{ deploys: DeployItem[] }>('deploys.list', { service: ref }, signal).then((r) => r.deploys);

/** One result per deploy: word plus symbol, never colour alone. */
export function deployResult(d: DeployItem, neverLive = false): Mark {
	switch (d.status) {
		case 'queued':
			return { symbol: '○', word: 'Queued' };
		case 'running':
			return { symbol: '…', word: 'Running' };
		case 'superseded':
			return { symbol: '⊘', word: d.superseded_by ? `Superseded by #${d.superseded_by}` : 'Superseded' };
		case 'cancelled':
			return { symbol: '⊘', word: 'Cancelled' };
		case 'failed':
			if (d.reason_code === 'interrupted') return { symbol: '◌', word: 'Interrupted' };
			if (d.app_safe === 'yes') return { icon: 'error', word: 'Failed · app safe' };
			if (d.app_safe === 'no') return { icon: 'error', word: 'Failed · app not safe' };
			// A first version that failed had no app to be safe or not.
			return { icon: 'error', word: neverLive ? 'Failed' : 'Failed · app safety unknown' };
		case 'succeeded':
			return d.active ? { symbol: '●', word: 'Live' } : { symbol: '○', word: 'Replaced' };
		default:
			return { symbol: '◌', word: 'Unknown' };
	}
}

/** Only a deploy that was once live, and is not live now, can be rolled back to. */
/** ...unless its image was deleted and cannot be pulled again (built here, or no digest): the server refuses it with a 409. */
/** Nothing of the app is started from here: it was moved away, or a restore holds it and only an administrator ends that. */
export const cannotStart = (s: { state?: string; restore_held?: boolean; move_left?: string } | undefined, admin: boolean) => s?.state === 'moved' || !!s?.move_left || (!admin && !!s?.restore_held);

/** Kept only: moved away, or left by a move that failed. Its page is its history and Delete (plan 0046). */
export const isKept = (s: { state?: string; move_left?: string } | undefined) => s?.state === 'moved' || !!s?.move_left;

/** Whether what a server holds is known now: this one, or one that is connected and checked. */
export const sureOfServer = (s: { server?: string; server_status?: string }) => !s.server || s.server === 'local' || s.server_status === 'connected';

/** Said where a moved app would be started or changed to run here (plan 0046). */
export const MOVED_REASON = 'This app was moved to another server, so it cannot be changed to run here.';

export const LEFT_REASON = 'A move that failed left this app behind, so nothing of it can be changed or started.';

export const canRollBackTo = (d: DeployItem) => d.was_live && !d.active && d.rollback !== 'unavailable';

const STAGES: Record<string, string> = {
	pull: 'pulling the image',
	check: 'checks',
	maintenance: 'maintenance page',
	stop_old_first: 'stopping the old version',
	convert: 'copying the data into the new version',
	before_deploy: 'command before going live',
	start: 'starting the new version',
	health: 'health check',
	extract: 'publishing the files',
	switch: 'switching traffic',
	commit: 'recording the switch',
	drain: 'draining the old version',
	stop_old: 'stopping the old version',
	after_deploy: 'command after the deploy',
	done: 'done'
};
/** What a deploy got to, from its stage and status (the stage list itself is the Deploy page's). */
export function stagesSummary(d: DeployItem): string {
	const at = d.stage ? (STAGES[d.stage] ?? d.stage) : '';
	switch (d.status) {
		case 'succeeded':
			return 'All stages done';
		case 'queued':
			return 'Waiting to start';
		case 'running':
			return at ? `Now: ${at}` : 'Starting';
		default:
			return at ? `Stopped at: ${at}` : 'Stopped before the first stage';
	}
}

// "by you" in the deploys table, as the Overview says it (the deploy detail capitalises it).
const TRIGGERS: Record<string, string> = { user: 'you', token: 'API token', mcp: 'MCP client', webhook: 'Webhook', system: 'ServerDock itself' };
/** `by` is the person or token by name (plan 0039); `mine`, the signed-in name, reads "you". */
export const triggeredBy = (d: DeployItem, mine?: string) =>
	d.kind === 'auto_update' ? 'Auto-update' : d.by ? (d.triggered_by === 'user' && d.by === mine ? 'you' : plainName(d.by)) : (TRIGGERS[d.triggered_by ?? ''] ?? 'Unknown');

export const KIND_WORDS: Record<string, string> = { deploy: 'Deploy', redeploy: 'Redeploy', rollback: 'Rollback', auto_update: 'Auto-update' };

export function strategyWord(s: string): string {
	return s === 'stop_first' ? 'Stop-first' : 'Blue-green';
}
/** What a deploy does to the running app, by strategy. */
export function strategyConsequence(s: string): string {
	return s === 'stop_first'
		? 'This service is stop-first: the app is briefly down while the old version stops and the new one starts.'
		: 'This service is blue-green: the app keeps serving until the new version is healthy, then traffic switches.';
}

/** What a rollback does to the running app: it keeps the strategy the target deploy recorded, not the service's current one. */
export function rollbackConsequence(strategy: string, target: number): string {
	return strategy === 'stop_first'
		? `This rollback keeps the strategy deploy #${target} recorded, stop-first: the app is briefly down while the old version stops and the target starts.`
		: `This rollback keeps the strategy deploy #${target} recorded, blue-green: the app keeps serving until the target is healthy, then traffic switches.`;
}

/** The health check in one sentence. */
export function healthText(s: Service): string {
	const h = s.health;
	const tail = `Gives up after ${h.timeout_s} s; needs ${h.passes} passing ${h.passes === 1 ? 'check' : 'checks'} in a row.`;
	if (h.kind === 'http') return `HTTP: ${h.path || '/'} on port ${s.container_port ?? '?'} answers with success. ${tail}`;
	if (h.kind === 'tcp') return `TCP: port ${s.container_port ?? '?'} accepts connections. ${tail}`;
	return 'Stays running: no port check.';
}

/** The repository of an image reference (no tag, no digest), for the dialogs' wording. */
export function repositoryOf(ref: string): string {
	const noDigest = ref.split('@')[0];
	const slash = noDigest.lastIndexOf('/');
	const colon = noDigest.lastIndexOf(':');
	return colon > slash ? noDigest.slice(0, colon) : noDigest;
}

/** A whole number in [lo, hi] from a form field: undefined when empty, 'bad' when not valid. */
export function intField(v: string, lo: number, hi: number): number | 'bad' | undefined {
	const t = v.trim();
	if (t === '') return undefined;
	if (!/^\d{1,5}$/.test(t)) return 'bad';
	const n = Number(t);
	return n < lo || n > hi ? 'bad' : n;
}

/** The shape of services.update's input that the Settings form sends. */
export type UpdateInput = Schemas['ServicesUpdateInput'];

/** A refused change under the words for it, such as "Not saved: ". */
export const notDone = (prefix: string, e: ApiError) => unlessLost(e.code, prefix, mutationMessage(e));

/** What a service-detail action failure says: a network failure is not a "nothing changed" claim. */
export function mutationMessage(e: ApiError): string {
	if (e.code === 'network') return NETWORK_MESSAGE;
	return actionMessage(e.message);
}

// ---- the deploy detail page (plan 0004 step 14) ---------------------------------

export type DeployGet = Schemas['DeploysGetOutput'];
export type DeployLog = Schemas['DeploysLogOutput'];
export type StageItem = DeployGet['stages'][number];
export type CancelResult = Schemas['DeploysCancelOutput'];

export const getDeploy = (ref: string, number: number, signal?: AbortSignal) => runAction<DeployGet>('deploys.get', { service: ref, number }, signal);
export const getDeployLog = (ref: string, number: number, signal?: AbortSignal) => runAction<DeployLog>('deploys.log', { service: ref, number }, signal);
export const cancelDeploy = (ref: string, number: number) => runAction<CancelResult>('deploys.cancel', { service: ref, number });

/** Not finished yet: the page polls while this is true. */
export const isUnfinished = (status: string) => status === 'queued' || status === 'running';

/** How often the page asks while a deploy runs and is visible: 2 s, 5 s once a pull has run 2 minutes. */
export const POLL_FAST_MS = 2000;
export const POLL_SLOW_MS = 5000;
export const PULL_SLOW_AFTER_MS = 120_000;
/** Data older than this, or a failed poll, is shown as "Status unknown". */
export const STALE_AFTER_MS = 10_000;
export const pollDelay = (pullSince: number | undefined, now: number) => (pullSince !== undefined && now - pullSince >= PULL_SLOW_AFTER_MS ? POLL_SLOW_MS : POLL_FAST_MS);

const STAGE_LABELS: Record<string, string> = {
	pull: 'Pull the image',
	check: 'Checks',
	maintenance: 'Show the maintenance page',
	stop_old_first: 'Stop the old version first',
	convert: 'Copy the data into the new version',
	before_deploy: 'Command before going live',
	start: 'Start the new version',
	health: 'Health check',
	extract: 'Publish the files',
	switch: 'Switch traffic',
	commit: 'Record the switch',
	drain: 'Drain the old version',
	stop_old: 'Retire the old version',
	after_deploy: 'Command after the deploy'
};

/** The same stages in a sentence ("Deploy #4: health check started."): never an imperative. */
const STAGE_NOUNS: Record<string, string> = {
	pull: 'image pull',
	check: 'checks',
	maintenance: 'maintenance page',
	stop_old_first: 'first stop of the old version',
	convert: 'copy of the data into the new version',
	before_deploy: 'command before going live',
	start: 'start of the new version',
	health: 'health check',
	extract: 'publishing of the files',
	switch: 'traffic switch',
	commit: 'recording of the switch',
	drain: 'draining of the old version',
	stop_old: 'retirement of the old version',
	after_deploy: 'command after the deploy'
};
export const stageNoun = (stage: string) => STAGE_NOUNS[stage] ?? stage;
export const stageLabel = (stage: string) => STAGE_LABELS[stage] ?? stage;

export const RETRY_PREFIX = 'waiting to retry';
/** A pull (or other stage) that failed with a transient error and waits for its next attempt. */
export const isRetrying = (s: StageItem) => s.state === 'pending' && (s.detail ?? '').startsWith(RETRY_PREFIX);

/** One stage as word plus symbol; a stage that never ran on a finished deploy is Skipped. */
export function stageView(s: StageItem, deployFinished: boolean): Mark {
	if (isRetrying(s) && !deployFinished) return { symbol: '○', word: 'Waiting to retry' };
	switch (s.state) {
		case 'ok':
			return { symbol: '✓', word: 'Done' };
		case 'failed':
			return { icon: 'error', word: 'Failed' };
		case 'skipped':
			return { symbol: '—', word: 'Skipped' };
		case 'running':
			return { symbol: '…', word: 'Running' };
		default:
			return deployFinished ? { symbol: '—', word: 'Skipped' } : { symbol: '○', word: 'Waiting' };
	}
}

/** The stage the deploy is in now: the running one, else the one waiting to retry, else deploys.stage. */
export function currentStage(d: DeployGet): string {
	return d.stages.find((s) => s.state === 'running')?.stage ?? d.stages.find((s) => isRetrying(s))?.stage ?? d.deploy.stage ?? '';
}

export function formatBytes(n: number): string {
	if (!Number.isFinite(n) || n < 0) return '0 B';
	const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
	let i = 0;
	let v = n;
	while (v >= 1024 && i < units.length - 1) {
		v /= 1024;
		i++;
	}
	return `${i === 0 ? v : v.toFixed(v >= 100 ? 0 : 1)} ${units[i]}`;
}

/** The pull's progress in words (the <progress> is not a live region, so this text is not announced). */
export function pullText(p: NonNullable<DeployGet['progress']> | null | undefined): string {
	if (!p) return 'Waiting for the registry to report progress.';
	const layers = p.layers > 0 ? ` · ${p.layers_done} of ${p.layers} layers` : '';
	const size = p.bytes_total > 0 ? `${formatBytes(p.bytes)} of ${formatBytes(p.bytes_total)} (${Math.min(100, Math.floor((p.bytes / p.bytes_total) * 100))}%)` : p.bytes > 0 ? `${formatBytes(p.bytes)} downloaded, total size not known yet` : 'Size not known yet';
	return `${size}${layers}${p.status ? ` · ${p.status}` : ''}`;
}

/** The number of the deploy that was live before deploy `n` (what "kept serving" means), from the history. */
export function previousLive(deploys: DeployItem[], n: number): number | undefined {
	let best: number | undefined;
	for (const d of deploys) if (d.number < n && d.was_live && (best === undefined || d.number > best)) best = d.number;
	return best;
}

export type AppSafety = {
	symbol?: string;
	icon?: IconName;
	/** For the "Your app" line: "safe, #2 kept serving." */
	text: string;
	/** For an announcement: "Your app is safe: #2 kept serving." */
	sentence: string;
};
/** No version before n was ever live. The list is the newest 50: a full one that does not reach #1 cannot tell. */
export const neverLiveBefore = (list: DeployItem[], n: number) => (list.length < 50 || list.some((d) => d.number === 1)) && previousLive(list, n) === undefined;
const UNSURE = 'ServerDock could not confirm whether the previous version kept serving. Check the service before relying on it.';
function verdict(mark: { symbol?: string; icon?: IconName }, lead: 'safe' | 'not safe' | 'unknown', detail: string): AppSafety {
	return { ...mark, text: `${lead}, ${detail}`.replace(/^unknown, /, 'unknown: ').replace(/^not safe, /, 'not safe: '), sentence: `Your app ${lead === 'unknown' ? 'status is' : 'is'} ${lead}: ${detail}` };
}
const plain = (symbol: string, text: string): AppSafety => ({ symbol, text, sentence: `Your app: ${text}` });

/** Did the deploy start (a stage ran) before it ended? A superseded or cancelled deploy can have been running. */
export function hasStarted(d: DeployGet): boolean {
	return !!d.deploy.started_at || d.stages.some((s) => s.state !== 'pending' && s.state !== 'skipped');
}

/** "Your app: …" in words, by what the deploy did to it. The server's app_safe decides for every ended deploy that did not succeed. */
export function appSafetyText(d: DeployGet['deploy'], previous?: number, started = true, stopped = false): AppSafety {
	// Plan 0052: nothing serves while the service is stopped, so nothing is said to.
	if (stopped && (d.status === 'queued' || d.status === 'running')) return plain('…', 'the service is stopped. It runs again when this deploy succeeds.');
	if (d.status === 'queued') return plain('○', 'nothing has changed yet. The current version keeps serving while this deploy waits.');
	if (d.status === 'running') {
		return d.strategy === 'stop_first'
			? plain('…', 'stop-first: the app goes down briefly once the old version is stopped, until the new one is healthy.')
			: plain('…', 'the current version keeps serving until the new one is healthy, then traffic switches.');
	}
	if (d.status === 'succeeded') return d.active ? plain('●', 'the new version is live.') : plain('○', 'this version was live and has since been replaced.');
	// previous 0: the history holds no version that was ever live before this one.
	if (d.status === 'failed' && previous === 0 && d.app_safe === 'unknown' && d.reason_code !== 'interrupted') return plain('○', 'nothing was taken down: no version of this app was live before this deploy.');
	const kept = previous ? `#${previous} kept serving.` : 'the previous version kept serving.';
	switch (d.app_safe) {
		case 'yes':
			return verdict({ symbol: '✓' }, 'safe', kept);
		case 'no':
			return verdict({ icon: 'error' }, 'not safe', `the previous version${previous ? ` (#${previous})` : ''} is not serving.${d.strategy === 'stop_first' ? ' Stop-first stops the old version before the new one starts.' : ''} Deploy again or roll back to a version that was live.`);
		case 'unknown':
			return verdict({ symbol: '◌' }, 'unknown', UNSURE);
		default:
			// No verdict recorded: only a deploy that never started is known to have changed nothing.
			if ((d.status === 'cancelled' || d.status === 'superseded') && !started) return plain('○', 'not changed: this deploy never started. Nothing was changed.');
			return verdict({ symbol: '◌' }, 'unknown', UNSURE);
	}
}

/** A sentence from a server text: first letter capital, a full stop unless it ends with punctuation. */
export function sentence(text: string): string {
	const t = text.trim();
	if (!t) return '';
	const c = t[0].toUpperCase() + t.slice(1);
	return /[.!?]$/.test(c) ? c : c + '.';
}

/** Why a superseded deploy ended: stopped mid-run, or replaced in the queue before it started. */
export function supersededText(d: DeployGet): string {
	const by = d.deploy.superseded_by ? `#${d.deploy.superseded_by}` : 'a newer deploy';
	return hasStarted(d) ? `Stopped and replaced by ${by}.` : `Replaced in the queue by ${by} before it started.`;
}

/** What became of the new container, from the stages (deploys.get does not return its id). */
export function newContainerText(d: DeployGet): string {
	const start = d.stages.find((s) => s.stage === 'start');
	const finished = !isUnfinished(d.deploy.status);
	if (!start || start.state === 'pending' || start.state === 'skipped') return finished ? 'None was started.' : 'Not started yet.';
	if (start.state === 'failed') return 'It could not be started.';
	if (start.state === 'running') return 'Starting.';
	if (d.deploy.status === 'succeeded') return d.deploy.active ? 'Running: this is the live version.' : 'It was the live version and has since been replaced.';
	if (finished) return 'It was started, then removed because the deploy did not finish.';
	return 'Started.';
}

/** Why Cancel cannot be used now, or null when it can. */
export function cancelReason(d: DeployGet, cancelAsked: boolean): string | null {
	if (!isUnfinished(d.deploy.status)) return null;
	if (d.cancellable) return null;
	if (cancelAsked) return 'Cancel was requested. The deploy stops at its next safe point.';
	switch (d.deploy.stage) {
		case 'switch':
		case 'commit':
			return 'Traffic is being switched to the new version. This cannot be stopped safely, and it takes a moment.';
		case 'drain':
		case 'stop_old':
		case 'done':
			return 'The new version is already serving and the old one is being retired. This cannot be stopped.';
		default:
			return 'This deploy cannot be cancelled now.';
	}
}

/** What is announced when the data changes: one status line per stage change, one alert for a failure. */
export function announcementFor(prev: DeployGet | undefined, next: DeployGet, previous?: number): { status?: string; alert?: string } {
	if (!prev) return {};
	const n = next.deploy.number;
	const wasOpen = isUnfinished(prev.deploy.status);
	if (!isUnfinished(next.deploy.status)) {
		if (!wasOpen) return {};
		const app = appSafetyText(next.deploy, previous, hasStarted(next));
		switch (next.deploy.status) {
			case 'succeeded':
				return { status: `Deploy #${n} succeeded. The new version is live.` };
			case 'failed': {
				const interrupted = next.deploy.reason_code === 'interrupted';
				const head = `Deploy #${n} ${interrupted ? 'was interrupted' : 'failed'}`;
				const why = next.deploy.reason ? `. ${sentence(next.deploy.reason)}` : '.';
				return { alert: `${head}${why} ${app.sentence}` };
			}
			case 'cancelled':
				// A deploy that left the app not safe is a failure the user must hear at once.
				return next.deploy.app_safe === 'no' ? { alert: `Deploy #${n} was cancelled. ${app.sentence}` } : { status: `Deploy #${n} was cancelled.` };
			case 'superseded': {
				const text = `Deploy #${n}: ${supersededText(next).replace(/^S/, 's').replace(/^Replaced/, 'replaced')}`;
				return next.deploy.app_safe === 'no' ? { alert: `${text} ${app.sentence}` } : { status: text };
			}
			default:
				return {};
		}
	}
	const a = stageKey(prev);
	const b = stageKey(next);
	if (a === b) return {};
	const stage = currentStage(next);
	if (!stage) return {};
	const noun = stageNoun(stage);
	const retry = next.stages.find((s) => s.stage === stage && isRetrying(s));
	if (retry) {
		const m = /\(attempt (\d+) of (\d+)\)/.exec(retry.detail ?? '');
		return { status: `Deploy #${n}: ${noun} did not succeed. Waiting to retry${m ? `, attempt ${m[1]} of ${m[2]}` : ''}.` };
	}
	return { status: `Deploy #${n}: ${noun} started.` };
}

/** Changes only when the deploy moves to another stage, or to another attempt of one: never on a progress tick. */
export function stageKey(d: DeployGet): string {
	if (!isUnfinished(d.deploy.status)) return `final:${d.deploy.status}`;
	const stage = currentStage(d);
	const retry = d.stages.find((s) => s.stage === stage && isRetrying(s));
	const m = retry ? /\(attempt (\d+) of/.exec(retry.detail ?? '') : null;
	return `${d.deploy.status}:${stage}${retry ? `:retry${m ? m[1] : ''}` : ''}`;
}

const LOG_SEPARATOR = '--- container output (';
/**
 * Splits a deploy log into what ServerDock wrote (the header and stage lines) and the
 * container's output. The separator line is the first of its kind: the header comes before
 * any container output, so a container that prints a line like it cannot move the split.
 */
export function splitLog(text: string): { header: string; output: string } {
	const at = text.startsWith(LOG_SEPARATOR) ? 0 : text.indexOf('\n' + LOG_SEPARATOR);
	if (at < 0) return { header: '', output: text };
	const start = at === 0 ? 0 : at + 1;
	const eol = text.indexOf('\n', start);
	return { header: text.slice(0, start).replace(/\n+$/, ''), output: eol < 0 ? '' : text.slice(eol + 1) };
}

/** The last `n` lines of the container output. */
export function tailLines(output: string, n: number): string {
	const lines = output.split('\n');
	if (lines.length && lines[lines.length - 1] === '') lines.pop();
	return lines.slice(-n).join('\n');
}

// ---- M3b: resources, storage, registries, the Docker card (plan 0005 steps 13 and 14) ----

export type Mount = NonNullable<ServiceSchema['volumes']>[number];
export type SetVolumesInput = Schemas['ServicesSetVolumesInput'];
export type SetResourcesInput = Schemas['ServicesSetResourcesInput'];
export type Registry = Schemas['RegistriesListOutput']['registries'][number];
export type RegistrySetInput = Schemas['RegistriesSetInput'];
export type DockerInfo = Schemas['SystemDockerOutput'];
export type DeleteResult = Schemas['ServicesDeleteResultOutput'];
export type DeleteOutput = Schemas['ServicesDeleteOutput'];
export type DockerAckOutput = Schemas['SystemDockerAckOutput'];

export const getDocker = (signal?: AbortSignal) => runAction<DockerInfo>('system.docker', {}, signal);
export const ackDocker = (version: string) => runAction<DockerAckOutput>('system.docker_ack', { version });

export const DOCKER_N13_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/security.md';
export const BIND_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/architecture.md';
export const REGISTRY_DOCS_URL = 'https://github.com/Docker-Hunterpedia/serverdock/blob/main/docs/architecture.md';

/** What changed since the live deploy, in words (services.get's pending_changes). */
const PENDING_WORDS: Record<string, string> = {
	environment: 'variables',
	files: 'config files',
	storage: 'storage',
	memory: 'memory limit',
	cpus: 'CPU limit',
	no_new_privileges: 'no new privileges',
	copies: 'copies',
	processes: 'workers'
};
export function pendingText(list: string[] | undefined): string {
	const words = (list ?? []).map((p) => PENDING_WORDS[p] ?? p);
	if (words.length === 0) return '';
	const joined = words.length === 1 ? words[0] : `${words.slice(0, -1).join(', ')} and ${words[words.length - 1]}`;
	return `Saved, not deployed yet: ${joined}. The next deploy applies ${words.length === 1 ? 'it' : 'them'}.`;
}

/** A memory limit in a table cell. */
export const memoryText = (mb: number | undefined) => (mb ? `${mb.toLocaleString('en-US')} MB limit` : 'No limit');
/** A CPU limit (thousandths of a CPU) as "0.5". */
export const cpusText = (milli: number | undefined) => (milli ? String(milli / 1000) : '');

/** The OOM line of the Services list and Overview: the fact (last_oom_at), whatever the entry shows. */
export const oomWhen = (s: { last_oom_at?: string }) => (s.last_oom_at ? absolute(s.last_oom_at) : '');

/** The Docker card's facts and warnings. */
export const dockerVersionLine = (d: DockerInfo) => `${d.engine ?? 'unknown'}${d.api ? ` (API ${d.api})` : ''}`;

/** A mount as one phrase: "data at /var/lib/postgresql/data, read-write". */
export function mountText(m: Mount): string {
	const src = m.kind === 'bind' ? `${m.path ?? '?'} (bind)` : (m.name ?? '?');
	return `${src} at ${m.target}, ${m.read_only ? 'read-only' : 'read-write'}`;
}
export const isWritable = (m: Mount) => !m.read_only;

/** The sentence the Storage page and Deploy now say about stop-first, from the saved mounts. */
export function stopFirstReason(mounts: Mount[] | undefined): string {
	const w = (mounts ?? []).find(isWritable);
	if (!w) return '';
	const where = w.kind === 'bind' ? w.path : w.name;
	return `Stop-first is forced: this service has a writable mount (${where} at ${w.target}), and two versions must never write to the same data. Make every mount read-only or remove them to use blue-green again.`;
}

/** An image reference as text parts, each ending at a "/", ":" or "." so the page can offer a line break (a wbr) after it: a long reference then wraps at those points, never in the middle of a word. */
export const breakable = (s: string): string[] => s.match(/[^/:.]*[/:.]?/g)?.filter(Boolean) ?? [s];

/** An image reference split for a table cell, with fewer break points than `breakable`: after each "/" and before the
 * tag (":tag") or digest ("@sha256:…"), so "registry.example.com/shop/api:2.4.1" wraps into a few path parts and the
 * tag, never after every dot. A digest also breaks after its colon, as its hex is long. */
export function imageParts(s: string): string[] {
	const slash = s.lastIndexOf('/');
	const at = s.indexOf('@', slash + 1);
	const cut = at >= 0 ? at : s.indexOf(':', slash + 1);
	const path = cut >= 0 ? s.slice(0, cut) : s;
	const parts = path.match(/[^/]*\/?/g)?.filter(Boolean) ?? [path];
	if (cut >= 0) {
		const rest = s.slice(cut);
		parts.push(...(at >= 0 ? (rest.match(/[^:]*:?/g)?.filter(Boolean) ?? [rest]) : [rest]));
	}
	return parts;
}
