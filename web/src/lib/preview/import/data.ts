// Preview only (import, phase 3): what was "found" on the example server. Nothing calls the API.

export type Verdict = 'auto' | 'need' | 'outside';
export const VERDICT_WORD: Record<Verdict, string> = { auto: 'Moves by itself', need: 'Needs you', outside: 'Stays outside' };

export type Service = {
	id: string;
	project: string;
	name: string;
	kind: 'git' | 'image' | 'worker' | 'database';
	running: boolean;
	verdict: Verdict;
	reason: string;
	/** The image, when Docker knows it. */
	image: string;
	/** Git source: only in the old panel's records. */
	git?: string;
	domains: string[];
	/** Domains that only the old panel's records know. */
	hiddenDomains?: boolean;
	volumes: { name: string; gb: number }[];
	ports: string;
	/** Scheduled jobs: only in the old panel's records. */
	job?: string;
	/** Database backups: only in the old panel's records. */
	backup?: string;
	networks: string;
	/** Things that are set up again, or that do not move. */
	extra?: { word: 'Set up again' | 'Does not move' | 'Protection' | 'Not needed'; text: string }[];
};

const PROXY = 'dokploy-network (not needed here: ServerDock reaches apps by itself)';

export const SERVICES: Service[] = [
	{
		id: 'shop/web', project: 'shop', name: 'web', kind: 'git', running: true, verdict: 'need',
		reason: 'Connect your Git account so ServerDock can fetch the code.',
		image: 'Built on this server with a Dockerfile', git: 'git.example.com/shop/storefront, branch main',
		domains: ['shop.example.com', 'www.shop.example.com'], volumes: [{ name: 'uploads', gb: 2.1 }], ports: '3000, inside only', job: 'None', networks: PROXY,
		extra: [{ word: 'Set up again', text: 'The deploy webhook at your Git host, and pull request previews.' }]
	},
	{
		id: 'shop/api', project: 'shop', name: 'api', kind: 'git', running: true, verdict: 'need',
		reason: 'Connect Git, and type PAYMENT_KEY: it points to a vault and its value is not stored here.',
		image: 'Built on this server with a Dockerfile', git: 'git.example.com/shop/api, branch main',
		domains: ['api.shop.example.com'], hiddenDomains: true, volumes: [], ports: '8080, inside only', job: 'send-invoices, every day at 02:00', networks: PROXY,
		extra: [{ word: 'Set up again', text: 'The deploy webhook. Scheduled jobs run in a new short container, so try them once.' }]
	},
	{
		id: 'shop/worker', project: 'shop', name: 'worker', kind: 'worker', running: true, verdict: 'need',
		reason: 'Built with Nixpacks, which ServerDock does not build. Give a Dockerfile or a ready image.',
		image: 'Built on this server with Nixpacks', git: 'git.example.com/shop/worker, branch main',
		domains: [], volumes: [], ports: 'None', job: 'None', networks: PROXY
	},
	{
		id: 'shop/db', project: 'shop', name: 'db', kind: 'database', running: true, verdict: 'auto',
		reason: 'PostgreSQL 16 is copied with a dump and a restore.',
		image: 'postgres:16', domains: [], volumes: [{ name: 'db-data', gb: 6.4 }], ports: '5432, inside only', job: 'None', backup: 'Every night to S3', networks: PROXY
	},
	{
		id: 'blog/web', project: 'blog', name: 'web', kind: 'image', running: true, verdict: 'auto',
		reason: 'A Compose service with a fixed image. Its network is kept.',
		image: 'nginx:1.27-alpine', domains: ['blog.example.com'], volumes: [], ports: '80, inside only', job: 'None', networks: 'frontend (kept), dokploy-network (not needed)'
	},
	{
		id: 'blog/app', project: 'blog', name: 'app', kind: 'image', running: true, verdict: 'auto',
		reason: 'Both of its networks are kept, so web still cannot reach the database.',
		image: 'ghost:5.101-alpine', domains: [], volumes: [{ name: 'content', gb: 1.8 }], ports: '2368, inside only', job: 'None', networks: 'frontend and database (both kept)'
	},
	{
		id: 'blog/mysql', project: 'blog', name: 'mysql', kind: 'database', running: true, verdict: 'auto',
		reason: 'MySQL 8.4 is copied with a dump and a restore.',
		image: 'mysql:8.4', domains: [], volumes: [{ name: 'mysql-data', gb: 1.2 }], ports: '3306, inside only', job: 'None', backup: 'None', networks: 'database (kept)'
	},
	{
		id: 'docs/site', project: 'docs', name: 'site', kind: 'image', running: true, verdict: 'auto',
		reason: 'Behind a password: basic auth is set up again before the domain moves.',
		image: 'ghcr.io/example/docs:2.4', domains: ['docs.example.com'], volumes: [], ports: '80, inside only', job: 'None', networks: PROXY,
		extra: [{ word: 'Protection', text: 'Basic auth, 2 users. The same names and passwords keep working.' }]
	},
	{
		id: 'tools/files', project: 'tools', name: 'files', kind: 'image', running: true, verdict: 'need',
		reason: 'The app moves, but one Traefik rule of it cannot. Decide whether to move it without that rule.',
		image: 'ghcr.io/example/files:3.2', domains: ['files.example.com'], volumes: [{ name: 'files-data', gb: 4.6 }], ports: '8080, inside only', job: 'None', networks: PROXY,
		extra: [{ word: 'Does not move', text: 'Traefik middleware “strip-prefix” for /files.' }]
	},
	{
		id: 'tools/old-admin', project: 'tools', name: 'old-admin', kind: 'image', running: false, verdict: 'auto',
		reason: 'It is stopped, and it stays stopped after the move.',
		image: 'ghcr.io/example/admin:1.0', domains: ['admin.example.com'], hiddenDomains: true, volumes: [], ports: '8000, inside only', job: 'None', networks: PROXY
	},
	{
		id: 'crm/app', project: 'crm', name: 'app', kind: 'image', running: true, verdict: 'need',
		reason: 'Its image is private and needs a registry login.',
		image: 'registry.example.com/crm/app:4.1', domains: ['crm.example.com'], volumes: [{ name: 'crm-files', gb: 0.5 }], ports: '8000, inside only', job: 'None', networks: PROXY
	},
	{
		id: 'crm/db', project: 'crm', name: 'db', kind: 'database', running: true, verdict: 'auto',
		reason: 'Moves as an app: no table browser. Its volume can be backed up.',
		image: 'mariadb:11', domains: [], volumes: [{ name: 'crm-db', gb: 1.1 }], ports: '3306, inside only', job: 'None', backup: 'Every night, on this server', networks: PROXY,
		extra: [{ word: 'Set up again', text: 'The nightly database backup. ServerDock backs up its volume instead.' }]
	},
	{
		id: 'status/page', project: 'status', name: 'page', kind: 'image', running: true, verdict: 'auto',
		reason: 'A fixed image with one volume.',
		image: 'ghcr.io/example/status-page:1.8', domains: ['status.example.com'], volumes: [{ name: 'status-data', gb: 0.3 }], ports: '3001, inside only', job: 'None', networks: PROXY
	},
	{
		id: 'status/checker', project: 'status', name: 'checker', kind: 'worker', running: false, verdict: 'auto',
		reason: 'It is stopped, and it stays stopped after the move.',
		image: 'ghcr.io/example/checker:0.9', domains: [], volumes: [], ports: 'None', job: 'None', networks: PROXY
	},
	{
		id: 'monitor/agent', project: 'monitor', name: 'agent', kind: 'worker', running: true, verdict: 'outside',
		reason: 'It needs full rights on the server, which ServerDock does not give to apps.',
		image: 'ghcr.io/example/agent:2.1', domains: ['monitor.example.com'], volumes: [], ports: '9100, inside only', job: 'None', networks: PROXY
	}
];

