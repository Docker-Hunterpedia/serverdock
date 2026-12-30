// The Create menu of a project. Application, Database and Compose open over the page when it can show them (plan 0051 D14).
import type { MenuEntry } from './MenuButton.svelte';
import type { Shown } from './ProjectDialog.svelte';

export function createEntries(project: string, show?: (what: Shown) => void): MenuEntry[] {
	const q = `?project=${encodeURIComponent(project)}`;
	const at = (kind: 'application' | 'database' | 'compose', href: string) => (show ? { onpick: () => show({ kind }) } : { href });
	return [
		{ label: 'Application', icon: 'services', ...at('application', `/services/new${q}`) },
		{ label: 'Database', icon: 'databases', ...at('database', `/databases/new${q}`) },
		{ label: 'Compose', icon: 'docker', ...at('compose', `/compose${q}`) },
		// A template makes a project of its own, so it cannot add to this one.
		{ label: 'Template (new project)', icon: 'pkg', href: '/templates' }
	];
}
