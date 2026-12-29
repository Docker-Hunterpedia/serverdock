// Why a deploy or a build failed (plan 0055, D1 to D6): the fixed code the server stored, in plain words, with the fix
// ServerDock has for it and a question for the person's own AI. Pure functions and no runtime import: the unit test
// runs this file with Node, and it reads the codes of the Go files to see that none is missing here.

export type Kind = 'deploy' | 'build';

/** A fix that is a link: a page, and words that say it opens one. */
export type WhyLink = { href: string; label: string };
export type Why = {
	/** The plain sentence; undefined: there is none, and the server's reason is what there is to say. */
	text?: string;
	/** A button ServerDock can press itself. */
	fix?: 'raise' | 'deploy';
	/** With fix 'raise': the new limit. */
	toMB?: number;
	links: WhyLink[];
	/** One sentence: why there is no button, or what to do. */
	note?: string;
	question: string;
};

/** Which request runs the version that failed again (D4). */
export type Again = 'deploy' | 'git' | 'redeploy';

export type DeployFacts = {
	kind: string;
	reason_code?: string;
	stage?: string;
	number: number;
};
export type ServiceFacts = {
	server?: string;
	git?: unknown;
	replicas?: number;
	processes?: unknown[];
	memory_mb?: number;
	active_deploy?: number | null;
};

export type DeployInput = {
	project: string;
	name: string;
	deploy: DeployFacts;
	/** The limit the failed deploy ran with. */
	limitMB?: number;
	/** The settings serverdock.toml set for it. */
	fileKeys?: string[];
	/** Undefined while the app has not been read, or could not be: no button then. */
	service?: ServiceFacts;
	/** This is the app's newest deploy; undefined: not known. */
	newest?: boolean;
	/** This server's memory, when known. */
	hostMB?: number;
	admin: boolean;
	/** A folder of the server is mounted and the person is a member. */
	folder?: boolean;
	/** Nothing of the app is started from here (moved away, or held). */
	noStart?: boolean;
	/** Whether the person may open a page. */
	open?: (href: string) => boolean;
};

// --- the question (D5): fixed words, names, numbers, the stage, the code and the limit. Never the server's reason,
// an image reference, a domain, a variable or a server's name: these functions are not given them. ---

const SAID: Record<string, string> = {
	health_timeout: 'the app started but did not answer its health check in time',
	exited: 'the app stopped by itself',
	pull_failed: 'the image could not be downloaded',
	pull_stalled: 'the download of the image stopped moving',
	timeout: 'it took too long and was stopped',
	interrupted: 'ServerDock stopped while it was running',
	shutdown: 'ServerDock shut down while it was running',
	disk_full: "the server's disk is full",
	wrong_arch: 'the image is for another kind of processor',
	env_lost: "the app's variables are missing",
	env_gone: "the app's variables are missing",
	command_failed: 'a command before or after the deploy failed',
	command_timeout: 'a command before or after the deploy took too long',
	server_offline: 'its server was not connected',
	server_disconnected: 'the connection to its server was lost',
	agent_too_old: 'ServerDock on its server is too old',
	build_oom: 'the build ran out of memory',
	token_lost: 'the git token was lost',
	source_gone: 'the code to build is no longer there',
	build_failed: 'the build command failed'
};

/** Codes with no sentence of their own: the stored reason is shown on the page, and only there. */
export const STORED_ONLY = [
	'docker', 'ip_pool_exhausted', 'app_subnet', 'policy', 'network', 'name_conflict', 'start_failed', 'superseded', 'cancelled',
	'db', 'denied', 'versions_kept', 'switch_failed', 'commit_failed', 'bad_snapshot', 'image_mismatch', 'major_version',
	'env_unreadable', 'config_unreadable', 'internal', 'server_revoked', 'server_syncing', 'instance_changed', 'job_failed',
	'image_gone', 'site_files', 'no_index', 'files_lost', 'files_gone', 'files_unreadable', 'files_failed',
	'maintenance_failed', 'stop_failed', 'project_net', 'precheck', 'builder', 'load_failed', 'transfer_failed',
	'builder_offline', 'config', 'deploy_not_queued', 'warning'
];

/** Every code with a sentence of its own. */
export const TABLE_CODES = ['oom', ...Object.keys(SAID)];

const has = <T>(o: Record<string, T>, k: string) => Object.hasOwn(o, k);

const STAGE_WORDS: Record<string, string> = {
	pull: 'Pull the image',
	check: 'Check',
	before_deploy: 'Command before going live',
	start: 'Start the new version',
	health: 'Health check',
	switch: 'Switch traffic',
	after_deploy: 'Command after the deploy'
};
const BUILD_STAGE_WORDS: Record<string, string> = { builder: 'starting the builder', precheck: 'checking the git host', config: 'reading serverdock.toml', build: 'building', load: 'loading the image', deploy: 'queuing the deploy' };

