// The Create menu of a project. Each entry is a full page (dialogs: plan 0051 S4).
import type { MenuEntry } from './MenuButton.svelte';

export function createEntries(project: string): MenuEntry[] {
	const q = `?project=${encodeURIComponent(project)}`;
	return [
		{ label: 'Application', icon: 'services', href: `/services/new${q}` },
		{ label: 'Database', icon: 'databases', href: `/databases/new${q}` },
		{ label: 'Compose', icon: 'docker', href: `/compose${q}` },
		// A template makes a project of its own, so it cannot add to this one.
		{ label: 'Template (new project)', icon: 'pkg', href: '/templates' }
	];
}
