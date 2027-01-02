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
	/** For an app that ran out of its limit: how much it used lately (plan 0067). */
	used?: string;
	question: string;
};

/** Which request runs the version that failed again (D4). */
export type Again = 'deploy' | 'git' | 'redeploy';

export type DeployFacts = {
	kind: string;
	reason_code?: string;
	stage?: string;
	number: number;
	image_ref?: string;
};
export type ServiceFacts = {
	server?: string;
	git?: { branch: string } | null;
	image_ref?: string;
	environment?: string;
	environment_of?: string;
	env_lost?: boolean;
	files_lost?: boolean;
	needs_attention?: string;
	replicas?: number;
	processes?: unknown[];
	memory_mb?: number;
	recent_memory_mb?: number;
	active_deploy?: number | null;
};

export type BuildFacts = { number: number; status: string; deploy?: number | null; commit?: string; ref?: string; source?: string; image_tag?: string };

export type DeployInput = {
	project: string;
	name: string;
	deploy: DeployFacts;
	/** The limit the failed deploy ran with. */
	limitMB?: number;
	/** The settings serverdock.toml set for it, and the numbers of the file that the panel's smaller ones replaced. */
	fileKeys?: string[];
	lowered?: { key: string; file: number; used: number }[];
	/** An upgrade, a restore, a volume switch or a move: a redeploy does not run it again. */
	changesData?: boolean;
	/** The deploy's page shows its commands and their output. */
	hasCommands?: boolean;
	/** The app's builds, newest first; read for a Git app and an uploaded one. */
	builds?: BuildFacts[];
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
	/** Why this person may not start the stopped app; nothing that deploys it is offered then. */
	startRefused?: string;
	/** The kept log was read and holds output of the container. */
	hasOutput?: boolean;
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

export type Plan = {
	/** The request that runs the version that failed; absent: none surely does, and no button is offered. */
	call?: Again;
	/** Where to go instead, when the reason is not one the limit's own note says. */
	note?: string;
	link?: [string, string];
	/** 'why' is said for a limit too; otherwise a limit says to change it in Settings. */
	why?: boolean;
	/** With 'git': the commit that is built. */
	commit?: string;
	/** Builds that wait or run: a build started here cancels them. Newest first. */
	pending: number[];
};

const builtHere = (ref: string | undefined) => !!ref && ref.startsWith('serverdock.invalid/');

/** The rule (review of plan 0055): a button only when it is sure to run the version that failed. */
export function again(i: DeployInput): Plan {
	const s = i.service;
	const d = i.deploy;
	const pending = s?.git ? (i.builds ?? []).filter((b) => b.status === 'queued' || b.status === 'running').map((b) => b.number) : [];
	const none = (note?: string, link?: [string, string], why?: boolean): Plan => ({ note, link, why, pending });
	const run = (call: Again, commit?: string): Plan => ({ call, commit, pending });
	const app = serviceHref(i.project, i.name);
	const toApp: [string, string] = [app, `Open ${i.project}/${i.name}`];
	const toBuilds: [string, string] = [`${app}/builds`, 'Open Builds'];
	if (!s || i.noStart || i.newest === undefined) return none();
	if (i.startRefused) return none(i.startRefused, toApp, true);
	if (!i.newest) return none('There is a newer deploy of this app.', toApp);
	if (i.changesData) return none("This deploy changed the app's data. Start it again from where it was started.", toApp, true);
	if (s.env_lost || s.files_lost) return none("The app's variables or files were lost. Set them again first.", [`${app}/environment`, 'Open Environment'], true);
	if (s.needs_attention === 'versions_kept') return none('ServerDock is still settling the last deploy. Try again later.', toApp, true);
	if (d.kind === 'redeploy') return s.active_deploy ? run('redeploy') : none();
	if (d.kind === 'rollback' || d.kind === 'auto_update') return none('ServerDock cannot run this kind of deploy again from here.', toApp);
	if (d.kind !== 'deploy') return none();
	if (/^pr-[1-9][0-9]*$/.test(s.environment ?? '')) return none('This is a preview. Rebuild it on the Previews page.', [`/projects/${encodeURIComponent(s.environment_of || i.project)}/previews`, 'Open Previews'], true);
	if (i.folder) return none('This app uses a folder of the server: only an administrator can deploy it.', toApp, true);
	if (s.git) {
		if (!i.builds) return none();
		const waits = pending.length ? ` Build #${pending[0]} is waiting or running and deploys when it succeeds.` : '';
		if (!i.admin) return none(`A member cannot choose the commit, so there is no button for the one that failed.${waits}`, toBuilds, true);
		const made = i.builds.find((b) => b.deploy === d.number && b.source !== 'upload');
		if (!made?.commit) return none(`ServerDock does not know which commit this deploy ran. Start a build on the Builds page.${waits}`, toBuilds, true);
		if (made.ref !== s.git.branch) return none(`This deploy was built from the branch ${made.ref}, and the app now builds ${s.git.branch}. Start a build on the Builds page.${waits}`, toBuilds, true);
		return run('git', made.commit);
	}
	// An image or an uploaded folder: services.deploy runs the saved one, or the newest upload.
	if (!d.image_ref || d.image_ref !== s.image_ref) return none("The app's saved image is not the one this deploy used, so ServerDock cannot run it again from here.", toApp, true);
	if (builtHere(s.image_ref)) {
		if (!i.builds) return none();
		const newest = i.builds.filter((b) => b.source === 'upload' && b.status === 'succeeded').sort((a, b) => b.number - a.number)[0];
		if (newest?.image_tag !== d.image_ref) return none('There is a newer upload than the one that failed. Run serverdock up again in its folder.', toApp, true);
	}
	return run('deploy');
}

export const againCall = (i: DeployInput): Again | undefined => again(i).call;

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

/** Why the limit cannot be raised with a button, or undefined when it can. */
function raiseNo(i: DeployInput, s: ServiceFacts, call: Again | undefined, toMB: number): string | undefined {
	const settings = 'Change the limit under Resources on the app’s page.';
	if (!call) return settings;
	if (serverName(s.server) !== 'local') return `This app runs on another server. ${settings}`;
	if ((s.replicas ?? 1) > 1 || s.processes?.length) return `This app runs more than one container. ${settings}`;
	if (!i.hostMB) return `ServerDock cannot read this server's memory now. ${settings}`;
	if (toMB > i.hostMB) return `This server has ${mb(i.hostMB)} of memory, so the limit cannot be raised to ${mb(toMB)}. ${settings} Or find out why the app uses so much memory.`;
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
	const plan = again(i);
	const call = plan.call;
	// A deploy that cannot be surely run again: the way on is said, and linked.
	const noCall = () => {
		if (!plan.note) return;
		out.note = plan.note;
		if (plan.link) link(...plan.link);
	};
	const deployAgain = () => {
		if (call) out.fix = 'deploy';
		else noCall();
	};

	// The container is gone: its kept lines are the last it printed, on this page.
	if (i.hasOutput && (code === 'oom' || code === 'exited' || code === 'health_timeout')) link('#log-title', 'Go to its last output');

	switch (code) {
		case 'oom': {
			if (!i.limitMB) {
				link(`/servers/${encodeURIComponent(server)}`, "Open the server's page");
				break;
			}
			if (i.service?.recent_memory_mb) out.used = `The most measured in the last 7 days was ${mb(i.service.recent_memory_mb)}.`;
			if (!i.admin) {
				out.note = 'An administrator can raise the limit.';
				break;
			}
			const s = i.service;
			if (!s || i.noStart) break;
			// The deploy runs with the smaller of the file's limit and the panel's. A file that set it keeps setting it.
			const file = i.lowered?.find((l) => l.key === 'app.memory')?.file;
			if (i.fileKeys?.includes('app.memory') && !file) {
				out.note = 'The limit comes from serverdock.toml: change it there.';
				break;
			}
			if (!call && plan.why) {
				noCall();
				break;
			}
			if (!s.memory_mb || s.memory_mb > i.limitMB) {
				out.note = s.memory_mb ? `The saved limit is already higher: ${mb(s.memory_mb)}.` : 'The app has no memory limit now.';
				if (call) out.fix = 'deploy';
				else noCall();
				break;
			}
			const toMB = Math.min(i.limitMB * 2, file ?? Infinity);
			const no = s.memory_mb < i.limitMB ? 'The saved limit was changed since this deploy. Change it in Settings › Resources.' : raiseNo(i, s, call, toMB);
			if (!no) {
				out.fix = 'raise';
				out.toMB = toMB;
				break;
			}
			out.note = no;
			link(`${app}#h-resources`, 'Open Resources');
			break;
		}
		case 'health_timeout':
			link(`${app}#h-fields`, 'Open the health check');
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
			if (i.hasCommands) link('#cmds-title', "Go to the command's output");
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
	build: { number: number; stage?: string; reason_code?: string; builder?: string };
	/** The app's server. */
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
			// The full disk can be the builder's or the app server's: one server is named only when they are the same.
			const server = serverName(i.server);
			if (serverName(i.build.builder) !== server) link('/servers', 'Open Servers');
			else if (server === 'local') link('/servers/local/disk', "Open the server's Disk page");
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