export function question(kind: Kind, project: string, name: string, number: number, stage: string | undefined, code: string | undefined, limitMB?: number): string {
	const c = code ?? '';
	const words = kind === 'deploy' ? STAGE_WORDS : BUILD_STAGE_WORDS;
	const thing = kind === 'deploy' ? 'Deploy' : 'Build';
	const at = stage && has(words, stage) ? ` at "${words[stage]}"` : '';
	let why: string;
	if (c === 'oom') why = limitMB ? `: the app reached its ${limitMB} MB memory limit` : ': the server ran out of memory while the app started';
	else if (has(SAID, c)) why = `: ${SAID[c]}`;
	else if (STORED_ONLY.includes(c)) why = " for a reason that ServerDock's tools report";
	else why = ' for a reason ServerDock did not recognise';
	return (
		`My app ${project}/${name} failed to ${kind} on ServerDock. ${thing} ${number} stopped${at}${why}. ` +
		`Use ServerDock's tools to see why the ${kind} failed and what changed since the last version that went live. ` +
		`If your access allows it, also read the log of ${kind} ${number}. Then tell me what to change. Do not change anything yet.`
	);
}

// --- the page (D2) ---

const mb = (n: number) => `${n.toLocaleString('en-US')} MB`;
const serviceHref = (project: string, name: string) => `/services/${encodeURIComponent(project)}/${encodeURIComponent(name)}`;
const serverName = (server: string | undefined) => server || 'local';

/** Which request runs the failed version again; undefined: none does, and no button is offered. */
export function againCall(i: DeployInput): Again | undefined {
	const s = i.service;
	if (!s || !i.newest || i.noStart) return;
	if (i.deploy.kind === 'redeploy') return s.active_deploy ? 'redeploy' : undefined;
	// A member may not build or pull for an app with a folder of the server.
	if (i.deploy.kind !== 'deploy' || i.folder) return;
	return s.git ? 'git' : 'deploy';
}

function sentenceFor(i: DeployInput): string | undefined {
	const code = i.deploy.reason_code ?? '';
	const server = serverName(i.service?.server);
	const on = server === 'local' ? 'this server' : `the server ${server}`;
	switch (code) {
		case 'oom':
			return i.limitMB ? `The app stopped because it reached its ${mb(i.limitMB)} memory limit.` : 'The server ran out of memory while the app started.';
		case 'health_timeout':
			return 'The app started but did not answer its health check in time.';
		case 'exited':
			return 'The app stopped by itself. Its log below usually says why.';
		case 'pull_failed':
			return 'The image could not be downloaded. The name may be wrong, or the registry needs a sign-in.';
		case 'pull_stalled':
			return 'The download of the image stopped moving.';
		case 'timeout':
			return 'The deploy took longer than it may, so it was stopped.';
		case 'interrupted':
			return 'ServerDock stopped while this deploy was running, so it cannot say how far it got.';
		case 'shutdown':
			return 'ServerDock shut down while this deploy was running.';
		case 'disk_full':
			return "The server's disk is full.";
		case 'wrong_arch':
			return 'The image is for another kind of processor.';
		case 'env_lost':
		case 'env_gone':
			return "The app's variables are missing.";
		case 'command_failed':
			return 'The command before or after the deploy failed.';
		case 'command_timeout':
			return 'The command before or after the deploy took too long.';
		case 'server_offline':
			return `The deploy needs ${on}, which was not connected.`;
		case 'server_disconnected':
			return `The connection to ${on} was lost during the deploy.`;
		case 'agent_too_old':
			return `ServerDock on ${on} is too old for this deploy.`;
	}
}

/** Why the limit cannot be doubled with a button, or undefined when it can. */
function raiseNo(i: DeployInput, s: ServiceFacts, call: Again | undefined): string | undefined {
	const settings = 'Change the limit in Settings › Resources.';
	if (!call) return settings;
	if (i.fileKeys?.includes('app.memory')) return 'The limit comes from serverdock.toml: change it there.';
	if (serverName(s.server) !== 'local') return `This app runs on another server. ${settings}`;
	if ((s.replicas ?? 1) > 1 || s.processes?.length) return `This app runs more than one container. ${settings}`;
	if (!i.hostMB) return `ServerDock cannot read this server's memory now. ${settings}`;
	if ((i.limitMB ?? 0) * 2 > i.hostMB) return `This server has ${mb(i.hostMB)} of memory, so the limit cannot be doubled. ${settings} Or find out why the app uses so much memory.`;
}

