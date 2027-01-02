// The guides on /guides/ and in the sidebar of a guide page: categories in order, and for each guide a
// short label and one sentence, both taken from what the guide says. The build fails when this list and
// docs/guides/*.md differ, so a new guide cannot be left out.
import { REPO_ROOT, expandPatterns } from '../lib/docs.mjs';

export interface Guide { slug: string; href: string; label: string; text: string }
export interface GuideCategory { id: string; title: string; guides: Guide[] }

const list: [title: string, guides: [slug: string, label: string, text: string][]][] = [
	['Start here', [
		['first-deploy', 'Deploy your first app', 'Go from a fresh server to a running app on HTTPS.'],
		['adopting', 'Adopt an app that already runs', 'Make a project out of containers that already run on the server, with a way back.'],
	]],
	['Deploy an app', [
		['git-providers', 'Deploy on a push from GitLab, Gitea or Bitbucket', 'Set up a webhook so that a push to your branch builds and deploys, also from Forgejo.'],
		['static-sites', 'Host a static site', 'Serve finished files from the proxy, with no container and no memory of its own.'],
		['templates', 'Install an app from a template', 'Choose an app from the built-in catalog and learn which templates are tested.'],
		['builds-elsewhere', 'Build on another machine', 'Move builds to a connected server or to GitHub Actions.'],
		['config-file', 'Configure an app with serverdock.toml', 'Keep the way your app runs in a file in your repository.'],
	]],
	['Run your app', [
		['app-logs', 'Read an app\'s output', 'Follow what an app prints, or read the minutes before something happened.'],
		['project-page', 'See a project on one page', 'Arrange the services of a project on a canvas, or list them in a grid.'],
		['project-settings', 'Project settings and environments', 'Give a project a title, add environments, or delete it.'],
		['shared-variables', 'Share variables between services', 'Set a value once and use it in many services.'],
		['stop-and-start', 'Stop and start a service', 'Stop a service for a while without deleting it, and know what may start it again.'],
		['deploy-lock', 'Lock deploys', 'Keep the running version: refuse new ones until you lift the lock.'],
		['when-an-app-is-not-available', 'When an app is not available', 'What visitors see during maintenance or a deploy, and when the page reloads by itself.'],
		['environments', 'Add staging and other environments', 'Try a version in one environment, then promote the same image to the next.'],
		['missed-pushes', 'Pushes missed while ServerDock was down', 'After a start, missed pushes are caught up where that is safe, and shown with a Deploy button where not.'],
		['previews', 'Preview pull requests', 'Run a copy of your project for each pull request, at its own address.'],
		['workers-and-copies', 'Run workers and several copies', 'Share visitors between containers and run background programs beside the app.'],
		['migrations', 'Run database migrations on deploy', 'Run your migration command before the new version goes live.'],
		['why-a-deploy-failed', 'When a deploy fails', 'What the reasons mean, the buttons that fix them, and the question for your AI.'],
		['networks', 'Control which services reach each other', 'Separate the database, share a network between projects, or cut a service off the internet.'],
	]],
	['Domains and HTTPS', [
		['dns-cloudflare', 'Manage DNS with Cloudflare', 'Let ServerDock make your DNS records and get wildcard certificates.'],
		['cloudflare-tunnel', 'Serve sites through Cloudflare Tunnel', 'Serve sites from a server with no public IP or no open port.'],
		['internal-ca', 'Use HTTPS for private names', 'Make ServerDock a certificate authority for names no public authority certifies.'],
		['public-ports', 'Open a public port', 'Forward TCP or UDP straight to an app, or reach a database from outside.'],
		['ipv6-for-apps', 'Let apps call out over IPv6', 'Switch on outgoing IPv6 for your apps on a server.'],
	]],
	['Databases and backups', [
		['databases', 'Configure a managed database', 'See what is held fixed on a database ServerDock created, and which variables you may set.'],
		['database-health', 'Find out why a database is slow', 'Read connections, size, memory and slow queries, only when you ask.'],
		['loading-data', 'Load a dump or files', 'Bring a database dump or an archive of files into an app from somewhere else.'],
		['database-upgrades', 'Upgrade a database major version', 'Copy Postgres, MySQL or Redis data to a new version and keep the old volume.'],
		['volume-backups', 'Back up app volumes', 'Copy an app’s files on a schedule, encrypted, and restore them.'],
		['restore-from-s3', 'Restore ServerDock from a backup', 'Bring ServerDock back from the dashboard or the console, and go back if needed.'],
	]],
	['Logs and alerts', [
		['notifications', 'Get alerts in chat and e-mail', 'Add a channel, choose its apps and follow deploys as they start and end.'],
		['request-logs', 'Search request logs', 'See every request to an app and follow one by its ID.'],
		['terminal', 'Open a terminal in an app', 'Get a shell inside an app’s container, in the browser.'],
		['phone-app', 'Get alerts on your phone', 'Receive urgent alerts as notifications on a phone or computer.'],
	]],
	['Security and people', [
		['people', 'Invite other people', 'Add members and see what a member can and cannot do.'],
		['lost-login', 'Get back in after losing your login', 'Reset one login on the server, without removing anyone or stopping an app.'],
		['app-protection', 'Protect your apps from unwanted traffic', 'Limit requests, block addresses or countries, and stop scanners.'],
		['server-shell', 'Use the shell on the server', 'Turn on an admin shell for the server and open it from the panel.'],
		['vulnerabilities', 'Check your server for known problems', 'Compare the installed packages with published security lists.'],
		['end-of-support', 'See when software stops getting fixes', 'Know the date your system, databases and apps get no more security fixes.'],
		['app-dependencies', 'Check the packages your apps use', 'Switch on a check of an app’s lock file for known problems.'],
		['ssh-protection', 'Protect SSH sign-in', 'Turn password sign-in off, limit root, and see failed sign-ins, with a way back.'],
	]],
	['Servers', [
		['your-server', 'Manage your server from the dashboard', 'Restart services, read logs, free space, change settings and repair ServerDock with buttons.'],
		['firewall', 'Turn on the server\'s firewall', 'Close every port you do not need, limit who may use SSH, and get the old rules back if a change locks you out.'],
		['update-serverdock', 'Update ServerDock', 'Update from the dashboard, see each step and know what happened if it fails.'],
		['add-a-server', 'Add a server', 'Manage another server from the panel without opening a port on it.'],
		['moving-apps', 'Move an app to another server', 'Move an app, its volumes and its domains, and keep the old copy to go back.'],
		['safe-server-updates', 'Update the server safely', 'Install Linux updates from the panel or over SSH, without surprises.'],
	]],
	['Automation and AI', [
		['cli', 'Use the command line and CI', 'Deploy, roll back and read logs from a Linux terminal or a CI job.'],
		['mcp', 'Connect an AI client with MCP', 'Let an AI client look at your server and ask for changes you approve.'],
	]],
];

export const GUIDE_CATEGORIES: GuideCategory[] = list.map(([title, guides]) => ({
	id: title.toLowerCase().replaceAll(' ', '-'),
	title,
	guides: guides.map(([slug, label, text]) => ({ slug, label, text, href: `/docs/guides/${slug}/` })),
}));

/** Every guide, in reading order. */
export const GUIDES: Guide[] = GUIDE_CATEGORIES.flatMap((c) => c.guides);

const files = expandPatterns(REPO_ROOT, ['docs/guides/*.md']).map((p) => p.slice('docs/guides/'.length, -'.md'.length));
const listed = GUIDES.map((g) => g.slug);
const problems = [
	...files.filter((f) => !listed.includes(f)).map((f) => `docs/guides/${f}.md is not listed`),
	...listed.filter((s) => !files.includes(s)).map((s) => `"${s}" is listed but docs/guides/${s}.md does not exist`),
	...listed.filter((s, i) => listed.indexOf(s) !== i).map((s) => `"${s}" is listed twice`),
];
if (problems.length > 0) throw new Error(`src/data/guides.ts: ${problems.join('; ')}`);
