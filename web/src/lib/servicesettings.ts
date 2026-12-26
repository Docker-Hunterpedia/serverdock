// The parts of a service's Settings: one is shown at a time, so the page stays short. What was typed in another part stays there
// until the page is left. The part is in the address (?part=storage), and an old link to a heading (#port, #ports) opens its part.
import type { NavIcon } from './Icon.svelte';
import type { Service } from './services';

export type Part = { id: string; label: string; icon: NavIcon };
const PARTS: Part[] = [
	{ id: 'general', label: 'General', icon: 'settings' },
	{ id: 'source', label: 'Source and updates', icon: 'refresh' },
	{ id: 'resources', label: 'Resources and copies', icon: 'monitor' },
	{ id: 'storage', label: 'Storage and backups', icon: 'disk' },
	{ id: 'network', label: 'Network and ports', icon: 'globe' },
	{ id: 'delete', label: 'Move or delete', icon: 'archive' }
];
const HEADINGS: Record<string, string> = { port: 'network', ports: 'network', 'h-network': 'network', 'h-storage': 'storage', 'h-volbackups': 'storage', 'h-resources': 'resources', 'h-processes': 'resources', 'h-config': 'source', 'h-autoupdate': 'source', 'h-source': 'source', move: 'delete', 'h-danger': 'delete' };

/** A static site has no container: nothing to limit, copy or mount. */
export const partsOf = (svc: Pick<Service, 'static'> | undefined): Part[] => PARTS.filter((p) => !(svc?.static && (p.id === 'resources' || p.id === 'storage')));

export function partOf(url: { hash: string; searchParams: { get(name: string): string | null } }, parts: Part[]): string {
	const asked = HEADINGS[url.hash.slice(1)] ?? url.searchParams.get('part');
	return parts.some((p) => p.id === asked) ? asked! : 'general';
}
