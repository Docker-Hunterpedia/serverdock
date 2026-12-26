// The Docker page (plan 0022): types from the OpenAPI golden, the reads, and the words the page and its
// prune dialogs share. Nothing here removes anything; docker.prune is run by PruneDialog.
import type { components } from './api-types';
import { runAction } from './api';
import type { Mark } from './mark';

type S = components['schemas'];

export type Inventory = S['DockerInventoryOutput'];
export type Container = Inventory['containers'][number];
export type Image = Inventory['images'][number];
export type Volume = Inventory['volumes'][number];
export type Network = Inventory['networks'][number];
export type Managed = Container['managed'];
export type Preview = S['DockerPrunePreviewOutput'];
export type PreviewItem = Preview['items'][number];
export type PruneResult = S['DockerPruneOutput'];
export type VolumeSizes = S['DockerVolumeSizesOutput'];
export type Kind = 'containers' | 'images' | 'volumes' | 'networks' | 'build_cache';

/** The input's `server`: an enrolled server's name; empty is this one. */
export const on = (server: string) => (server ? { server } : {});
export const readInventory = (fresh: boolean, server: string, signal?: AbortSignal) => runAction<Inventory>('docker.inventory', { ...(fresh ? { fresh: true } : {}), ...on(server) }, signal);
export const readPreview = (kind: Kind, server: string, signal?: AbortSignal) => runAction<Preview>('docker.prune_preview', { kind, ...on(server) }, signal);
export const readVolumeSizes = (server: string, signal?: AbortSignal) => runAction<VolumeSizes>('docker.volume_sizes', on(server), signal);

/** Whether the panel may remove what is not ServerDock's there. */
export const removesForeign = (server: string, mode: string | undefined) => !server || mode === 'clean';

/** What an enrolled server's mode lets the panel see and remove, and who can change it. */
export function modeText(server: string, mode: string | undefined): string {
	const what =
		mode === 'clean'
			? 'everything Docker holds there is shown, and unused things that are not ServerDock’s can be removed here'
			: mode === 'view'
				? 'everything Docker holds there is shown, and nothing that is not ServerDock’s can be removed from here'
				: 'only ServerDock’s own containers, volumes, networks and images there are shown, and nothing that is not ServerDock’s can be removed from here';
	return `${server} is in the mode “${mode || 'own'}”: ${what}. Only root on ${server} can change the mode: set --docker-page to own, view or clean in /etc/serverdock-agent/agent.env there and restart the agent.`;
}

/** What is typed to confirm a prune: the same text the server builds from the items it is sent. */
export function confirmText(kind: Kind, items: { ref: string }[], server = ''): string {
	// For an enrolled server the words name it, as the server requires.
	return confirmWords(kind, items) + (server ? ` on ${server}` : '');
}
function confirmWords(kind: Kind, items: { ref: string }[]): string {
	const n = items.length;
	if (kind === 'build_cache') return 'prune build cache';
	if (kind === 'volumes') return n === 1 ? items[0].ref : `delete ${n} volumes`;
	return `prune ${n} ${kind}`;
}

export const PAGE_SIZE = 100;

const UNITS = ['B', 'kB', 'MB', 'GB', 'TB'];
/** 1 kB = 1000 B, like the rest of the panel. */
export function bytes(n: number): string {
	let v = n;
	let i = 0;
	while (v >= 1000 && i < UNITS.length - 1) {
		v /= 1000;
		i++;
	}
	return i === 0 ? `${Math.round(v)} B` : `${v >= 100 ? Math.round(v) : Math.round(v * 10) / 10} ${UNITS[i]}`;
}

export function utc(iso: string): string {
	return iso.slice(0, 16).replace('T', ' ') + ' UTC';
}
export const utcTime = (iso: string) => iso.slice(11, 19) + ' UTC';
export const utcDate = (iso: string) => iso.slice(0, 10);

/** The words of "Managed by". */
export function managedWord(m: Managed): string {
	switch (m.class) {
		case 'serverdock':
			return 'ServerDock';
		case 'builder':
			return 'ServerDock: builder';
		case 'orphan':
			return 'ServerDock (its service is gone)';
		case 'other_install':
			return 'Another ServerDock install';
		case 'docker':
			return "Docker's own";
		default:
			return "Not ServerDock's";
	}
}
export const isForeign = (m: Managed) => m.class === 'foreign';
export const isServerDock = (m: Managed) => m.class === 'serverdock' || m.class === 'builder' || m.class === 'orphan';

export type Owner = 'all' | 'sd' | 'foreign';
export function matchesOwner(m: Managed, o: Owner): boolean {
	return o === 'all' || (o === 'sd' ? isServerDock(m) : !isServerDock(m));
}
export const matches = (q: string, ...fields: (string | undefined)[]) => {
	const n = q.trim().toLowerCase();
	return n === '' || fields.some((f) => f?.toLowerCase().includes(n));
};

/** The state badge of a container: a glyph and a word; the strong border is for the states that need a look. */
export function stateBadge(c: Container): Mark & { strong: boolean } {
	switch (c.state) {
		case 'running':
			return { symbol: '\u25cf', word: 'Running', strong: true };
		case 'restarting':
			return { symbol: '\u25c6', word: 'Restarting', strong: false };
		case 'paused':
			return { symbol: '\u25c6', word: 'Paused', strong: false };
		case 'dead':
			return { icon: 'error', word: 'Dead', strong: true };
		case 'created':
		case 'exited':
			return { symbol: '\u25cb', word: 'Stopped', strong: false };
		default:
			return { symbol: '\u25cc', word: c.state || 'Unknown', strong: false };
	}
}

export function portText(p: Container['ports'][number]): string {
	return `${p.ip ? p.ip + ':' : ''}${p.public} \u2192 ${p.private}/${p.type}`;
}

/** The word on a kept or not-tried outcome. */
export const outcomeWord: Record<string, string> = { removed: 'Removed', gone: 'Already gone', kept: 'Kept', not_tried: 'Not tried', unknown: 'Unknown' };
