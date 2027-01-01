// The comparison. Every Coolify and Dokploy cell comes from docs/research/01-coolify-dokploy.md
// (researched 2026-11-20) and keeps that date; every CapRover and Dokku cell comes from
// docs/research/compare-caprover-dokku.md (2026-12-30, plan 0073). ServerDock cells are checked
// against this repository; `next` marks what is not in the latest release.
import { IDLE_RAM_MB, REPO } from '../config';
import { templates } from '../lib/templates';

export interface Cell { text: string; note?: string; next?: boolean }
export type ToolKey = 'coolify' | 'dokploy' | 'caprover' | 'dokku';
export type Row = { label: string; sd: Cell; sources: { name: string; href: string }[] } & Record<ToolKey, Cell>;

const NOTES = `${REPO}/blob/main/docs/research/`;
export const TOOLS: Record<ToolKey, { name: string; checked: string; research: string }> = {
	coolify: { name: 'Coolify', checked: '2026-11-20', research: `${NOTES}01-coolify-dokploy.md` },
	dokploy: { name: 'Dokploy', checked: '2026-11-20', research: `${NOTES}01-coolify-dokploy.md` },
	caprover: { name: 'CapRover', checked: '2026-12-30', research: `${NOTES}compare-caprover-dokku.md` },
	dokku: { name: 'Dokku', checked: '2026-12-30', research: `${NOTES}compare-caprover-dokku.md` },
};