export const PROJECTS = ['shop', 'blog', 'docs', 'tools', 'crm', 'status', 'monitor'];

/** The service that cannot move: it keeps running where it is. */
export const OUTSIDE = { id: 'monitor/agent', domain: 'monitor.example.com' };

/** What is switched: an app, or a whole Compose stack. */
export type App = { id: string; label: string; group: string; services: string[]; domains: string[]; running: boolean };
const app = (id: string, group: string, services = [id]): App => {
	const list = SERVICES.filter((s) => services.includes(s.id));
	return { id, label: id, group, services, domains: list.flatMap((s) => s.domains), running: list.some((s) => s.running) };
};
export const APPS: App[] = [
	app('shop/web', 'shop'),
	app('shop/api', 'shop'),
	app('shop/worker', 'shop'),
	app('blog', 'blog', ['blog/web', 'blog/app', 'blog/mysql']),
	app('docs/site', 'docs'),
	app('tools/files', 'files'),
	app('tools/old-admin', 'old-admin'),
	app('status/page', 'status'),
	app('status/checker', 'checker'),
	app('crm/app', 'crm')
	// monitor/agent is not here: it is never copied or switched.
];

/** Apps of one group share data, so they are switched at the same moment. */
export type Group = { id: string; name: string; gb: number; stop: string; with?: string };
export const GROUPS: Group[] = [
	{ id: 'shop', name: 'shop', gb: 8.5, stop: 'about 4 minutes', with: 'They share the database db, so they move together.' },
	{ id: 'blog', name: 'blog (Compose)', gb: 3, stop: 'about 2 minutes', with: 'Its 3 services move together.' },
	{ id: 'docs', name: 'docs/site', gb: 0, stop: 'a few seconds' },
	{ id: 'files', name: 'tools/files', gb: 4.6, stop: 'about 2 minutes' },
	{ id: 'old-admin', name: 'tools/old-admin', gb: 0, stop: 'none, it is stopped' },
	{ id: 'status', name: 'status/page', gb: 0.3, stop: 'under a minute' },
	{ id: 'checker', name: 'status/checker', gb: 0, stop: 'none, it is stopped' },
	{ id: 'crm', name: 'crm', gb: 1.6, stop: 'about 1 minute', with: 'The app and its database db move together.' }
];

// One decimal at most, so a sum such as 18.000000000000004 reads as 18.
export const gb = (n: number) => `${Math.round(n * 10) / 10} GB`;
export const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
