// What can be done with one service from the project page: the same menu on a card of the canvas and of the grid
// (plan 0051 D2). Stop and Start are plan 0052's, Networks plan 0053's.
import type { MenuEntry } from './MenuButton.svelte';
import { powerEntries, wantedStopped } from './power';
import { isKept, servicePath, cannotStart, type Service } from './services';

export type ServiceDo = {
	admin: boolean;
	deploy: (s: Service) => void;
	restart: (s: Service) => void;
	stop: (s: Service) => void;
	start: (s: Service) => void;
	/** Logs, variables and terminal over the project's page (plan 0051 D14). */
	show: (kind: 'logs' | 'environment' | 'terminal', s: Service) => void;
};

/** The address people open the app at, if it has one: its primary domain over HTTPS. */
export function websiteOf(s: Service): string {
	const d = s.domains?.find((x) => x.primary) ?? s.domains?.[0];
	return d ? `https://${d.name}` : '';
}

export const settingsHref = (s: Service, part: string) => `${servicePath(s)}#part-${part}`;

export function serviceEntries(s: Service, on: ServiceDo): MenuEntry[] {
	const out: MenuEntry[] = [];
	const at = servicePath(s);
	const kept = isKept(s);
	// Start takes Restart's place at the top; Stop stands at the bottom, above Delete.
	const power = kept ? [] : powerEntries(s, on.admin, { stop: () => on.stop(s), start: () => on.start(s) });
	const stop = power.filter((e) => e !== 'separator' && e.danger);
	if (!kept && !cannotStart(s, on.admin)) {
		out.push({ label: 'Deploy', icon: 'download', onpick: () => on.deploy(s) });
		if (!wantedStopped(s) && (s.state === 'running' || s.state === 'restarting' || s.state === 'exited')) out.push({ label: 'Restart', icon: 'refresh', onpick: () => on.restart(s) });
	}
	const marked = (e: MenuEntry, icon: 'play' | 'stop'): MenuEntry => (e === 'separator' ? e : { ...e, icon });
	out.push(...power.filter((e) => !stop.includes(e)).map((e) => marked(e, 'play')));
	if (!kept && !s.static) out.push({ label: 'View logs', icon: 'list', onpick: () => on.show('logs', s) });
	if (!kept) out.push({ label: 'Variables', icon: 'key', onpick: () => on.show('environment', s) });
	if (!kept && !s.static && on.admin) out.push({ label: 'Terminal', icon: 'monitor', onpick: () => on.show('terminal', s) });
	if (!kept && !s.static) out.push({ label: 'Networks', icon: 'servers', href: `/projects/${encodeURIComponent(s.project)}/networks` });
	const site = websiteOf(s);
	if (site && !kept) out.push({ label: 'Open website', icon: 'globe', href: site });
	out.push({ label: 'Open', icon: 'services', href: at });
	if (on.admin || stop.length) out.push('separator', ...stop.map((e) => marked(e, 'stop')));
	if (on.admin) out.push({ label: 'Delete', icon: 'archive', danger: true, href: settingsHref(s, 'delete') });
	return out;
}
