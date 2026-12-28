// The Features page. Each row is checked against docs/features.md, docs/roadmap.md and CHANGELOG.md.
// `next` marks what is on the current branch and not in the latest release; `note` says what has
// not been tried yet, in the words of those files.
export interface Feature { title: string; text: string; next?: boolean; note?: string }
export interface Group { id: string; name: string; title: string; lead: string; shot: string; items: Feature[]; doc?: { href: string; label: string } }

export const GROUPS: Group[] = [
	{
		id: 'deploy',
		name: 'Deploy',
		title: 'Deploy, check, switch.',
		lead: 'The new version starts next to the old one and gets traffic only when it is healthy.',
		shot: 'deploy',
		doc: { href: '/docs/guides/first-deploy/', label: 'Your first deploy' },
		items: [
			{ title: 'Container images', text: 'Run any image. Credentials for a private registry are stored encrypted.' },
			{ title: 'Git push to deploy', text: 'Build a Dockerfile from a GitHub repository, with build limits, live build logs and commit statuses. A signed generic webhook works too.' },
			{ title: 'Docker Compose', text: 'A stack is checked against a policy and each service becomes a ServerDock service.' },
			{ title: 'Blue-green and rollback', text: 'A failed health check keeps the old version serving. Keep 1 to 10 versions per service and go back to one. Apps with a writable volume stop first.' },
			{ title: 'Auto-update', text: 'Off until you switch it on: patch or minor versions of a registry image, with a backup first and a rollback if the health check fails.' },
			{ title: 'More Git hosts', text: 'Push to deploy from GitLab, Gitea, Forgejo and Bitbucket Cloud.', note: 'Tested against their documented deliveries, not against the real services.' },
			{ title: 'Build elsewhere', text: 'Build on a builder server or in GitHub Actions, or without a Dockerfile with Railpack.', note: 'The GitHub workflow has not run in a real repository; Railpack has run with a minimal app only.' },
			{ title: 'Pull request previews', text: 'A copy of a project for each pull or merge request, removed when it is closed.', note: 'Not yet tried with a real GitHub App update or GitLab merge request.' },
		],
	},
	{
		id: 'run',
		name: 'Run',
		title: 'Settings that stay with the app.',
		lead: 'Variables, files, limits and jobs, kept with the version that ran with them.',
		shot: 'environment',
		items: [
			{ title: 'Variables and secrets', text: 'Secrets are stored encrypted. Showing one needs a signed-in person, and is recorded. A rollback restores the variables of that version.' },
			{ title: 'Volumes and limits', text: 'Named volumes, a private network per project, memory and CPU limits, and reported out-of-memory kills.' },
			{ title: 'Jobs and deploy commands', text: 'Run a command on a schedule, or before and after each deploy.' },
			{ title: 'Workers and copies', text: 'Several processes from one image, and several copies of an app.' },
			{ title: 'Files and config', text: 'Import a .env file, edit config files in the panel, or keep settings in serverdock.toml.' },
			{ title: 'Static sites', text: 'Files served by the proxy with no container, switched in one step.' },
		],
	},
	{
		id: 'domains',
		name: 'Domains',
		title: 'HTTPS without the chores.',
		lead: 'The proxy is built in. A certificate problem is shown, and does not take a running app down.',
		shot: 'service',
		items: [
			{ title: 'Automatic certificates', text: 'Let’s Encrypt for your domains, with a check that says what is wrong with DNS or ports.' },
			{ title: 'Your own certificates', text: 'Upload one once, such as a Cloudflare Origin certificate, and use it for every domain it covers.' },
			{ title: 'Site rules', text: 'A login in front of an app, redirects, and a maintenance page with your own words.' },
			{ title: 'Cloudflare and wildcards', text: 'DNS records and wildcard certificates through Cloudflare, or a tunnel for a server with no public IP.', note: 'DNS records and their certificates have worked with a real Cloudflare account. Wildcards and the tunnel have not been tried with one yet.' },
			{ title: 'TCP and UDP ports', text: 'For what cannot use a domain, open to a list of addresses or to everyone.' },
			{ title: 'Internal certificate authority', text: 'Certificates for private names.', note: 'Its root has not been trusted on a real device yet.' },
		],
	},
	{
		id: 'data',
		name: 'Databases and backups',
		title: 'Data with a way back.',
		lead: 'Create a database in one form and keep encrypted copies somewhere else.',
		shot: 'database',
		items: [
			{ title: 'PostgreSQL, MySQL, Redis', text: 'Created with a generated password, reachable by the other services of the project.' },
			{ title: 'S3 backups', text: 'Scheduled, encrypted and read back. A restore asks you to type a confirmation.', note: 'Not yet run against a real S3 service.' },
			{ title: 'ServerDock’s own state', text: 'Backed up daily and copied to your S3 target, with a restore you can rehearse.' },
			{ title: 'More engines and targets', text: 'MongoDB, ClickHouse, volume backups, and backups over SFTP or to a folder.' },
			{ title: 'Restore tests', text: 'A backup is restored into a throwaway container and read back, on a schedule.' },
			{ title: 'Upgrades and access', text: 'Major version upgrades with a way back, a Postgres pooler, access from outside over TLS and a read-only data browser.' },
		],
	},
	{
		id: 'apps',
		name: 'Projects and templates',
		title: 'Start from what you have.',
		lead: 'Group services in a project and see how they are connected.',
		shot: 'canvas',
		doc: { href: '/templates/', label: 'Browse templates' },
		items: [
			{ title: 'Projects', text: 'Services of a project reach each other by name on a private network.' },
			{ title: 'Templates', text: 'Ready apps with their database and passwords set up.' },
			{ title: 'Adopt running containers', text: 'Take over containers that already run on the server, with a dry run first and a way back.' },
			{ title: 'Environments', text: 'Staging next to production, with its own variables, domains and data. Promote a build between them.' },
		],
	},
	{
		id: 'servers',
		name: 'Servers',
		title: 'One panel, several servers.',
		lead: 'A new server runs one command and connects out to the panel.',
		shot: 'servers',
		items: [
			{ title: 'Outbound agent', text: 'Each server has its own certificate, which renews by itself. No inbound port and no stored SSH key.' },
			{ title: 'Its own proxy', text: 'A connected server can serve its own domains, and apps deploy there with the same health check.' },
			{ title: 'System updates', text: 'Check, install and restart the panel’s server from Settings, with a live log.' },
			{ title: 'Move apps', text: 'Move or copy an app to another server from the panel.', note: 'Tested with one Docker daemon only, not between two machines.' },
			{ title: 'Web terminal', text: 'A shell in an app’s container, and a server shell that stays off until root turns it on.' },
		],
	},
	{
		id: 'shield',
		name: 'ShieldDock',
		title: 'Plain words about your server.',
		lead: 'Checks that change nothing, and limits you switch on yourself.',
		shot: 'shield',
		items: [
			{ title: 'Host checks', text: 'SSH password sign-in, system updates, a restart the updates need, open ports and the firewall.' },
			{ title: 'Panel allowlist', text: 'Only your addresses can open the panel. A new list is on trial for 5 minutes and reverts by itself.' },
			{ title: 'App protection', text: 'Rate limits, rules by address, country or path, timed bans and security headers for each app.', note: 'Its browser check stops only simple scripts.' },
			{ title: 'Request log', text: 'Off by default. It leaves out query strings and can follow one request into your containers.' },
		],
	},
	{
		id: 'monitoring',
		name: 'Monitoring',
		title: 'Know when to look.',
		lead: 'Usage per service and alerts, without a second monitoring stack.',
		shot: 'metrics',
		items: [
			{ title: 'Usage', text: 'CPU, memory, disk and swap of the server, and CPU and memory per service. A value that cannot be read says unknown.' },
			{ title: 'Alerts', text: 'By e-mail, Telegram or webhook. One message per problem and a reminder after a day.' },
			{ title: 'Clean-up', text: 'Old images are removed automatically. ServerDock does not remove what it did not create without your confirmation.' },
			{ title: 'More channels', text: 'Discord, Slack, ntfy, Gotify, Pushover and notifications on a phone or browser.', note: 'Phone notifications have not been tried on a real phone.' },
		],
	},
	{
		id: 'logs',
		name: 'Logs and Docker',
		title: 'See what is really there.',
		lead: 'Live output while you watch, search when you need it, and everything Docker runs.',
		shot: 'docker',
		items: [
			{ title: 'Live logs and search', text: 'Read only while someone watches. Deploy logs have terminal control characters removed.' },
			{ title: 'The Docker page', text: 'Containers, images, volumes and networks, including ones ServerDock did not create, with a preview before anything is removed.' },
			{ title: 'True state', text: 'A service says Running when ServerDock knows, and Unknown when it does not.' },
		],
	},
	{
		id: 'access',
		name: 'Access and API',
		title: 'Sign in safely. Automate the rest.',
		lead: 'The panel, the API and AI clients share one list of typed actions.',
		shot: 'projects',
		items: [
			{ title: 'Two-factor and passkeys', text: 'A guided first run, a second factor from the start, recovery codes and passkeys.' },
			{ title: 'REST API and audit', text: 'An OpenAPI document, tokens that expire, and a record of every action.' },
			{ title: 'MCP', text: 'AI clients can look at services, deploys and checks, with secrets removed.' },
			{ title: 'Command line', text: 'serverdock app deploys, rolls back and reads logs; serverdock up sends a folder.' },
			{ title: 'Changes from AI clients', text: 'A client can ask for a deploy or a restart. Nothing runs until you approve it.', note: 'No run with a real AI client yet.' },
			{ title: 'Members', text: 'Invite people with a one-time link. A member deploys and runs apps without being an admin.' },
		],
	},
];

/** From docs/roadmap.md and docs/features.md: none of this is built. */
export const PLANNED: { phase: string; items: string }[] = [
	{ phase: 'Phase 3A: no SSH, new project page', items: 'Every server command as a button, a canvas for each project, shared variables and networks, and a guide for every topic.' },
	{ phase: 'Phase 3B: moving in', items: 'Import from Dokploy and Coolify, to a new server or beside the old panel, with a check first and a way back.' },
	{ phase: 'Phase 3C: ShieldDock security', items: 'Known vulnerabilities, end of support, unsafe app dependencies and SSH protection.' },
	{ phase: 'Phase 3D: many servers', items: 'System updates a few servers at a time, uptime checks and status pages, and staging with real data.' },
	{ phase: 'Phase 4: daily comfort and teams', items: 'Idle apps that sleep, Postgres recovery to a point in time, a file browser for volumes, roles per project, single sign-on and audit export.' },
	{ phase: 'Phase 5: company and scale', items: 'An optional Postgres backend for high availability and a private network between servers.' },
];