const c = (text: string, note?: string): Cell => ({ text, note });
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
			{ label: 'Minimum server', sd: c('1 GB RAM'), coolify: c('2 GB RAM, 2 CPU'), dokploy: c('2 GB RAM'), caprover: c('1 GB RAM'), dokku: c('1 GB RAM, or less with swap', '2 GB with K3s'), sources: [...INSTALL, { name: 'CapRover get started', href: 'https://caprover.com/docs/get-started.html' }, { name: 'Dokku installation', href: 'https://dokku.com/docs/getting-started/installation/' }] },
			{ label: 'Panel memory when idle', sd: c(`${IDLE_RAM_MB} MB`, 'our benchmark'), coolify: c('310–670 MiB', 'user reports'), dokploy: c('700 MB–1 GB', 'user reports'), caprover: c('About 130 MiB', 'their website, with NGINX'), dokku: c('Not found in their docs', 'one blog: 95 MB'), sources: [{ name: 'Coolify #9489', href: `${R}/issues/9489` }, { name: 'Coolify #12145', href: `${R}/issues/12145` }, { name: 'Dokploy #3909', href: `${D}/issues/3909` }, { name: 'CapRover website', href: 'https://caprover.com/#memory' }, { name: 'Dokku architecture', href: 'https://dokku.com/docs/development/architecture/' }, { name: 'Dokku memory: a blog, 2026-01-28', href: 'https://selfhostable-dev.pages.dev/blog/coolify-vs-caprover-vs-dokku' }] },
			{ label: 'What it runs', sd: c('One Go binary, SQLite'), coolify: c('Laravel, Postgres, Redis'), dokploy: c('Next.js, Postgres, Docker Swarm'), caprover: c('Node.js, NGINX, Docker Swarm'), dokku: c('Bash and Go plugins, NGINX, state in files'), sources: [HOW, INSTALL[1], { name: 'CapRover package.json', href: 'https://raw.githubusercontent.com/caprover/caprover/master/package.json' }, { name: 'CapRover how it works', href: 'https://caprover.com/docs/fundamentals/how-caprover-works' }, { name: 'Dokku architecture', href: 'https://dokku.com/docs/development/architecture/' }, { name: 'Dokku proxies', href: 'https://dokku.com/docs/networking/proxy-management/' }] },
		],
	},
	{
		title: 'Deploying',
		rows: [
			{ label: 'Git push, image, Compose', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes'), caprover: c('Git and image yes; Compose import is experimental'), dokku: c('Git push and image yes; Compose: not found in their docs'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover website', href: 'https://caprover.com/' }, { name: 'CapRover Compose docs', href: 'https://caprover.com/docs/deployments/other/docker-compose' }, { name: 'CapRover Git docs', href: 'https://caprover.com/docs/deployments/git' }, { name: 'Dokku Git deploys', href: 'https://dokku.com/docs/deployment/methods/git/' }, { name: 'Dokku image deploys', href: 'https://dokku.com/docs/deployment/methods/image/' }] },
			{ label: 'Automatic HTTPS', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes'), caprover: c('Yes'), dokku: c('Yes, with its official Let’s Encrypt plugin'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover website', href: 'https://caprover.com/' }, { name: 'CapRover domains', href: 'https://caprover.com/docs/domains' }, { name: 'Dokku Let’s Encrypt plugin', href: 'https://github.com/dokku/dokku-letsencrypt' }] },
			{ label: 'Rollback', sd: c('Yes, plus auto-rollback on a failed health check'), coolify: c('Yes'), dokploy: c('Yes'), caprover: c('Yes, to a kept image; going back by itself: not found in their docs'), dokku: c('A failed deploy leaves the old version running; a command to go back later: not found in their docs'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover builds and logs', href: 'https://caprover.com/docs/deployments/builds-logs' }, { name: 'Dokku Docker local scheduler', href: 'https://dokku.com/docs/deployment/schedulers/docker-local/' }] },
			{ label: 'Databases with S3 backups', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes'), caprover: c('Databases yes; S3 backups: not found in their docs'), dokku: c('Yes, with its official plugins'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover website', href: 'https://caprover.com/' }, { name: 'CapRover backup', href: 'https://caprover.com/docs/server/backup' }, { name: 'CapRover app data', href: 'https://caprover.com/docs/data-persistence/backup-data' }, { name: 'Dokku Postgres plugin', href: 'https://github.com/dokku/dokku-postgres' }] },
			{ label: 'One-click templates', sd: c(`Yes, ${templates().length}; most are imported and untried`), coolify: c('Yes, 280+'), dokploy: c('Yes, 600+'), caprover: c('Yes, 370'), dokku: c('Not found in their docs', 'official plugins for databases'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover website', href: 'https://caprover.com/' }, { name: 'CapRover compare page', href: 'https://caprover.com/compare/coolify/' }, { name: 'Dokku plugin list', href: 'https://dokku.com/docs/community/plugins/' }] },
			{ label: 'PR preview deploys', sd: c('Yes'), coolify: c('Yes'), dokploy: c('Yes, for apps (Compose previews are requested)'), caprover: c('Not found in their docs'), dokku: c('Yes, through its official GitHub Action'), sources: [COOLIFY, { name: 'Dokploy #2028', href: `${D}/issues/2028` }, { name: 'CapRover Git docs', href: 'https://caprover.com/docs/deployments/git' }, { name: 'CapRover CI/CD', href: 'https://caprover.com/docs/deployments/ci-cd' }, { name: 'Dokku GitHub Action', href: 'https://github.com/dokku/github-action' }] },
		],
	},
	{
		title: 'Servers and teams',
		rows: [
			{ label: 'Multiple servers', sd: c('Yes, through an outbound agent'), coolify: c('Yes, over SSH'), dokploy: c('Yes, over SSH, and Swarm'), caprover: c('Yes, as a Docker Swarm; nodes are added over SSH'), dokku: c('Yes, as a K3s cluster; nodes are added over SSH'), sources: [COOLIFY, REMOTE, { name: 'CapRover multi-node', href: 'https://caprover.com/docs/scaling/multi-node' }, { name: 'Dokku K3s', href: 'https://dokku.com/docs/deployment/schedulers/k3s/' }, { name: 'Dokku installation', href: 'https://dokku.com/docs/getting-started/installation/' }, { name: 'Dokku Pro: multiple servers', href: 'https://pro.dokku.com/docs/features/multiple-servers/' }] },
			{ label: 'Teams and roles', sd: c('Admins and members; no organisations or per-project roles'), coolify: c('Yes, free'), dokploy: c('Roles yes; SSO, custom roles and audit logs are paid'), caprover: c('One administrator'), dokku: c('Several SSH keys; limits per app through a community plugin; teams in the paid Pro'), sources: [COOLIFY, LIC, { name: 'CapRover compare page', href: 'https://caprover.com/compare/coolify/' }, { name: 'CapRover discussion #1315', href: 'https://github.com/caprover/caprover/discussions/1315' }, { name: 'Dokku users', href: 'https://dokku.com/docs/deployment/user-management/' }, { name: 'Dokku acl plugin', href: 'https://github.com/dokku-community/dokku-acl' }, { name: 'Dokku Pro: teams', href: 'https://pro.dokku.com/docs/features/team-management/' }] },
		],
	},
	{
		title: 'Safety and openness',
		rows: [
			{ label: 'How it controls servers', sd: c('Typed Docker API calls, no shell; server jobs come from a short fixed list'), coolify: c('Shell commands over SSH as root'), dokploy: c('Docker API and SSH'), caprover: c('Docker API and Swarm; SSH to add a server'), dokku: c('Shell and Go plugins on the server; you send commands over SSH'), sources: [HOW, REMOTE, { name: 'Coolify security report (The Hacker News)', href: 'https://thehackernews.com/2026/01/coolify-discloses-11-critical-flaws.html' }, { name: 'CapRover package.json', href: 'https://raw.githubusercontent.com/caprover/caprover/master/package.json' }, { name: 'CapRover how it works', href: 'https://caprover.com/docs/fundamentals/how-caprover-works' }, { name: 'CapRover multi-node', href: 'https://caprover.com/docs/scaling/multi-node' }, { name: 'Dokku architecture', href: 'https://dokku.com/docs/development/architecture/' }, { name: 'Dokku Docker local scheduler', href: 'https://dokku.com/docs/deployment/schedulers/docker-local/' }] },
			{ label: '2FA and passkeys', sd: c('Both'), coolify: c('Both'), dokploy: c('Both'), caprover: c('2FA in the paid Pro; passkeys: not found in their docs'), dokku: c('Sign-in is by SSH key; no web sign-in without Pro. 2FA in Pro: not found in its docs'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover server docs', href: 'https://caprover.com/docs/server' }, { name: 'Dokku users', href: 'https://dokku.com/docs/deployment/user-management/' }, { name: 'Dokku Pro: users', href: 'https://pro.dokku.com/docs/features/user-management/' }, { name: 'Dokku Pro: access', href: 'https://pro.dokku.com/docs/getting-started/accessing/' }] },
			{ label: 'AI access (MCP)', sd: c('Read, secrets removed. Changes wait until you approve them'), coolify: c('Read and write'), dokploy: c('Yes, 508 tools'), caprover: c('Not found in their docs', 'unofficial servers exist'), dokku: c('Not found in their docs', 'unofficial servers exist'), sources: [COOLIFY, DOKPLOY, { name: 'CapRover CI/CD', href: 'https://caprover.com/docs/deployments/ci-cd' }, { name: 'CapRover server docs', href: 'https://caprover.com/docs/server' }, { name: 'CapRover unofficial MCP server', href: 'https://github.com/guilhermebkel/better-caprover-mcp' }, { name: 'Dokku docs', href: 'https://dokku.com/docs/community/plugins/' }, { name: 'Dokku unofficial MCP server', href: 'https://github.com/dokku-mcp/dokku-mcp' }] },
			{ label: 'Licence', sd: c('AGPL-3.0, all of it'), coolify: c('Apache-2.0'), dokploy: c('Apache-2.0 core, some source-available parts'), caprover: c('Apache-2.0; Pro is a paid extra'), dokku: c('MIT; Pro has a commercial licence'), sources: [COOLIFY, LIC, { name: 'CapRover licence', href: 'https://raw.githubusercontent.com/caprover/caprover/master/LICENSE' }, { name: 'CapRover terms', href: 'https://github.com/caprover/caprover/blob/master/TERMS_AND_CONDITIONS.md' }, { name: 'Dokku licence', href: 'https://raw.githubusercontent.com/dokku/dokku/master/LICENSE' }, { name: 'Dokku Pro licence', href: 'https://pro.dokku.com/docs/license/' }] },
			{ label: 'Hosted cloud option', sd: c('No'), coolify: c('Yes, from $5 a month'), dokploy: c('Yes, from $4.50 per server'), caprover: c('Not found in their docs'), dokku: c('Not found in their docs'), sources: [COOLIFY, LIC, { name: 'CapRover website', href: 'https://caprover.com/' }, { name: 'Dokku website', href: 'https://dokku.com/' }, { name: 'Dokku Pro website', href: 'https://pro.dokku.com/' }] },
		],
	},
];
export const row = (label: string): Row => GROUPS.flatMap((g) => g.rows).find((r) => r.label === label)!;
