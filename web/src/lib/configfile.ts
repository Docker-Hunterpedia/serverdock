// serverdock.toml in the panel (plan 0044, A): what the live version took from the file.
import type { components } from './api-types';
import { runAction } from './api';
import { isAdmin } from './me.svelte';

export type ConfigFile = components['schemas']['ServicesConfigFileOutput'];
export type FromFile = NonNullable<ConfigFile['live']>;

export const getConfigFile = (service: string, signal?: AbortSignal) => runAction<ConfigFile>('services.config_file', { service }, signal);

export const fromWords = (f: FromFile) => `serverdock.toml${f.commit ? ` in ${f.commit.slice(0, 7)}` : ''}`;

/** The words beside a saved setting that the live version's file names; '' for one it does not. They say what runs
 *  now (never a command or a variable's value) and where to change it. */
export function mark(info: ConfigFile | undefined, key: string): string {
	const live = info?.live;
	const unused = live?.not_used?.find((n) => n.key === key);
	if (live && unused) return ` ${fromWords(live)} names this, and the live version does not use it: ${unused.reason}.`;
	if (!live?.keys?.includes(key)) return '';
	const from = fromWords(live);
	const value = info?.live_values?.[key];
	if (info?.git && !info.enabled) return ` The live version ${value ? `uses ${value}, set by` : 'takes this from'} ${from}. The switch is off: the next build uses the value here.`;
	const where = info?.git ? `edit ${info.read_at} in the repository and build again` : 'edit serverdock.toml in what you upload and upload again';
	const now = value ? `The live version uses ${value}, from ${from}.` : `The live version takes this from ${from}.`;
	if (live.lowered?.some((l) => l.key === key)) return ` ${now} The file asks for more, so the saved value is used.`;
	if (/(memory|cpus|replicas|health\.timeout|deploy\.before|deploy\.after)$/.test(key)) return ` ${now} The smaller of the two is used. To raise it, ${where}.`;
	return ` ${now} To change it, ${where}.`;
}

/** The server's answer to a save when the file of the live version wins over it; '' for any other answer. */
export const overriddenNotice = (notice: string | undefined) => (notice?.startsWith('Saved, but serverdock.toml') ? notice : '');

const LABELS: Record<string, string> = {
	'app.port': 'Port', 'app.command': 'Start command', 'app.replicas': 'Copies of the app', 'app.strategy': 'Strategy', 'app.stop_grace': 'Stop grace',
	'app.drain': 'Drain time', 'app.memory': 'Memory limit', 'app.cpus': 'CPU limit', 'health.path': 'Health check path', 'health.timeout': 'Health timeout',
	'health.passes': 'Health passes', 'deploy.before': 'Command before a deploy', 'deploy.after': 'Command after a deploy', 'build.dockerfile': 'Dockerfile',
	'build.secrets': 'Build secrets', 'require.env': 'Variables that must be set', 'static.dir': 'Static site folder', 'static.spa': 'Single-page app'
};
/** A setting of the file in the panel's words. */
export function keyLabel(key: string): string {
	if (Object.hasOwn(LABELS, key)) return LABELS[key];
	const [first, second, third] = key.split('.');
	if (first === 'env') return `Default of the variable ${second}`;
	if (first === 'processes') return `${third === 'command' ? 'Command' : 'Copies'} of the worker ${second}`;
	if (first === 'build') return `Build argument ${key.slice('build.args.'.length)}`;
	return key;
}

/** What the file asked for that was lowered, one sentence each. */
export const loweredLines = (f: FromFile) =>
	(f.lowered ?? []).map((l) => {
		const unit = l.key.endsWith('memory') ? 'MB' : l.key.endsWith('replicas') ? 'copies' : 'seconds';
		const n = (v: number) => (l.key.endsWith('cpus') ? `${v / 1000} CPU` : `${v} ${unit}`);
		return `${l.key}: the file asks for ${n(l.file)}, lowered to ${n(l.used)}.`;
	});

/** What the file names and the version does not run with, one sentence each. */
export const notUsedLines = (f: FromFile) => (f.not_used ?? []).map((n) => `${keyLabel(n.key)} (${n.key}): not used, ${n.reason}.`);

/** For the promotion's confirmation: the settings of the source's file that the target will run without. */
export async function promotionLines(from: string, to: string, number: number): Promise<string[]> {
	try {
		const d = await runAction<components['schemas']['DeploysGetOutput']>('deploys.get', { service: from, number });
		const keys = d.config_file?.keys ?? [];
		if (!keys.length) return [];
		const lost = `these settings of its serverdock.toml do not apply there: ${keys.join(', ')}.`;
		// Only an administrator may read a switch.
		if (!isAdmin()) return [`If ${to} does not read serverdock.toml, ${lost}`];
		const [s, t] = await Promise.all([getConfigFile(from), getConfigFile(to)]);
		return (t.git ? t.enabled : !s.git) ? [] : [`${to} does not read serverdock.toml: ${lost}`];
	} catch {
		return [`ServerDock could not check which settings of ${from} come from serverdock.toml.`];
	}
}
