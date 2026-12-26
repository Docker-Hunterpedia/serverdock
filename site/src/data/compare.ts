// The comparison. Every Coolify and Dokploy cell comes from docs/research/01-coolify-dokploy.md
// (researched 2026-11-20) and keeps that date. ServerDock cells are checked against this repository;
// `next` marks what is not in the latest release.
import { IDLE_RAM_MB, REPO } from '../config';
import { templates } from '../lib/templates';

export interface Cell { text: string; note?: string; next?: boolean }
export interface Row { label: string; sd: Cell; coolify: Cell; dokploy: Cell; sources: { name: string; href: string }[] }

const c = (text: string, note?: string): Cell => ({ text, note });
const next = (text: string): Cell => ({ text, next: true });
const R = 'https://github.com/coollabsio/coolify';
const D = 'https://github.com/Dokploy/dokploy';
const LIC = { name: 'Dokploy licence post', href: 'https://dokploy.com/blog/we-are-updating-dokploys-open-source-license' };
const COOLIFY = { name: 'Coolify repository', href: R };
const DOKPLOY = { name: 'Dokploy repository', href: D };
const INSTALL = [{ name: 'Coolify installation docs', href: 'https://coolify.io/docs/get-started/installation' }, { name: 'Dokploy installation docs', href: 'https://docs.dokploy.com/docs/core/installation' }];
const HOW = { name: 'Coolify: how it works', href: 'https://coolify.io/docs/core/how-coolify-works' };
const REMOTE = { name: 'Dokploy remote servers', href: 'https://docs.dokploy.com/docs/core/remote-servers' };

export const GROUPS: { title: string; rows: Row[] }[] = [
	{
		title: 'Footprint',
		rows: [
			{ label: 'Minimum server', sd: c('1 GB RAM'), coolify: c('2 GB RAM, 2 CPU'), dokploy: c('2 GB RAM'), sources: INSTALL },
			{ label: 'Panel memory when idle', sd: c(`${IDLE_RAM_MB} MB`, 'our CI'), coolify: c('310–670 MiB', 'user reports'), dokploy: c('700 MB–1 GB', 'user reports'), sources: [{ name: 'Coolify #9489', href: `${R}/issues/9489` }, { name: 'Coolify #12145', href: `${R}/issues/12145` }, { name: 'Dokploy #3909', href: `${D}/issues/3909` }] },
			{ label: 'What it runs', sd: c('One Go binary, SQLite'), coolify: c('Laravel, Postgres, Redis'), dokploy: c('Next.js, Postgres, Docker Swarm'), sources: [HOW, INSTALL[1]] },
		],
	},
	{
		title: 'Deploying',
		rows: [
			{ label: 'Git push, image, Compose', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'Automatic HTTPS', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'Rollback', sd: c('Yes, plus auto-rollback on a failed health check'), coolify: c('Yes'), dokploy: c('Yes'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'Databases with S3 backups', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'One-click templates', sd: next(`Yes, ${templates().length}; most are imported and untried`), coolify: c('Yes, 280+'), dokploy: c('Yes, 600+'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'PR preview deploys', sd: next('Yes'), coolify: c('Yes'), dokploy: c('Yes, for apps (Compose previews are requested)'), sources: [COOLIFY, { name: 'Dokploy #2028', href: `${D}/issues/2028` }] },
		],
	},
	{
		title: 'Servers and teams',
		rows: [
			{ label: 'Multiple servers', sd: c('Yes, through an outbound agent'), coolify: c('Yes, over SSH'), dokploy: c('Yes, over SSH, and Swarm'), sources: [COOLIFY, REMOTE] },
			{ label: 'Teams and roles', sd: next('Admins and members; no organisations or per-project roles'), coolify: c('Yes, free'), dokploy: c('Roles yes; SSO, custom roles and audit logs are paid'), sources: [COOLIFY, LIC] },
		],
	},
	{
		title: 'Safety and openness',
		rows: [
			{ label: 'How it controls servers', sd: c('Typed Docker API calls, no shell'), coolify: c('Shell commands over SSH as root'), dokploy: c('Docker API and SSH'), sources: [HOW, REMOTE, { name: 'Coolify security report (The Hacker News)', href: 'https://thehackernews.com/2026/01/coolify-discloses-11-critical-flaws.html' }] },
			{ label: '2FA and passkeys', sd: c('Both'), coolify: c('Both'), dokploy: c('Both'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'AI access (MCP)', sd: c('Read-only, secrets removed. Next release: change requests you approve'), coolify: c('Read and write'), dokploy: c('Yes, 508 tools'), sources: [COOLIFY, DOKPLOY] },
			{ label: 'Licence', sd: c('AGPL-3.0, all of it'), coolify: c('Apache-2.0'), dokploy: c('Apache-2.0 core, some source-available parts'), sources: [COOLIFY, LIC] },
			{ label: 'Hosted cloud option', sd: c('No'), coolify: c('Yes, from $5 a month'), dokploy: c('Yes, from $4.50 per server'), sources: [COOLIFY, LIC] },
		],
	},
];
export const RESEARCH = `${REPO}/blob/main/docs/research/01-coolify-dokploy.md`;
export const row = (label: string): Row => GROUPS.flatMap((g) => g.rows).find((r) => r.label === label)!;
