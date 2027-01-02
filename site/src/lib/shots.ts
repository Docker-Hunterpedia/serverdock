// The dashboard screenshots: files and manifest.json are made by scripts/screens-local.mjs from a
// running demo. The build reads them only.
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

export interface ShotFile { name: string; width: number; height: number; bytes: number }
export interface Shot { id: string; path: string; viewport: 'desktop' | 'phone'; files: ShotFile[] }

const ALT: Record<string, string> = {
	home: 'The first page, Home: four figures, a list of what needs attention with a button for each line, and the newest deploys.',
	projects: 'The page Your projects: a search, filters, and one card for each project with the state of its services.',
	canvas: 'A project shown as connected cards: web and worker use api, and api uses the db database.',
	service: 'The General tab of the web service: live version, CPU and memory, its domains, health check and container.',
	logs: 'The Logs tab of a service, with live output and search.',
	firewall: 'The Firewall tab of this server: it is on, with a list of the ports that are open and who may use SSH.',
	metrics: 'The Monitoring page: CPU, memory, disk and swap of the server, the busiest services and recent activity.',
	environment: 'The Environment tab of a service: variables one per line, with secret values hidden.',
	deploy: 'A running deploy: the steps done so far, the health check in progress, and the switch still waiting.',
	'new-service': 'The form that makes a service from a Docker image, with choices for Git, Compose, a database or a static site.',
	'new-database': 'The New database form: PostgreSQL, MySQL, Redis, MongoDB or ClickHouse, a project and a name.',
	database: 'The page of a PostgreSQL database: how to connect, and the list of its backups.',
	templates: 'The Templates page: search, categories, and a card with a logo for each app.',
	shield: 'The ShieldDock page: protection of apps, of the panel and of the server, and the server checks with their results.',
	servers: 'The Servers page: this server and a second one, both connected.',
	docker: 'The Docker page: every container on the server, its image, state and whether ServerDock manages it.',
	'phone-projects': 'The page Your projects on a phone.',
	'phone-service': 'A service on a phone: live version, CPU, memory and address.',
};

let manifest: { captured_at: string; shots: Shot[] } | null = null;

export function shot(id: string): Shot & { alt: string; version: string } {
	manifest ??= JSON.parse(readFileSync(resolve(process.cwd(), 'public/screens/manifest.json'), 'utf8')) as { captured_at: string; shots: Shot[] };
	const found = manifest.shots.find((s) => s.id === id);
	if (!found || !ALT[id]) throw new Error(`no screenshot "${id}": run scripts/screens-local.mjs and check src/lib/shots.ts`);
	return { ...found, alt: ALT[id], version: manifest.captured_at.replace(/\D/g, '').slice(0, 12) };
}