export function whyFailed(i: DeployInput): Why {
	const d = i.deploy;
	const code = d.reason_code ?? '';
	const open = i.open ?? (() => true);
	const app = serviceHref(i.project, i.name);
	const out: Why = { text: sentenceFor(i), links: [], question: question('deploy', i.project, i.name, d.number, d.stage, code, i.limitMB) };
	const link = (href: string, label: string) => {
		if (open(href.split('#')[0])) out.links.push({ href, label });
	};
	const server = serverName(i.service?.server);
	const call = againCall(i);
	// A deploy that cannot be run again as it was: the way on is from the app.
	const noCall = () => {
		if (!i.service || i.noStart) return;
		if (i.newest === false) out.note = 'There is a newer deploy of this app.';
		else if (d.kind === 'rollback' || d.kind === 'auto_update') out.note = 'ServerDock cannot run this kind of deploy again from here.';
		else return;
		link(app, `Open ${i.project}/${i.name}`);
	};
	const deployAgain = () => {
		if (call) out.fix = 'deploy';
		else noCall();
	};

	switch (code) {
		case 'oom': {
			if (!i.limitMB) {
				link(`/servers/${encodeURIComponent(server)}`, "Open the server's page");
				break;
			}
			if (!i.admin) {
				out.note = 'An administrator can raise the limit.';
				break;
			}
			const s = i.service;
			if (!s || i.noStart) break;
			if (!s.memory_mb || s.memory_mb > i.limitMB) {
				out.note = s.memory_mb ? `The saved limit is already higher: ${mb(s.memory_mb)}.` : 'The app has no memory limit now.';
				deployAgain();
				break;
			}
			const no = s.memory_mb < i.limitMB ? 'The saved limit was changed since this deploy. Change it in Settings › Resources.' : raiseNo(i, s, call);
			if (!no) {
				out.fix = 'raise';
				out.toMB = i.limitMB * 2;
				break;
			}
			out.note = no;
			link(`${app}/settings#h-resources`, 'Open Settings › Resources');
			break;
		}
		case 'health_timeout':
			link(`${app}/settings#h-fields`, 'Open the health check');
			if (!i.admin) out.note = 'An administrator can change the health check.';
			break;
		case 'pull_failed':
			deployAgain();
			link('/settings/registries', 'Open Registries');
			break;
		case 'pull_stalled':
		case 'timeout':
		case 'interrupted':
		case 'shutdown':
			deployAgain();
			break;
		case 'disk_full':
			if (server === 'local') link('/servers/local/disk', "Open the server's Disk page");
			else link(`/servers/${encodeURIComponent(server)}`, "Open the server's page");
			out.note = i.admin ? 'Free some space on the server, then deploy again.' : 'An administrator has to free some space on the server.';
			break;
		case 'env_lost':
		case 'env_gone':
			link(`${app}/environment`, 'Open Environment');
			break;
		case 'command_failed':
		case 'command_timeout':
			link('#cmds-title', "Go to the command's output");
			break;
		case 'server_offline':
		case 'server_disconnected':
		case 'agent_too_old':
			link('/servers', 'Open Servers');
			break;
	}
	return out;
}

export type BuildInput = {
	project: string;
	name: string;
	build: { number: number; stage?: string; reason_code?: string };
	server?: string;
	admin: boolean;
	open?: (href: string) => boolean;
};

/** The same card for a build that failed (D6): a failed build makes no deploy. Links only. */
export function whyBuildFailed(i: BuildInput): Why {
	const code = i.build.reason_code ?? '';
	const open = i.open ?? (() => true);
	const out: Why = { links: [], question: question('build', i.project, i.name, i.build.number, i.build.stage, code) };
	const link = (href: string, label: string) => {
		if (open(href)) out.links.push({ href, label });
	};
	switch (code) {
		case 'build_oom':
			out.text = "The build ran out of memory under the builds' limit.";
			link('/settings/builds', 'Open the build settings');
			if (!i.admin) out.note = 'An administrator can raise the limit for builds.';
			break;
		case 'disk_full': {
			out.text = 'The disk is full.';
			const server = serverName(i.server);
			if (server === 'local') link('/servers/local/disk', "Open the server's Disk page");
			else link(`/servers/${encodeURIComponent(server)}`, "Open the server's page");
			out.note = i.admin ? 'Free some space, then build again.' : 'An administrator has to free some space.';
			break;
		}
		case 'token_lost':
			out.text = 'The git token was lost.';
			link('/settings/builds', 'Open the git tokens');
			if (!i.admin) out.note = 'An administrator has to save the token again.';
			break;
		case 'source_gone':
			out.text = 'The code to build is no longer there.';
			break;
		case 'build_failed':
			out.text = 'The build command failed. The log below usually says why.';
			break;
		case 'timeout':
			out.text = 'The build ran past its time limit.';
			link('/settings/builds', 'Open the build settings');
			break;
		case 'interrupted':
			out.text = 'ServerDock stopped while this build was running.';
			break;
		case 'shutdown':
			out.text = 'ServerDock shut down while this build was running.';
			break;
	}
	return out;
}
