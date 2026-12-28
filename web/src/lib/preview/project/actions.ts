// Preview only: what can be done with one service, the same from the canvas, the grid and the service page.
import { goto } from '$app/navigation';
import { ui } from './ui.svelte';
import { openMenu, type Entry } from './pop.svelte';
import { deploy, find, restart } from './state.svelte';

export const serviceHref = (name: string) => `/preview/project/service?name=${encodeURIComponent(name)}`;

export function entries(name: string, withOpen = true): Entry[] {
	const x = find(name);
	if (!x) return [];
	const stopped = x.state === 'stopped';
	const out: Entry[] = [
		{ label: 'Deploy', icon: 'deploy', onpick: () => deploy(name) },
		stopped ? { label: 'Start', icon: 'play', onpick: () => restart(name) } : { label: 'Restart', icon: 'restart', onpick: () => restart(name) },
		{ label: 'View logs', icon: 'logs', onpick: () => ui.show({ kind: 'logs', name }) },
		{ label: 'Variables', icon: 'key', onpick: () => ui.show({ kind: 'service-vars', name }) },
		{ label: 'Terminal', icon: 'terminal', onpick: () => ui.show({ kind: 'terminal', name }) },
		{ label: 'Networks...', icon: 'network', onpick: () => ui.show({ kind: 'service-networks', name }) }
	];
	const site = x.domains.find((d) => d.on);
	if (site) out.push({ label: 'Open website', icon: 'external', onpick: () => ui.show({ kind: 'website', name }) });
	if (withOpen) out.push({ label: 'Open', icon: 'open', onpick: () => void goto(serviceHref(name)) });
	out.push('separator');
	if (!stopped) out.push({ label: 'Stop', icon: 'stop', danger: true, onpick: () => ui.show({ kind: 'stop', name }) });
	out.push({ label: 'Delete', icon: 'trash', danger: true, onpick: () => ui.show({ kind: 'delete', name }) });
	return out;
}
export const serviceMenu = (name: string, at: { x: number; y: number } | HTMLElement, from?: HTMLElement | null) => openMenu(`Actions for ${name}`, entries(name), at, from);

export const createEntries = (): Entry[] => [
	{ label: 'Application', icon: 'image', onpick: () => ui.show({ kind: 'create', name: 'Application' }) },
	{ label: 'Database', icon: 'database', onpick: () => ui.show({ kind: 'create', name: 'Database' }) },
	{ label: 'Compose', icon: 'compose', onpick: () => ui.show({ kind: 'create', name: 'Compose' }) },
	{ label: 'Template', icon: 'template', onpick: () => ui.show({ kind: 'create', name: 'Template' }) },
	{ label: 'Import', icon: 'import', onpick: () => ui.show({ kind: 'create', name: 'Import' }) }
];
