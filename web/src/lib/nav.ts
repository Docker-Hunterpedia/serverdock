// Where everything is: three areas (Projects, Infrastructure, Settings) and the pages of each. The top bar, the row under
// it, the phone menu and the quick search all read this one list.
import type { NavIcon } from './Icon.svelte';
import { closed } from './me.svelte';
import { GROUPS } from './settings';

/** `off`: not in the menu; the search and the page it hangs under still have it. */
export type NavItem = { href: string; label: string; icon: NavIcon; also?: string[]; words?: string; off?: boolean };
export type Area = { id: string; title: string; href: string; items: NavItem[] };

const SETTINGS: NavItem[] = [
	{ href: '/settings', label: 'All settings', icon: 'settings' },
	...GROUPS.flatMap((g) => g.cards)
		.filter((c) => c.href.startsWith('/settings/'))
		.map((c) => ({ href: c.href, label: c.title, icon: c.icon, words: c.blurb, also: c.key === 'backups' ? ['/settings/maintenance'] : undefined }))
];

const AREAS: Area[] = [
	{
		id: 'projects',
		title: 'Projects',
		href: '/projects',
		items: [
			{ href: '/', label: 'Home', icon: 'home', words: 'Figures, needs attention, recent deploys' },
			{ href: '/projects', label: 'Projects', icon: 'overview', also: ['/services', '/compose'] },
			{ href: '/databases', label: 'Databases', icon: 'databases' },
			{ href: '/templates', label: 'Templates', icon: 'pkg' },
			{ href: '/changes', label: 'Change requests', icon: 'key', off: true }
		]
	},
	{
		id: 'infra',
		title: 'Infrastructure',
		href: '/infrastructure',
		items: [
			{ href: '/servers', label: 'Servers', icon: 'servers', also: ['/settings/servers', '/moves'] },
			{ href: '/docker', label: 'Docker', icon: 'docker', also: ['/adopt'], words: 'Containers, images, volumes, networks' },
			{ href: '/shield', label: 'ShieldDock', icon: 'shield', words: 'Host checks, app protection, bans' },
			{ href: '/infrastructure', label: 'Monitoring', icon: 'monitor', words: 'CPU, memory, disk, busiest services, recent activity' },
			{ href: '/moves', label: 'Moves', icon: 'refresh', words: 'Move an app to another server', off: true }
		]
	},
	{ id: 'settings', title: 'Settings', href: '/settings', items: SETTINGS }
];

/** The Settings pages in the groups and order of the Settings home, without those the person may not open. */
export const settingsGroups = () =>
	GROUPS.map((g) => ({
		id: g.id,
		title: g.short,
		icon: g.icon,
		items: g.cards.filter((c) => c.href.startsWith('/settings/') && !closed(c.href)).map((c): NavItem => ({ href: c.href, label: c.title, icon: c.icon, also: c.key === 'backups' ? ['/settings/maintenance'] : undefined }))
	})).filter((g) => g.items.length > 0);

const under = (path: string, base: string) => path === base || path.startsWith(`${base}/`);
const EXACT = ['/', '/settings'];
export const isCurrent = (it: NavItem, path: string) => (EXACT.includes(it.href) ? path === it.href : under(path, it.href)) || !!it.also?.some((b) => under(path, b));

/** The areas without what the person who is signed in cannot use; an area with nothing left goes too. */
export const areas = (): Area[] => AREAS.map((a) => ({ ...a, items: a.items.filter((it) => !closed(it.href)) })).filter((a) => a.items.length > 0);

/** The areas as the menu shows them. */
export const menuAreas = (): Area[] => areas().map((a) => ({ ...a, items: a.items.filter((it) => !it.off) }));

/** The most exact page wins: Sessions, not Security, on /settings/security/sessions. */
export function currentItem(items: NavItem[], path: string): NavItem | undefined {
	return items.filter((it) => isCurrent(it, path)).sort((a, b) => b.href.length - a.href.length)[0];
}

export function areaOf(path: string): string {
	if (['/infrastructure', '/docker', '/adopt', '/shield', '/servers', '/moves', '/settings/servers'].some((b) => under(path, b))) return 'infra';
	return under(path, '/settings') ? 'settings' : 'projects';
}

export const projectPath = (project: string) => `/projects/${encodeURIComponent(project)}`;
/** A project that has no service yet is not saved anywhere: the address says that it is new. */
export const newProjectPath = (project: string) => `${projectPath(project)}?new=1`;
