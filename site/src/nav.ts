// The main navigation, rendered twice (wide and narrow) by Header.astro.
import { REPO } from './config';

// Features, Docs, Security, Philosophy, Compare, Roadmap, Changelog and Contact (the approved 2026-12-12 designs). Changelog and Contact live on GitHub:
// Contact is the repository's Discussions (no e-mail address is published). Benchmarks stays in the footer.
export interface NavItem { href: string; label: string; external?: boolean }
export const MAIN_NAV: readonly NavItem[] = [
	{ href: '/install/', label: 'Install' },
	{ href: '/features/', label: 'Features' },
	{ href: '/docs/', label: 'Docs' },
	{ href: '/security/', label: 'Security' },
	{ href: '/philosophy/', label: 'Philosophy' },
	{ href: '/compare/', label: 'Compare' },
	{ href: '/roadmap/', label: 'Roadmap' },
	{ href: `${REPO}/blob/main/CHANGELOG.md`, label: 'Changelog', external: true },
	{ href: `${REPO}/discussions`, label: 'Contact', external: true },
];

// The docs sidebar (plan 0014 section 3.2). Decisions are one entry: the ADR list is on the docs index.
// Labels differ from the main nav's (Features, Roadmap), so one link name never has two destinations.
export const DOCS_NAV = [
	{ href: '/docs/', label: 'Docs overview' },
	{ href: '/docs/install/', label: 'Install (full reference)' },
	{ href: '/docs/guides/first-deploy/', label: 'Your first deploy' },
	{ href: '/docs/vision/', label: 'Vision' },
	{ href: '/docs/features/', label: 'Feature list' },
	{ href: '/docs/architecture/', label: 'Architecture' },
	{ href: '/docs/roadmap/', label: 'Roadmap (full text)' },
	{ href: '/docs/security/', label: 'Threat model' },
	{ href: '/docs/security-evidence/', label: 'Security evidence' },
	{ href: '/docs/security-risks/', label: 'Gaps and accepted risks' },
	{ href: '/docs/security-unattended/', label: 'What runs unattended' },
	{ href: '/docs/ui/', label: 'UI guide' },
	{ href: '/docs/#decisions', label: 'Decisions (ADRs)' },
] as const;
