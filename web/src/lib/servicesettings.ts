// The sections of a service's General page that are set up (plan 0051 D4). All are shown; the filter hides what does not match.
// An old address of the Settings page (?part=storage, or a heading such as #port) leads to its section here.
import type { NavIcon } from './Icon.svelte';
import type { Service } from './services';

export type Part = { id: string; label: string; icon: NavIcon };
const PARTS: Part[] = [
	{ id: 'source', label: 'Source and updates', icon: 'refresh' },
	{ id: 'network', label: 'Networking', icon: 'globe' },
	{ id: 'general', label: 'Deploy', icon: 'settings' },
	{ id: 'resources', label: 'Resources and copies', icon: 'monitor' },
	{ id: 'storage', label: 'Volumes and backups', icon: 'disk' },
	{ id: 'schedules', label: 'Schedules', icon: 'list' },
	{ id: 'delete', label: 'Danger zone', icon: 'archive' }
];
const HEADINGS = ['port', 'ports', 'h-network', 'h-storage', 'h-volbackups', 'h-resources', 'h-processes', 'h-config', 'h-autoupdate', 'h-source', 'h-fields', 'h-port', 'move', 'h-danger'];

/** A static site has no container: nothing to limit, copy or mount, and nothing to run on a schedule unless it
 *  is built from a folder of the image. */
export const partsOf = (svc: Pick<Service, 'static'> | undefined): Part[] =>
	PARTS.filter((p) => !(svc?.static && (p.id === 'resources' || p.id === 'storage' || (p.id === 'schedules' && !svc.static.dir.startsWith('/')))));

/** The place on the General page that an old Settings address asked for: a heading, a section, or the top. */
export function sectionOf(url: { hash: string; searchParams: { get(name: string): string | null } }): string {
	if (HEADINGS.includes(url.hash.slice(1))) return url.hash;
	const part = url.searchParams.get('part');
	return PARTS.some((p) => p.id === part) ? `#part-${part}` : '';
}
