// What can be done with one service from the project page: the same menu on a card of the canvas and of the grid
// (plan 0051 D2). Plan 0052 adds Stop and Start beside Restart, plan 0053 adds its networks entry.
import type { MenuEntry } from './MenuButton.svelte';
import { isKept, servicePath, cannotStart, type Service } from './services';

export type ServiceDo = {
	admin: boolean;
	deploy: (s: Service) => void;
	restart: (s: Service) => void;
};

/** The address people open the app at, if it has one: its primary domain over HTTPS. */
export function websiteOf(s: Service): string {
	const d = s.domains?.find((x) => x.primary) ?? s.domains?.[0];
	return d ? `https://${d.name}` : '';
}

export const settingsHref = (s: Service, part: string) => `${servicePath(s)}/settings?part=${part}`;

export function serviceEntries(s: Service, on: ServiceDo): MenuEntry[] {
	const out: MenuEntry[] = [];
	const at = servicePath(s);
	const kept = isKept(s);
	if (!kept && !cannotStart(s, on.admin)) {
		out.push({ label: 'Deploy', icon: 'download', onpick: () => on.deploy(s) });
		if (s.state === 'running' || s.state === 'restarting' || s.state === 'exited') out.push({ label: 'Restart', icon: 'refresh', onpick: () => on.restart(s) });
	}
	if (!kept && !s.static) out.push({ label: 'View logs', icon: 'list', href: `${at}/logs` });
	if (!kept) out.push({ label: 'Variables', icon: 'key', href: `${at}/environment` });
	if (!kept && !s.static && on.admin) out.push({ label: 'Terminal', icon: 'monitor', href: `${at}/terminal` });
	const site = websiteOf(s);
	if (site && !kept) out.push({ label: 'Open website', icon: 'globe', href: site });
	out.push({ label: 'Open', icon: 'services', href: at });
	if (on.admin) out.push('separator', { label: 'Delete', icon: 'archive', danger: true, href: settingsHref(s, 'delete') });
	return out;
}
