// Copies and workers (plan 0043 A): what the screens say about a service that has several containers. Pure, so node can
// test it. A service with one container has no `instances`, and every helper then leaves the screens as they were.
import type { Mark } from './mark';

export type Instance = { name: string; process: string; number: number; state: string; visitors?: string };
export type Shape = { replicas?: number; processes?: { name: string; replicas: number; memory_mb?: number }[] | null };

/** "web × 3, worker × 1": the saved copies and workers; web counts 1 when nothing says otherwise. */
export const shapeWords = (s: Shape) => [`web × ${s.replicas ?? 1}`, ...(s.processes ?? []).map((p) => `${p.name} × ${p.replicas}`)].join(', ');
export const hasShape = (s: Shape) => (s.replicas ?? 1) > 1 || !!s.processes?.length;

/** What runs now, counted from the live containers, in the same words. */
export function liveWords(list: Instance[]): string {
	const n = new Map<string, number>();
	for (const i of list) n.set(i.process, (n.get(i.process) ?? 0) + 1);
	return [...n].map(([p, c]) => `${p} × ${c}`).join(', ');
}

export function summary(list: Instance[]) {
	const down = list.filter((i) => i.state !== 'running');
	const web = list.filter((i) => i.process === 'web');
	return {
		of: list.length,
		running: list.length - down.length,
		down: down.map((i) => i.name),
		missing: list.filter((i) => i.state === 'missing').map((i) => i.name),
		webUp: web.some((i) => i.state === 'running'),
		webCopies: web.length
	};
}

/** The word of the badge when the service's own state does not say enough; undefined keeps the usual one. */
// `short` is for the phone's top bar, where the app's name must stay readable; the full words are beside the h1.
export function severalMark(list: Instance[] | undefined, short = false, state = ''): Mark | undefined {
	// A Start under way or failed says more than how many of the containers run.
	if (!list?.length || state === 'starting' || state === 'start_failed') return;
	const s = summary(list);
	if (s.running === s.of) return;
	if (!s.running) return { icon: 'error', word: 'Exited' }; // "Stopped" means stopped on purpose (plan 0052)
	if (!s.webUp) {
		const others = [...new Set(list.filter((i) => i.state === 'running').map((i) => i.process))];
		return { icon: 'error', word: short ? 'Web down' : `Web is down, ${others.join(' and ')} running` };
	}
	return { icon: 'warn', word: short ? `${s.running} of ${s.of}` : `${s.running} of ${s.of} running` };
}

export const visitorWords = (v: string | undefined) => (v === 'yes' ? 'Gets visitors' : v === 'resting' ? 'Gets no visitors while it restarts' : v === 'no' ? 'Gets no visitors: it does not run' : '');

export const names = (list: string[]) => (list.length < 2 ? list.join('') : `${list.slice(0, -1).join(', ')} and ${list[list.length - 1]}`);

/** Whether visitors are answered, when some containers are down. */
export const visitorsServed = (list: Instance[]) => (summary(list).webUp ? 'Visitors are still served.' : 'No copy of web runs, so visitors are not served.');

/** The previous version did not come back completely (a stop-first deploy): undefined when no web copy runs, then the
 *  usual sentence is right. */
export function partlyBack(list: Instance[] | undefined): string | undefined {
	if (!list?.length) return;
	const s = summary(list);
	if (!s.webUp) return;
	return `A stop-first deploy failed and the previous version did not come back completely. Deploy again or roll back.${s.down.length ? ` Not running: ${names(s.down)}.` : ''} ${visitorsServed(list)}`;
}

type WithRestart = { restart?: { container: number; of: number } | null; instances?: Instance[]; last_restart?: { state: string; reason?: string } | null };
/** What a Refresh adds about a restart of several containers: how far it is, or how it ended. */
export function restartNews(before: WithRestart | undefined, now: WithRestart): string {
	if (now.restart) return ` Restart: container ${now.restart.container} of ${now.restart.of}.`;
	if (!before?.restart) return '';
	const c = summary(now.instances ?? []);
	const runs = !c.of ? '' : c.down.length ? ` ${c.running} of ${c.of} containers run. Not running: ${names(c.down)}.` : ` ${c.of} of ${c.of} containers run.`;
	// Containers that run prove nothing about the restart: only the server's record of it does.
	const last = now.last_restart;
	if (!last) return ` The restart is no longer running.${runs} This page does not know whether every one was restarted; see Recent activity.`;
	if (last.state === 'succeeded') return ` The restart is over and succeeded.${runs}`;
	return ` The restart ${last.state === 'cancelled' ? 'was cancelled' : 'failed'}${last.reason ? `: ${last.reason.replace(/[.\s]+$/, '')}` : ''}.${runs}`;
}

/** The sum of the memory limits of several containers against the server's memory, in the server's own words. */
export function memoryWarning(s: Shape & { memory_mb?: number; effective_strategy?: string }, hostMB: number | undefined): string {
	const count = (s.replicas ?? 1) + (s.processes ?? []).reduce((n, p) => n + p.replicas, 0);
	if (count < 2 || !hostMB) return '';
	const sum = (s.replicas ?? 1) * (s.memory_mb ?? 0) + (s.processes ?? []).reduce((n, p) => n + p.replicas * (p.memory_mb ?? 0), 0);
	const lead = `the memory limits of the ${count} containers add up to ${sum} MB`;
	if (s.effective_strategy === 'stop_first') return sum > hostMB ? `${lead} and the server has ${hostMB} MB` : '';
	return 2 * sum > hostMB ? `${lead}, ${2 * sum} MB while a blue-green deploy runs two versions, and the server has ${hostMB} MB; a stop-first deploy needs them once` : '';
}
