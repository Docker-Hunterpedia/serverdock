// The main navigation, rendered twice (wide and narrow) by Header.astro.
export const MAIN_NAV = [
	{ href: '/install/', label: 'Install' },
	{ href: '/features/', label: 'Features' },
	{ href: '/benchmarks/', label: 'Benchmarks' },
	{ href: '/roadmap/', label: 'Roadmap' },
	{ href: '/docs/', label: 'Docs' },
] as const;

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
	{ href: '/docs/ui/', label: 'UI guide' },
	{ href: '/docs/#decisions', label: 'Decisions (ADRs)' },
] as const;
