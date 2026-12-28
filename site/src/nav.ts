import { REPO } from './config';

export interface NavItem { href: string; label: string; external?: boolean }

/** The header and the phone menu. Everything else lives in the footer. */
export const MAIN_NAV: readonly NavItem[] = [
	{ href: '/features/', label: 'Features' },
	{ href: '/templates/', label: 'Templates' },
	{ href: '/guides/', label: 'Guides' },
	{ href: '/docs/', label: 'Docs' },
	{ href: '/compare/', label: 'Compare' },
	{ href: '/security/', label: 'Security' },
];

export const FOOTER: readonly { title: string; items: NavItem[] }[] = [
	{
		title: 'Product',
		items: [
			{ href: '/features/', label: 'Features' },
			{ href: '/templates/', label: 'Templates' },
			{ href: '/install/', label: 'Install' },
			{ href: '/roadmap/', label: 'Roadmap' },
			{ href: `${REPO}/blob/main/CHANGELOG.md`, label: 'Changelog', external: true },
		],
	},
	{
		title: 'Documentation',
		items: [
			{ href: '/docs/', label: 'Docs overview' },
			{ href: '/guides/', label: 'Guides' },
			{ href: '/docs/guides/first-deploy/', label: 'Your first deploy' },
			{ href: '/docs/install/', label: 'Install reference' },
			{ href: '/docs/architecture/', label: 'Architecture' },
			{ href: '/docs/ui/', label: 'UI guide' },
		],
	},
	{
		title: 'Project',
		items: [
			{ href: REPO, label: 'GitHub', external: true },
			{ href: `${REPO}/discussions`, label: 'Discussions', external: true },
			{ href: '/contributing/', label: 'Contributing' },
			{ href: '/philosophy/', label: 'Philosophy' },
		],
	},
	{
		title: 'Trust',
		items: [
			{ href: '/security/', label: 'Security policy' },
			{ href: '/docs/security/', label: 'Threat model' },
			{ href: '/benchmarks/', label: 'Benchmarks' },
			{ href: '/compare/', label: 'Compare' },
		],
	},
];

/** The docs sidebar. Decisions are one entry: their list is on the docs index. */
export const DOCS_NAV: readonly { title: string; items: NavItem[] }[] = [
	{
		title: 'Get started',
		items: [
			{ href: '/docs/', label: 'Docs overview' },
			{ href: '/docs/install/', label: 'Install (full reference)' },
			{ href: '/docs/guides/first-deploy/', label: 'Your first deploy' },
			{ href: '/guides/', label: 'All guides' },
			{ href: '/docs/compose-support/', label: 'What a Compose file may hold' },
		],
	},
	{
		title: 'About',
		items: [
			{ href: '/docs/vision/', label: 'Vision' },
			{ href: '/docs/features/', label: 'Feature list' },
			{ href: '/docs/architecture/', label: 'Architecture' },
			{ href: '/docs/roadmap/', label: 'Roadmap (full text)' },
			{ href: '/docs/ui/', label: 'UI guide' },
		],
	},
	{
		title: 'Security',
		items: [
			{ href: '/docs/security/', label: 'Threat model' },
			{ href: '/docs/security-evidence/', label: 'Security evidence' },
			{ href: '/docs/security-risks/', label: 'Gaps and accepted risks' },
			{ href: '/docs/security-unattended/', label: 'What runs unattended' },
		],
	},
	{ title: 'Records', items: [{ href: '/docs/#decisions', label: 'Decisions (ADRs)' }] },
];
