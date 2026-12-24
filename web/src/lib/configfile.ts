// serverdock.toml in the panel (plan 0044, A): what the live version took from the file.
import type { components } from './api-types';
import { runAction } from './api';
import { isAdmin } from './me.svelte';

export type ConfigFile = components['schemas']['ServicesConfigFileOutput'];
export type FromFile = NonNullable<ConfigFile['live']>;

export const getConfigFile = (service: string, signal?: AbortSignal) => runAction<ConfigFile>('services.config_file', { service }, signal);

export const fromWords = (f: FromFile) => `serverdock.toml${f.commit ? ` in ${f.commit.slice(0, 7)}` : ''}`;

/** The words beside a saved setting that the live version's file names; '' for one it does not. */
export function mark(info: ConfigFile | undefined, key: string): string {
	const live = info?.live;
	if (!live?.keys?.includes(key)) return '';
	if (live.lowered?.some((l) => l.key === key)) return ` The live version's ${fromWords(live)} asks for more; this saved value is used.`;
	if (/(memory|cpus|replicas|health\.timeout|deploy\.before|deploy\.after)$/.test(key)) return ` From ${fromWords(live)}: the live version uses the smaller of the two.`;
	return ` From ${fromWords(live)}: the live version uses the file's value.`;
}

/** What the file asked for that was lowered, one sentence each. */
export const loweredLines = (f: FromFile) =>
	(f.lowered ?? []).map((l) => {
		const unit = l.key.endsWith('memory') ? 'MB' : l.key.endsWith('replicas') ? 'copies' : 'seconds';
		const n = (v: number) => (l.key.endsWith('cpus') ? `${v / 1000} CPU` : `${v} ${unit}`);
		return `${l.key}: the file asks for ${n(l.file)}, lowered to ${n(l.used)}.`;
	});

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
