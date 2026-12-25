import type { Page } from '@playwright/test';
import { existsSync, mkdirSync, readdirSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { homedir, hostname, networkInterfaces, tmpdir, userInfo } from 'node:os';
import { basename, dirname, join, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { components } from '../src/lib/api-types';
import { expect, signIn, test } from './fixtures';
import { mockAction, mockDeployGet, seedService } from './seed';
import { PASSWORD, startServer, type Admin, type TestServer } from './server';

// The screenshot capture for the public website (plan 0014, Revision 3). It opens the real ServerDock
// web UI on the real binary, with demo data, and captures six views in dark and light, as WebP files.
// Run only through playwright.screens.config.ts (`npm run screens`); `npm run e2e` never runs it.
//
// Honesty rules, in code:
//  - only the routes in VIEWS can be captured (the allowlist; gate 10 has a second, code-owned one);
//  - mocks change data, never the UI: every answer below satisfies the generated API types;
//  - nothing from the real machine may appear in a capture (leak check, two layers);
//  - output goes to SCREENS_OUT, never into site/public/screens/ (only the CI artifact is committed).

type Schemas = components['schemas'];

/** The demo data. Everything on screen comes from here or from the UI itself. */
const DEMO = {
	project: 'demo',
	registry: 'registry.example.test/demo',
	// the only long hex strings a capture may show
	digests: ['sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef'],
	at: '2026-11-28T10:00:00.000Z'
};
const NOW = new Date(DEMO.at);
const iso = (minutesAgo: number) => new Date(NOW.getTime() - minutesAgo * 60_000).toISOString();

type Viewport = 'desktop' | 'phone';
/** `clipHeight`: CSS px of the main content that are captured on a phone; a desktop view is always the whole 1440 x 900 window, sidebar included (2026-12-12 rebrand). `scrollTo`: a heading to bring to the top first. */
type View = { id: string; route: string; viewport: Viewport; title: string; clipHeight: number; scrollTo?: string };

/** The route allowlist: the only views this spec can capture. The one (auth) route is the sign-in page; setup, two-factor and settings/ are never in it. */
export const VIEWS: View[] = [
	{ id: 'overview', route: '(shell)', viewport: 'desktop', title: 'the overview', clipHeight: 900 },
	{ id: 'deploy-live', route: '(shell)/services/[project]/[name]/deploys/[number]', viewport: 'desktop', title: 'the live deploy page', clipHeight: 900 },
	{ id: 'services', route: '(shell)/services', viewport: 'desktop', title: 'the services list', clipHeight: 900 },
	{ id: 'service-detail', route: '(shell)/services/[project]/[name]/(service)/deploys', viewport: 'desktop', title: 'a service with its deploy history', clipHeight: 900 },
	{ id: 'rollback-dialog', route: '(shell)/services/[project]/[name]/(service)/deploys', viewport: 'desktop', title: 'the roll back confirmation', clipHeight: 900 },
	{ id: 'new-service', route: '(shell)/services/new', viewport: 'desktop', title: 'deploy from an image', clipHeight: 900 },
	{ id: 'docker-containers', route: '(shell)/docker/containers', viewport: 'desktop', title: 'the Docker page, Containers tab', clipHeight: 900 },
	{ id: 'docker-prune', route: '(shell)/docker/containers', viewport: 'desktop', title: 'the stopped-containers clean-up preview', clipHeight: 900 },
	{ id: 'shield-restart', route: '(shell)/shield', viewport: 'desktop', title: 'ShieldDock with Restart needed in the Warning state', clipHeight: 900, scrollTo: 'Host checks' },
	{ id: 'sign-in', route: '(auth)/login', viewport: 'desktop', title: 'the sign-in page with a passkey offered', clipHeight: 900 },
	{ id: 'phone-deploy', route: '(shell)/services/[project]/[name]/deploys/[number]', viewport: 'phone', title: 'the live deploy page on a phone', clipHeight: 560, scrollTo: 'Stages' }
];

const THEMES = ['dark', 'light'] as const;
/** The desktop capture window (2026-12-12 rebrand): the whole app shell at 1440 x 900, shown in a browser frame on the website. */
const DESKTOP = { width: 1440, height: 900 };
// Display widths: desktop figures show at up to 800 CSS px (files at 800 w and 1600 w); phone figures at 300 (300 w, 600 w).
const WIDTHS: Record<Viewport, [number, number]> = { desktop: [800, 1600], phone: [300, 600] };
// Per-file ceilings in bytes (plan section 4): desktop 1x 50 KB, 2x 120 KB; phone 1x 25 KB, 2x 60 KB.
const CAPS: Record<number, number> = { 800: 50_000, 1600: 120_000, 300: 25_000, 600: 60_000 };

// ---- typed demo answers (every one must satisfy the generated API types) -------------------

const service = (name: string, over: Partial<Schemas['ServicesGetOutput']> = {}): Schemas['ServicesGetOutput'] => ({
	service: `${DEMO.project}/${name}`,
	project: DEMO.project,
	environment: 'production',
	environment_of: '',
	name,
	server: 'local',
	image_ref: `${DEMO.registry}/${name}:1.4.0`,
	container_port: 8080,
	public_port: null,
	health: { kind: 'http', path: '/healthz', timeout_s: 60, passes: 3 },
	strategy: 'blue_green',
	drain_s: 10,
	stop_grace_s: 10,
	state: 'running',
	active_deploy: 6,
	last_deploy: { number: 6, kind: 'deploy', status: 'succeeded', created_at: iso(180), finished_at: iso(178), image_ref: `${DEMO.registry}/${name}:1.4.0` },
	routes_stale: false,
	routes_ready: true,
	warnings: [],
	keep_versions: 10,
	created_at: iso(60 * 24 * 30),
	updated_at: iso(178),
	...over
});

const SERVICES = {
	services: [
		service('web', { image_ref: `${DEMO.registry}/web:2.1.0`, last_deploy: { number: 3, kind: 'deploy', status: 'succeeded', created_at: iso(1500), finished_at: iso(1498), image_ref: `${DEMO.registry}/web:2.1.0` }, active_deploy: 3 }),
		service('api', { active_deploy: 6, last_deploy: { number: 7, kind: 'deploy', status: 'running', created_at: iso(3), image_ref: `${DEMO.registry}/api:1.4.0` } }),
		service('worker', {
			image_ref: `${DEMO.registry}/worker:0.9.2`,
			container_port: null,
			health: { kind: 'running', timeout_s: 60, passes: 3 },
			state: 'unknown',
			active_deploy: 2,
			last_deploy: { number: 2, kind: 'deploy', status: 'succeeded', created_at: iso(2900), finished_at: iso(2898), image_ref: `${DEMO.registry}/worker:0.9.2` }
		})
	]
} satisfies Schemas['ServicesListOutput'];

const GIB = 1024 ** 3;
/** The demo host for the usage rings and the header (plan 0017): a name that is not this machine's, and round figures. */
const HOST = {
	hostname: 'demo-server',
	os_name: 'Ubuntu 24.04',
	sampled_at: DEMO.at,
	uptime_seconds: 3 * 86400 + 4 * 3600 + 12 * 60,
	cpu_count: 4,
	cpu_used_pct: 12.3,
	cpu_window_ms: 15000,
	load_avg: [0.24, 0.31, 0.28],
	mem_total_bytes: 4 * GIB,
	mem_available_bytes: Math.round(2.1 * GIB),
	disk_total_bytes: 80 * GIB,
	disk_free_bytes: 47 * GIB,
	swap_total_bytes: GIB,
	swap_free_bytes: Math.round(0.8 * GIB)
} satisfies Schemas['SystemHostOutput'];
/** Busiest services, the databases and the panel certificate (plan 0017): demo figures, never the capture host's. */
const TOP = {
	collected: true,
	items: [
		{ service: `${DEMO.project}/api`, cpu_pct: 1.4, mem_bytes: 412 * 1024 ** 2, mem_limit_bytes: 512 * 1024 ** 2 },
		{ service: `${DEMO.project}/web`, cpu_pct: 0.6, mem_bytes: 96 * 1024 ** 2 },
		{ service: `${DEMO.project}/worker`, cpu_pct: 0.3, mem_bytes: 48 * 1024 ** 2 }
	]
} satisfies Schemas['MetricsTopOutput'];
const DATABASES = { databases: [], engines: [] } satisfies Schemas['DatabasesListOutput'];
const PANEL_CERT = { fingerprint: 'demo', created: '2026-11-01T00:00:00Z', not_after: '2027-02-11T00:00:00Z', renew_soon: false } satisfies Schemas['SystemPanelCertOutput'];
const DOCKER = { available: true, engine: '29.7.2', api: '1.50', ncpu: 4, mem_total_mb: 4096, binds_enabled: false, containers_running: 3, containers_total: 3 } satisfies Schemas['SystemDockerOutput'];
const CHECKS = {
	checks: [
		{ id: 'supervised', title: 'ServerDock restarts by itself', detail: 'It runs under a service manager that starts it again if it stops.', docs: 'https://example.test/docs', state: 'ok' },
		{ id: 'disk-data', title: 'Free disk space', detail: '47 GB free where ServerDock keeps its data.', docs: 'https://example.test/docs', state: 'ok' },
		{ id: 'clock', title: 'Clock', detail: 'The clock matches the time servers.', docs: 'https://example.test/docs', state: 'ok' }
	]
} satisfies Schemas['SystemChecksOutput'];
const EXPOSURE = { checked_at: DEMO.at, containers: [] } satisfies Schemas['SystemExposureOutput'];
const DOMAINS = { domains: [] } satisfies Schemas['DomainsListOutput'];
const ACTIVITY = {
	items: [
		{ kind: 'deploy', at: iso(3), by: 'you', result: 'ok', subject: `${DEMO.project}/api`, number: 7, status: 'running', deploy_kind: 'deploy', active_number: 6 },
		{ kind: 'signed_in', at: iso(25), by: 'you', result: 'ok' },
		{ kind: 'environment_changed', at: iso(95), by: 'you', result: 'ok', subject: `${DEMO.project}/api` },
		{ kind: 'deploy', at: iso(1500), by: 'you', result: 'ok', subject: `${DEMO.project}/web`, number: 3, status: 'succeeded', deploy_kind: 'deploy', active_number: 3 }
	]
} satisfies Schemas['ActivityRecentOutput'];

// The status footer (outside every clip, but still a real read of the capture host).
const INFO = { version: '0.9.0', uptime_seconds: 3 * 86400, cpu_seconds: 412, goroutines: 48, rss_bytes: 38 * 1024 * 1024, audit_head: DEMO.digests[0].slice(7), audit_rows: 214 } satisfies Schemas['SystemInfoOutput'];
// The ShieldDock card: every host check passes, as on a looked-after demo server (never the runner's own state).
const SHIELD = {
	access: { enabled: false, entries: 0, pending: false, unreadable: false },
	alerts: [],
	alerts_delivered: true,
	app_protection: 'not_available',
	checks: [
		{ id: 'ssh-password', title: 'SSH password sign-in', source: 'service', state: 'ok', detail: 'SSH accepts keys only.', docs: 'https://example.test/docs#ssh-password', checked_at: iso(10) },
		{ id: 'updates', title: 'System updates', source: 'service', state: 'ok', detail: 'No pending updates. Automatic security updates are on.', docs: 'https://example.test/docs#updates', checked_at: iso(10) },
		{ id: 'restart-needed', title: 'Restart needed', source: 'service', state: 'ok', detail: 'No restart is needed: no installed package asked for one, and the running kernel is the newest installed.', docs: 'https://example.test/docs#restart-needed', guide: 'https://example.test/guide', checked_at: iso(10) },
		{ id: 'open-ports', title: 'Open ports', source: 'service', state: 'ok', detail: "Only the expected TCP ports listen on public addresses (SSH, 80, 443 and ServerDock's own).", docs: 'https://example.test/docs#open-ports', checked_at: iso(10) },
		{ id: 'firewall', title: 'Firewall', source: 'doctor', state: 'ok', detail: 'ufw is active.', docs: 'https://example.test/docs#firewall', checked_at: iso(10) }
	]
} satisfies Schemas['ShieldStatusOutput'];
// The allowlist is off, as on a new install (documentation addresses only).
const ACCESS = {
	active: [],
	allowed_now: true,
	allowed_pending: false,
	behind_cdn: false,
	hooks_strict: false,
	loopback: false,
	max_entries: 100,
	pending: [],
	reset_command: 'sudo -u serverdock serverdock access reset --data /var/lib/serverdock',
	unreadable: false,
	window_seconds: 600,
	your_address: '203.0.113.7'
} satisfies Schemas['AccessGetOutput'];
// The same card after updates were installed: Restart needed is in the Warning state.
// The Overview's first-run guidance reads the passkey list; the demo already has one (nothing to nag about).
const PASSKEYS = { passkeys: [{ id: 'demo-passkey' }], available: true, panel_domain: 'panel.example.test' };
// ShieldDock's restart row links to Server (Linux) updates; a demo state with nothing pending.
const HOST_UPDATES = {
	state: 'on', hostname: 'demo-server', boot_id: 'demo-boot', uptime_s: 691_200, checked: true, last_check_at: '2026-12-01T09:30:00Z',
	pending: 0, security: 0, docker: false, automatic: 'on', restart_needed: 'on', dpkg_interrupted: false
};
const SHIELD_RESTART = {
	...SHIELD,
	checks: SHIELD.checks.map((c) =>
		c.id === 'restart-needed'
			? { ...c, state: 'warning', detail: 'Updates were installed that need a restart of the server to finish: linux-image-6.8.0-51-generic, libc6, systemd and 2 more. Restart when it suits you: your apps stop, usually for a minute or two, then Docker and ServerDock start them again and ServerDock checks them.' }
			: c
	)
} satisfies Schemas['ShieldStatusOutput'];
// Backups and updates with nothing to say: a passphrase set, a recent archive, no newer release.
const MAINTENANCE = {
	backup: { passphrase_set: true, daily_on: true, local_only: true, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false, newest: iso(300) },
	update: { current: '0.9.0', check_on: true, newer: false, stale_file: false, releases_url: 'https://example.test/releases', self_update: true, checked_at: iso(120) },
	attention: []
} satisfies Schemas['SystemMaintenanceOutput'];
// No panel domain yet: the panel answers on the server's address (none is shown in the captured views).
const PANEL = { applied: true, trusted: false, trusted_for_redirects: false, keep_ip: false, keep_ip_source: 'none', dropped_events: 0 } satisfies Schemas['PanelStatusOutput'];
// The service page's usage chart and image-update line: demo figures, never the capture host's containers.
const METRICS = {
	service: `${DEMO.project}/api`,
	range: '1h',
	step_s: 60,
	collected: true,
	mem_limit_bytes: 512 * 1024 * 1024,
	latest: { t: iso(0), cpu_pct: 3.2, mem_bytes: 96 * 1024 * 1024 },
	points: Array.from({ length: 60 }, (_, i) => ({ t: iso(59 - i), cpu_pct: Math.round((2.5 + 1.5 * Math.sin(i / 6)) * 10) / 10, mem_bytes: Math.round((90 + 6 * Math.sin(i / 9)) * 1024 * 1024) }))
} satisfies Schemas['MetricsServiceOutput'];
const UPDATES = { services: [] } satisfies Schemas['UpdatesListOutput'];
// The Kept versions card (plan 0019): the live image and two older versions of api, demo sizes. The ids are hex but never
// shown as text (only the first 12 characters of one appear in a dialog, which no view opens).
const VERSIONS = {
	service: `${DEMO.project}/api`,
	keep_versions: 10,
	live_image_id: DEMO.digests[0],
	note: 'Sizes include layers shared with other images, so deleting frees at most this much.',
	total_bytes: 3 * 160 * 1024 ** 2,
	versions: [
		{ image_id: DEMO.digests[0], refs: [`${DEMO.registry}/api:1.4.0`], deploys: [6], size: 160 * 1024 ** 2, state: 'live', deletable: false, why_not: 'Live versions and versions a deploy is using are never deleted.', if_deleted: 'pull_again' },
		{ image_id: `sha256:${'a1'.repeat(32)}`, refs: [`${DEMO.registry}/api:1.3.0`], deploys: [5], size: 158 * 1024 ** 2, state: 'kept', deletable: true, if_deleted: 'pull_again', rollback: 'ready' },
		{ image_id: `sha256:${'b2'.repeat(32)}`, refs: [`${DEMO.registry}/api:1.1.0`], deploys: [3, 1], size: 152 * 1024 ** 2, state: 'kept', deletable: true, if_deleted: 'pull_again', rollback: 'ready' }
	]
} satisfies Schemas['ServicesVersionsOutput'];
const ENV = { service: `${DEMO.project}/api`, version: 3, live_version: 3, applied: true, lost: false, vars: [{ name: 'LOG_LEVEL', secret: false, value: 'info' }, { name: 'DATABASE_URL', secret: true }] } satisfies Schemas['ServicesEnvGetOutput'];


// The Docker page (plan 0022): demo containers, none with a real id, name or image.
const hex = (n: number) => n.toString(16).padStart(64, '0');
const sdOwn = { class: 'serverdock', links: [{ project: DEMO.project, service: 'api' }] };
const other = { class: 'foreign' };
const dc = (n: number, name: string, state: string, status: string, image: string, managed: Schemas['DockerInventoryOutput']['containers'][number]['managed'], over: Partial<Schemas['DockerInventoryOutput']['containers'][number]> = {}): Schemas['DockerInventoryOutput']['containers'][number] => ({
	id: hex(n), name, image, state, status, created: iso(60 * 24 * n), ports: [], managed, ...over
});
const DOCKER_INV = {
	sampled_at: iso(0),
	containers: [
		dc(1, `sd-${DEMO.project}-api-d7-a1`, 'running', 'Up 3 days', `${DEMO.registry}/api:1.4.0`, sdOwn),
		dc(2, 'sd-demo-web-d4-a1', 'running', 'Up 2 days', `${DEMO.registry}/web:2.1.0`, { class: 'serverdock', links: [{ project: DEMO.project, service: 'web' }] }),
		dc(3, 'analytics', 'running', 'Up 5 weeks', 'example.test/analytics:v2', other, { ports: [{ ip: '0.0.0.0', public: 8000, private: 8000, type: 'tcp' }], compose_project: 'analytics', compose_service: 'app' }),
		dc(4, 'legacy-proxy', 'restarting', 'Restarting (1) 8 seconds ago', 'proxy:1.25', other, { ports: [{ ip: '0.0.0.0', public: 8080, private: 80, type: 'tcp' }] }),
		dc(5, 'cache-dev', 'exited', 'Exited (0) 3 months ago', 'cache:7.2', other, { compose_project: 'devstack', compose_service: 'cache' }),
		dc(6, 'quirky_hopper', 'created', 'Created 6 weeks ago, never started', 'tools:latest', other),
		dc(7, 'migrate-once', 'dead', 'Dead', 'example.test/migrate:3', other, { compose_project: 'blog', compose_service: 'migrate' })
	],
	images: [],
	volumes: [],
	networks: [],
	containers_info: { total: 7 },
	images_info: { total: 0 },
	volumes_info: { total: 0 },
	networks_info: { total: 0 },
	cleanup: { containers: 3 }
} satisfies Schemas['DockerInventoryOutput'];
const DOCKER_PREVIEW = {
	kind: 'containers',
	sampled_at: iso(0),
	items: [
		{ ref: hex(5), fingerprint: iso(60 * 24 * 90), label: 'cache-dev', detail: 'Exited (0) 3 months ago · Compose: devstack / cache · image cache:7.2', bytes: 186_000_000, preselect: true },
		{ ref: hex(6), fingerprint: iso(60 * 24 * 42), label: 'quirky_hopper', detail: 'Created 6 weeks ago, never started · image tools:latest', bytes: 0, preselect: true },
		{ ref: hex(7), fingerprint: iso(60 * 24 * 30), label: 'migrate-once', detail: 'Dead · Compose: blog / migrate', bytes: 24_000_000, preselect: true }
	],
	total: 3,
	bytes_estimate: 210_000_000,
	bytes_wording: 'about',
	note: "Removing a container keeps its anonymous volumes; they show up as unused volumes afterwards."
} satisfies Schemas['DockerPrunePreviewOutput'];

/** What every view reads through the shell: the status footer. */
async function mockShell(page: Page) {
	await mockAction(page, 'system.info', INFO);
	// Plan 0020: the Overview's Getting started card is hidden unless a view shows it; the service page reads its runtime.
	await mockAction(page, 'overview.setup', { hidden: true, steps: [] } satisfies Schemas['OverviewSetupOutput']);
	await mockAction(page, 'services.runtime', RUNTIME);
	// Plan 0031: the Overview and New service read the servers; only this one exists in the capture.
	await mockAction(page, 'servers.list', { enabled: false, servers: [{ name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 1, services: 1, created_at: iso(0) }] });
}

/** The service page's Running now and Runtime cards: a live container read at the capture clock (plan 0020 D2, D10). */
const RUNTIME = {
	service: `${DEMO.project}/api`,
	sampled_at: iso(0),
	cpu_pct: 1.4,
	mem_bytes: 212 * 1048576,
	mem_limit_bytes: 512 * 1048576,
	containers: [{ name: `sd-${DEMO.project}-api-d6-a1`, role: 'live', state: 'running', started_at: iso(60 * 192), restart_count: 0 }]
} satisfies Schemas['ServicesRuntimeOutput'];

/** The Overview capture shows the checklist two steps in. */
const SETUP = {
	hidden: false,
	steps: [
		{ id: 'first_service', done: true },
		{ id: 'panel_domain', done: false },
		{ id: 's3_target', done: false },
		{ id: 'notification_channel', done: false },
		{ id: 'backup_passphrase', done: true }
	],
	facts: { service: `${DEMO.project}/api`, service_state: 'running' }
} satisfies Schemas['OverviewSetupOutput'];

const deploy = (number: number, over: Partial<Schemas['DeploysListOutput']['deploys'][number]> = {}): Schemas['DeploysListOutput']['deploys'][number] => ({
	number,
	kind: 'deploy',
	status: 'succeeded',
	stage: 'done',
	image_ref: `${DEMO.registry}/api:1.${number}.0`,
	strategy: 'blue_green',
	active: false,
	was_live: false,
	image_removed: false,
	log_kept: false,
	triggered_by: 'user',
	created_at: iso(60 * (30 - number * 4)),
	finished_at: iso(60 * (30 - number * 4) - 2),
	...over
});

/** A service whose history includes a rollback: #1 and #5 were live and can be rolled back to; #3 is a rollback to #1; #6 is live. */
const HISTORY = {
	service: `${DEMO.project}/api`,
	deploys: [
		deploy(6, { active: true, was_live: true, image_ref: `${DEMO.registry}/api:1.4.0`, log_kept: true }),
		deploy(5, { was_live: true, image_ref: `${DEMO.registry}/api:1.3.0` }),
		deploy(4, { status: 'failed', stage: 'health', reason_code: 'health_timeout', reason: 'the new version did not become healthy within 60 s', app_safe: 'yes', image_ref: `${DEMO.registry}/api:1.3.1`, log_kept: true }),
		deploy(3, { kind: 'rollback', was_live: true, image_ref: `${DEMO.registry}/api:1.1.0`, triggered_by: 'user' }),
		deploy(2, { was_live: true, image_ref: `${DEMO.registry}/api:1.2.0` }),
		deploy(1, { was_live: true, image_ref: `${DEMO.registry}/api:1.1.0` })
	]
} satisfies Schemas['DeploysListOutput'];

/** Deploy #7 of api: Pull the image, Checks and Start the new version done, Health check running. Typed in full: no untyped helper. */
const LIVE_DEPLOY = {
	service: `${DEMO.project}/api`,
	cancellable: true,
	deploy: {
		number: 7,
		kind: 'deploy',
		status: 'running',
		stage: 'health',
		image_ref: `${DEMO.registry}/api:1.4.0`,
		strategy: 'blue_green',
		active: false,
		was_live: false,
		image_removed: false,
		log_kept: false,
		triggered_by: 'user',
		created_at: iso(3),
		started_at: iso(3)
	},
	stages: ['pull', 'check', 'start', 'health', 'switch', 'commit', 'drain', 'stop_old'].map((stage, i): Schemas['DeploysGetOutput']['stages'][number] => ({
		stage,
		state: i < 3 ? 'ok' : i === 3 ? 'running' : 'pending',
		...(i < 4 ? { started_at: iso(3) } : {}),
		...(i < 3 ? { finished_at: iso(2) } : {})
	}))
} satisfies Schemas['DeploysGetOutput'];

// ---- the values the types cannot check -------------------------------------------------------------
// The generated API types say `string` for these. The lists are copied from the product (internal/deploy/stages.go,
// internal/deploy/rundeploy.go, the OpenAPI descriptions of services.get and deploys.get), and every answer above is
// checked against them when the capture runs, so a mock cannot show a state the product never produces.
export const ENUMS = {
	stage: ['pull', 'check', 'maintenance', 'stop_old_first', 'start', 'health', 'switch', 'commit', 'drain', 'stop_old', 'done'],
	stageState: ['pending', 'running', 'ok', 'failed', 'skipped'],
	deployStatus: ['queued', 'running', 'succeeded', 'failed', 'cancelled', 'superseded'],
	deployKind: ['deploy', 'redeploy', 'rollback'],
	strategy: ['blue_green', 'stop_first'],
	appSafe: ['yes', 'no', 'unknown'],
	triggeredBy: ['user', 'token', 'mcp', 'webhook', 'system'],
	serviceState: ['not_deployed', 'running', 'restarting', 'exited', 'missing', 'unknown'],
	healthKind: ['tcp', 'http', 'running']
};
type DeployLike = { status: string; kind: string; stage?: string; strategy?: string; app_safe?: string; triggered_by?: string };

/** The enum values of one answer that do not exist in the product (empty when all are real). */
export function badValues(a: { service?: string; deploy?: DeployLike; deploys?: DeployLike[]; stages?: { stage: string; state: string }[]; services?: { state: string; strategy: string; health: { kind: string }; last_deploy?: DeployLike | null }[]; state?: string; strategy?: string; health?: { kind: string }; last_deploy?: DeployLike | null }): string[] {
	const bad: string[] = [];
	const one = (what: string, value: string | undefined, allowed: string[]) => {
		if (value !== undefined && !allowed.includes(value)) bad.push(`${what}: "${value}"`);
	};
	const deploy = (d: DeployLike | null | undefined, at: string) => {
		if (!d) return;
		one(`${at} status`, d.status, ENUMS.deployStatus);
		one(`${at} kind`, d.kind, ENUMS.deployKind);
		one(`${at} stage`, d.stage, ENUMS.stage);
		one(`${at} strategy`, d.strategy, ENUMS.strategy);
		one(`${at} app_safe`, d.app_safe, ENUMS.appSafe);
		one(`${at} triggered_by`, d.triggered_by, ENUMS.triggeredBy);
	};
	const svc = (s: { state?: string; strategy?: string; health?: { kind: string }; last_deploy?: DeployLike | null }, at: string) => {
		one(`${at} state`, s.state, ENUMS.serviceState);
		one(`${at} strategy`, s.strategy, ENUMS.strategy);
		one(`${at} health kind`, s.health?.kind, ENUMS.healthKind);
		deploy(s.last_deploy, `${at} last_deploy`);
	};
	svc(a, 'service');
	for (const s of a.services ?? []) svc(s, `service ${(s as { name?: string }).name ?? ''}`);
	deploy(a.deploy, 'deploy');
	for (const d of a.deploys ?? []) deploy(d, `deploy #${(d as { number?: number }).number ?? ''}`);
	for (const st of a.stages ?? []) {
		one('stage name', st.stage, ENUMS.stage);
		one('stage state', st.state, ENUMS.stageState);
	}
	return bad;
}

// ---- leak check ---------------------------------------------------------------------------

type Secrets = { exact: string[] };

function exactSecrets(token: string, admin: Admin, server: TestServer, extra: string[]): Secrets {
	const addresses: string[] = (Object.values(networkInterfaces()) as ({ internal: boolean; address: string }[] | undefined)[])
		.flatMap((list) => list ?? [])
		.filter((i) => !i.internal)
		.map((i) => i.address);
	const raw = [token, admin.secret, ...admin.recoveryCodes, PASSWORD, server.dataDir, tmpdir(), hostname(), userInfo().username, ...addresses, ...extra];
	// very short values would match anything; the long, specific ones are what matters
	return { exact: [...new Set(raw.filter((v) => typeof v === 'string' && v.length >= 4))] };
}

const PATTERNS: [string, RegExp][] = [
	['an API token (sd_...)', /\bsd_[A-Za-z0-9_-]{8,}/],
	['127.0.0.1', /127\.0\.0\.1/],
	['localhost', /localhost/i],
	['an email address', /[^\s@]+@[^\s@]+\.[A-Za-z]{2,}/],
	['a host name outside example.test', /\b(?:[a-z0-9-]+\.)+[a-z]{2,}\b/i]
];
const LONG_SECRETISH = /[A-Za-z0-9+/_=-]{32,}/g;

/** Returns what leaks in `text` (empty when clean). Pure, so it is testable on a planted value. */
export function findLeaks(text: string, secrets: Secrets, allowDigests: string[] = DEMO.digests): string[] {
	const hits: string[] = [];
	for (const s of secrets.exact) if (text.includes(s)) hits.push(`runtime value (${s.length} characters)`);
	let scrubbed = text;
	for (const d of allowDigests) scrubbed = scrubbed.split(d).join('');
	for (const [name, re] of PATTERNS) {
		for (const m of scrubbed.matchAll(new RegExp(re.source, re.flags.includes('g') ? re.flags : re.flags + 'g'))) {
			// a host name is fine when it is under example.test (or one of our own demo names without a dot)
			if (name.startsWith('a host name') && /\.test$/i.test(m[0])) continue;
			// example.com, .org and .net are reserved for documentation (RFC 2606): the form's own help text says "shop.example.com"
			if (name.startsWith('a host name') && /(^|\.)example\.(com|org|net)$/i.test(m[0])) continue;
			if (name.startsWith('a host name') && !/[a-z]{2,}$/i.test(m[0])) continue;
			hits.push(name);
			break;
		}
	}
	if (LONG_SECRETISH.test(scrubbed)) hits.push('a long secret-looking string');
	LONG_SECRETISH.lastIndex = 0;
	return hits;
}

const FORBIDDEN_ELEMENTS = 'canvas, [data-testid*="recovery" i], [data-testid*="totp" i], [data-testid*="qr" i], [aria-label*="QR" i], img[src^="data:"]';

/**
 * Scans what the capture will show: the text of every text node, and the value, placeholder and title
 * of every form control, whose box intersects the clip. (Text below the clip is not in the image.)
 */
async function assertNoLeaks(page: Page, secrets: Secrets, what: string, clip: { x: number; y: number; width: number; height: number }) {
	const texts = await page.evaluate((c) => {
		const hit = (r: DOMRect) => r.width > 0 && r.height > 0 && r.right > c.x && r.left < c.x + c.width && r.bottom > c.y && r.top < c.y + c.height;
		const out: string[] = [];
		const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
		for (let n = walker.nextNode(); n; n = walker.nextNode()) {
			const t = n.textContent ?? '';
			if (t.trim() === '') continue;
			const range = document.createRange();
			range.selectNodeContents(n);
			if (hit(range.getBoundingClientRect())) out.push(t);
		}
		for (const f of document.querySelectorAll<HTMLInputElement>('input, textarea, select')) {
			if (hit(f.getBoundingClientRect())) out.push(f.value ?? '', f.getAttribute('placeholder') ?? '', f.getAttribute('title') ?? '', f.getAttribute('aria-label') ?? '');
		}
		return out;
	}, clip);
	const found = findLeaks(texts.join('\n'), secrets);
	// SCREENS_DEBUG prints the scanned page text on a hit. Local use only: never set it in CI (the text may hold a runtime value).
	if (found.length && process.env.SCREENS_DEBUG) console.log(JSON.stringify(texts));
	expect(found, `the capture of ${what} would show: ${found.join(', ')}`).toEqual([]);
	expect(await page.locator(FORBIDDEN_ELEMENTS).count(), `${what} has a TOTP, QR or recovery-code element`).toBe(0);
}

// ---- encoding (no dependency: the libwebp encoder inside Chromium, through a canvas) --------

/** Chunks a committed screenshot may contain (gate 10 checks the same list). ICCP, EXIF and XMP are dropped. */
const KEEP_CHUNKS = ['VP8 ', 'VP8L', 'VP8X', 'ALPH'];

/**
 * Chromium's canvas encoder adds an sRGB ICCP chunk. Metadata has no place in a public file, and sRGB is the
 * default anyway, so the RIFF container is rewritten without ICCP, EXIF and XMP (and the VP8X flags for them cleared).
 */
export function stripWebpMetadata(buf: Buffer): Buffer {
	if (buf.toString('latin1', 0, 4) !== 'RIFF' || buf.toString('latin1', 8, 12) !== 'WEBP') throw new Error('not a WebP file');
	const kept: Buffer[] = [];
	for (let at = 12; at < buf.length; ) {
		const id = buf.toString('latin1', at, at + 4);
		const size = buf.readUInt32LE(at + 4);
		const end = at + 8 + size + (size % 2);
		if (KEEP_CHUNKS.includes(id)) {
			const chunk = Buffer.from(buf.subarray(at, end));
			if (id === 'VP8X') chunk[8] &= ~(0x20 | 0x08 | 0x04); // ICC, EXIF, XMP flags
			kept.push(chunk);
		}
		at = end;
	}
	const body = Buffer.concat([Buffer.from('WEBP', 'latin1'), ...kept]);
	const head = Buffer.alloc(8);
	head.write('RIFF', 0, 'latin1');
	head.writeUInt32LE(body.length, 4);
	return Buffer.concat([head, body]);
}

type Encoded = { width: number; height: number; bytes: number; quality: number; data: Buffer };

async function encodeAll(page: Page, png: Buffer, clip: { width: number; height: number }, widths: number[]): Promise<Encoded[]> {
	// a blank page of our own: nothing from the app can touch the canvas
	const blank = await page.context().newPage();
	try {
		await blank.goto('about:blank');
		const out: Encoded[] = [];
		for (const w of widths) {
			const h = Math.round((clip.height * w) / clip.width);
			let done: Encoded | undefined;
			for (let q = 0.8; q >= 0.4 && !done; q = Math.round((q - 0.05) * 100) / 100) {
				const b64 = await blank.evaluate(
					async ({ b64png, w, h, q }) => {
						const bin = Uint8Array.from(atob(b64png), (c) => c.charCodeAt(0));
						const bmp = await createImageBitmap(new Blob([bin], { type: 'image/png' }));
						const c = document.createElement('canvas');
						c.width = w;
						c.height = h;
						const ctx = c.getContext('2d')!;
						ctx.imageSmoothingEnabled = true;
						ctx.imageSmoothingQuality = 'high';
						ctx.drawImage(bmp, 0, 0, w, h);
						const blob: Blob = await new Promise((res, rej) => c.toBlob((x) => (x ? res(x) : rej(new Error('toBlob gave nothing'))), 'image/webp', q));
						const bytes = new Uint8Array(await blob.arrayBuffer());
						let s = '';
						for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000));
						return btoa(s);
					},
					{ b64png: png.toString('base64'), w, h, q }
				);
				const data = stripWebpMetadata(Buffer.from(b64, 'base64'));
				if (data.length <= CAPS[w]) done = { width: w, height: h, bytes: data.length, quality: q, data };
			}
			if (!done) throw new Error(`no WebP quality of at least 0.4 fits ${CAPS[w]} bytes at ${w} px: raise the cap with a written reason instead of making the text unreadable`);
			out.push(done);
		}
		return out;
	} finally {
		await blank.close();
	}
}

// ---- output -----------------------------------------------------------------------------------

/** The marker the capture writes into its own output directory: only a directory with it is emptied completely. */
const MARKER = '.serverdock-screens';
/** The committed screenshots, anchored to this file's location (not to the working directory). */
const COMMITTED = fileURLToPath(new URL('../../site/public/screens', import.meta.url));
const REPO_ROOT = fileURLToPath(new URL('../..', import.meta.url));

/** realpath of a path that may not exist yet: the realpath of its nearest existing ancestor plus the rest. */
function realish(p: string): string {
	const abs = resolve(p);
	if (existsSync(abs)) return realpathSync(abs);
	const parent = dirname(abs);
	return parent === abs ? abs : join(realish(parent), basename(abs));
}
const inside = (child: string, parent: string) => child === parent || child.startsWith(parent + sep);

/**
 * Checks SCREENS_OUT and returns it. It must not be `/`, the home directory, the repository root or any ancestor of
 * the working directory, nor site/public/screens (compared by realpath, anchored to this file).
 */
export function outDir(dir = process.env.SCREENS_OUT, cwd = process.cwd(), home = homedir()): string {
	if (!dir) throw new Error('SCREENS_OUT must name a scratch directory (never site/public/screens: only the CI artifact is committed)');
	const abs = realish(dir);
	if (inside(abs, realish(COMMITTED))) throw new Error('SCREENS_OUT must not be site/public/screens');
	if (abs === resolve('/') || abs === realish(home) || abs === realish(REPO_ROOT) || inside(realish(cwd), abs)) {
		throw new Error(`SCREENS_OUT must not be ${abs}: it is the filesystem root, the home directory, the repository or a parent of the working directory`);
	}
	return abs;
}

/**
 * Prepares the output directory. A new or empty directory is used as is; a directory with the marker the capture
 * wrote is emptied; any other directory may only hold *.webp files and entries.json (they are removed), else it throws.
 */
export function prepareOut(abs: string) {
	if (existsSync(abs)) {
		const names: string[] = readdirSync(abs);
		if (names.includes(MARKER)) {
			for (const n of names) rmSync(join(abs, n), { recursive: true, force: true });
		} else if (names.length > 0) {
			const foreign = names.filter((n) => !n.endsWith('.webp') && n !== 'entries.json');
			if (foreign.length > 0) throw new Error(`${abs} is not empty and was not made by the capture (it holds ${foreign.slice(0, 3).join(', ')}): use a new directory`);
			for (const n of names) rmSync(join(abs, n), { force: true });
		}
	}
	mkdirSync(abs, { recursive: true });
	writeFileSync(join(abs, MARKER), 'made by web/e2e/screens.capture.ts\n');
}

type Entry = {
	id: string;
	route: string;
	viewport: Viewport;
	theme: (typeof THEMES)[number];
	files: { name: string; width: number; height: number; bytes: number }[];
};
const entries: Entry[] = [];
let out = '';

test.beforeAll(() => {
	out = outDir();
	prepareOut(out);
});

test.afterAll(() => {
	writeFileSync(`${out}/entries.json`, JSON.stringify({ entries }, null, '\t') + '\n');
});

// ---- the six views ------------------------------------------------------------------------------

test.use({ storageState: { cookies: [], origins: [] }, reducedMotion: 'reduce', colorScheme: 'dark' });

// ---- unmocked actions ------------------------------------------------------------------------------
// The capture server runs on the CI runner, so any action that reads the host (system.*, shield.*, metrics,
// updates, the panel's addresses...) would show the runner's real state. Every action a view calls must be
// mocked, except these, which only read the capture's own fresh database (the demo rows seedService wrote).
export const REAL_ACTIONS_ALLOWED = ['services.get', 'deploys.list', 'deploys.get', 'deploys.log', 'projects.list'];

/**
 * Registered before the view's mocks (Playwright tries the newest route first, so the mocks win): an action that
 * reaches it was not mocked. An allowed one goes to the server; any other is answered with an error, so nothing
 * real is drawn, and recorded, so the capture fails and names it.
 */
type Guard = { armed: boolean; unmocked: string[] };
const guards = new WeakMap<Page, Guard>();

async function guardActions(page: Page) {
	const g: Guard = { armed: false, unmocked: [] };
	guards.set(page, g);
	await page.route('**/api/v1/actions/**', (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop() ?? '';
		// armed by open() once signed in: the first run and the sign-in pages are never captured
		if (!g.armed || REAL_ACTIONS_ALLOWED.includes(name)) return route.continue();
		if (!g.unmocked.includes(name)) g.unmocked.push(name);
		return route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'not mocked in the capture' } }) });
	});
}

/** Fails when the view called an action that is neither mocked nor in REAL_ACTIONS_ALLOWED. */
function assertAllMocked(page: Page, what: string) {
	const g = guards.get(page);
	expect(g?.armed, `${what}: the capture runs without guardActions`).toBe(true);
	expect(g!.unmocked, `${what} called actions that are not mocked (they would show the capture host's real state)`).toEqual([]);
}


/** Starts a server with the first run done, signs the page in, fixes the clock. Returns the leak-check secrets. */
async function open(page: Page, server: TestServer): Promise<Secrets> {
	const token = server.token(); // read before the first run consumes it
	const admin = await server.firstRun();
	await page.clock.install({ time: new Date(NOW.getTime() - 60_000) }); // it runs until the pause, however slow the machine is
	await page.clock.pauseAt(new Date(NOW.getTime() + 1));
	await signIn(page, server, admin);
	const session = await page.request.get(`${server.baseURL}/api/v1/auth/session`);
	const { csrf } = (await session.json()) as { csrf: string };
	const cookies = (await page.context().cookies()).map((c) => c.value);
	const g = guards.get(page);
	if (g) g.armed = true;
	return exactSecrets(token, admin, server, [csrf, ...cookies]);
}

async function capture(page: Page, server: TestServer, secrets: Secrets, view: View, prepare?: () => Promise<void>) {
	expect(VIEWS.map((v) => v.id), 'the view is in the allowlist').toContain(view.id);
	for (const answer of [SERVICES, HISTORY, LIVE_DEPLOY, service('api')]) expect(badValues(answer), 'a mocked answer has a value the product never produces').toEqual([]);
	const main = page.locator('main');
	await expect(main).toBeVisible();
	if (prepare) await prepare();
	// no focus ring from the last field we filled; the dialog keeps its own focus
	if ((await page.getByRole('dialog').count()) === 0) await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
	await page.evaluate(() => window.scrollTo(0, 0));
	if (view.scrollTo) {
		await page.getByRole('heading', { name: view.scrollTo, exact: true }).first().evaluate((h) => h.scrollIntoView({ block: 'start' }));
		// leave room for the phone's top bar, which stays on screen while scrolling
		await page.evaluate(() => window.scrollBy(0, -(16 + (document.querySelector('header.bar')?.getBoundingClientRect().height ?? 0))));
	}
	await page.waitForTimeout(300);
	// the clip is inside <main>: the status footer (the capture server's real RAM, CPU and version) is never in it
	const box = (await main.boundingBox())!;
	const top = Math.max(Math.round(box.y), 0);
	// Desktop views are the whole window: the sidebar (with its mocked status block) and the page. The leak check below scans all of it.
	const clip = view.viewport === 'desktop' ? { x: 0, y: 0, width: DESKTOP.width, height: DESKTOP.height } : { x: Math.round(box.x), y: top, width: Math.round(box.width), height: view.clipHeight };
	if (view.viewport === 'phone') expect(clip.y + clip.height, `${view.id}: the main content ends above the clip`).toBeLessThanOrEqual(Math.round(box.y + box.height));
	for (const theme of THEMES) {
		await page.emulateMedia({ colorScheme: theme, reducedMotion: 'reduce' });
		await page.waitForTimeout(150);
		assertAllMocked(page, `${view.id} (${theme})`);
		await assertNoLeaks(page, secrets, `${view.id} (${theme})`, clip);
		const png = await page.screenshot({ clip, animations: 'disabled', caret: 'hide', type: 'png' });
		const encoded = await encodeAll(page, png, clip, WIDTHS[view.viewport]);
		const files = encoded.map((e) => {
			const name = `${view.id}-${theme}-${e.width}.webp`;
			writeFileSync(`${out}/${name}`, e.data);
			return { name, width: e.width, height: e.height, bytes: e.bytes };
		});
		entries.push({ id: view.id, route: view.route, viewport: view.viewport, theme, files });
	}
	void server;
}

const byId = (id: string) => VIEWS.find((v) => v.id === id)!;

test.describe('desktop views', () => {
	test.use({ viewport: DESKTOP, deviceScaleFactor: 2 });

	test('overview', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'services.list', SERVICES);
			await mockAction(page, 'system.host', HOST);
			await mockAction(page, 'system.docker', DOCKER);
			await mockAction(page, 'system.checks', CHECKS);
			await mockAction(page, 'system.exposure', EXPOSURE);
			await mockAction(page, 'domains.list', DOMAINS);
			await mockAction(page, 'activity.recent', ACTIVITY);
			await mockAction(page, 'shield.status', SHIELD);
			await mockAction(page, 'system.maintenance', MAINTENANCE);
			await mockAction(page, 'panel.status', PANEL);
			await mockAction(page, 'metrics.top', TOP);
			await mockAction(page, 'databases.list', DATABASES);
			await mockAction(page, 'system.panel_cert', PANEL_CERT);
			await mockAction(page, 'overview.setup', SETUP);
			await mockAction(page, 'changes.list', { pending: 0, requests: [] });
			await mockAction(page, 'auth.passkeys_list', PASSKEYS);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/`);
			await expect(page.getByRole('heading', { name: 'Server usage', level: 2 })).toBeAttached();
			await expect(page.getByTestId('busiest-card')).toBeVisible();
			await expect(page.getByText('demo-server')).toBeVisible();
			await capture(page, server, secrets, byId('overview'));
		} finally {
			await server.stop();
		}
	});

	test('shield-restart', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'services.list', SERVICES);
			await mockAction(page, 'system.docker', DOCKER);
			await mockAction(page, 'system.checks', CHECKS);
			await mockAction(page, 'system.exposure', EXPOSURE);
			await mockAction(page, 'shield.status', SHIELD_RESTART);
			await mockAction(page, 'access.get', ACCESS);
			await mockAction(page, 'host.updates_status', HOST_UPDATES);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/shield`);
			const row = page.locator('li[data-shield-check="restart-needed"]');
			await expect(row).toHaveAttribute('data-state', 'warning');
			await expect(row.locator('.st')).toHaveText('Warning');
			await capture(page, server, secrets, byId('shield-restart'));
		} finally {
			await server.stop();
		}
	});

	test('docker-containers', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'docker.inventory', DOCKER_INV);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/docker/containers`);
			await expect(page.getByRole('heading', { name: 'Docker', level: 1 })).toBeVisible();
			await expect(page.locator('tr[data-row]').first()).toBeVisible();
			await capture(page, server, secrets, byId('docker-containers'));
		} finally {
			await server.stop();
		}
	});

	test('docker-prune', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'docker.inventory', DOCKER_INV);
			await mockAction(page, 'docker.prune_preview', DOCKER_PREVIEW);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/docker/containers`);
			await page.getByRole('button', { name: /Review stopped containers/ }).click();
			const dialog = page.getByRole('dialog', { name: 'Remove stopped containers' });
			await expect(dialog.getByLabel(/cache-dev/)).toBeChecked();
			await dialog.getByLabel('Type prune 3 containers to confirm').fill('prune 3 containers');
			await capture(page, server, secrets, byId('docker-prune'));
		} finally {
			await server.stop();
		}
	});

	// The sign-in page (plan 0025 B1, Q1). Nobody is signed in and no action is called; the passkey button appears because
	// setup/status is answered with passkey_sign_in true (the real server says so on the panel domain only). The footer prints the
	// address the page was reached on, which here is the capture host's loopback address, so that one text is replaced by the demo
	// name before the leak check and the screenshot (it is the only change; no fingerprint is ever on the page).
	test('sign-in', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await page.route('**/api/v1/setup/status', (route) =>
				route.fulfill({ contentType: 'application/json', body: JSON.stringify({ setup_required: false, server_time: DEMO.at, passkey_sign_in: true }) })
			);
			const token = server.token();
			const admin = await server.firstRun();
			const secrets = exactSecrets(token, admin, server, []);
			guards.get(page)!.armed = true;
			await page.goto(`${server.baseURL}/login`);
			await expect(page.getByRole('heading', { name: 'Sign in', level: 1 })).toBeVisible();
			await expect(page.getByRole('button', { name: 'Sign in with a passkey' })).toBeVisible();
			await capture(page, server, secrets, byId('sign-in'), async () => {
				await page.getByTestId('auth-host').evaluate((el) => (el.textContent = 'panel.example.test'));
			});
		} finally {
			await server.stop();
		}
	});

	test('deploy-live', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			seedService(server, { project: DEMO.project, name: 'api', image: `${DEMO.registry}/api:1.4.0`, containerPort: 8080, deploys: [{ number: 6, live: true }, { number: 7, status: 'queued' }] });
			await mockDeployGet(page, () => LIVE_DEPLOY);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/services/${DEMO.project}/api/deploys/7`);
			await expect(page.getByTestId('stage-health')).toHaveAttribute('data-state', 'running');
			await capture(page, server, secrets, byId('deploy-live'));
		} finally {
			await server.stop();
		}
	});

	test('services', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'services.list', SERVICES);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/services`);
			await expect(page.locator('[data-row]:visible')).toHaveCount(3);
			await capture(page, server, secrets, byId('services'));
		} finally {
			await server.stop();
		}
	});

	test('service-detail', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'services.list', SERVICES); // where a version can be promoted to
			await mockAction(page, 'services.get', service('api'));
			await mockAction(page, 'deploys.list', HISTORY);
			await mockAction(page, 'metrics.service', METRICS);
			await mockAction(page, 'updates.list', UPDATES);
			await mockAction(page, 'services.versions', VERSIONS);
			await mockAction(page, 'services.env_get', ENV);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/services/${DEMO.project}/api/deploys`);
			await expect(page.locator('[data-row="5"]:visible')).toBeVisible();
			await capture(page, server, secrets, byId('service-detail'));
		} finally {
			await server.stop();
		}
	});

	test('rollback-dialog', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'services.list', SERVICES); // where a version can be promoted to
			await mockAction(page, 'services.get', service('api'));
			await mockAction(page, 'deploys.list', HISTORY);
			await mockAction(page, 'metrics.service', METRICS);
			await mockAction(page, 'updates.list', UPDATES);
			await mockAction(page, 'services.versions', VERSIONS);
			await mockAction(page, 'services.env_get', ENV);
			await mockAction(page, 'services.files_get', { service: `${DEMO.project}/api`, version: 0, applied: true, lost: false, files: [] });
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/services/${DEMO.project}/api/deploys`);
			await page.locator('[data-row="5"]:visible').getByRole('button', { name: 'Roll back to #5' }).click();
			const dialog = page.getByRole('dialog');
			await expect(dialog.getByRole('button', { name: 'Roll back to #5' })).toBeVisible();
			await capture(page, server, secrets, byId('rollback-dialog'));
		} finally {
			await server.stop();
		}
	});

	test('new-service', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			await mockAction(page, 'services.list', { services: [] }); // the form reads where each project runs (plan 0031)
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/services/new`);
			await expect(page.getByRole('heading', { name: 'Deploy a Docker image', level: 1 })).toBeVisible();
			await page.getByLabel('Project').fill(DEMO.project);
			await page.getByLabel('Name', { exact: true }).fill('web');
			await page.getByLabel('Image', { exact: true }).fill(`${DEMO.registry}/web:2.1.0`);
			await page.getByLabel('Port your app listens on (optional)').fill('8080');
			// The form prints the address the panel was opened on (the capture server's 127.0.0.1) in the shared-address note under the
			// public port. The whole window is captured now, so that note is in the picture: show a demo host name there, as a mocked
			// answer shows a demo value. Nothing but that text changes, and the check fails if the note is not there.
			await capture(page, server, secrets, byId('new-service'), async () => {
				const replaced = await page.evaluate(() => {
					let n = 0;
					const walker = document.createTreeWalker(document.querySelector('main')!, NodeFilter.SHOW_TEXT);
					for (let t = walker.nextNode(); t; t = walker.nextNode()) {
						if (t.textContent?.includes(location.hostname)) {
							t.textContent = t.textContent.split(location.hostname).join('panel.example.test');
							n++;
						}
					}
					return n;
				});
				expect(replaced, 'only the Advanced part, closed here, names the address the panel was opened on').toBe(0);
			});
		} finally {
			await server.stop();
		}
	});
});

test.describe('phone views', () => {
	test.use({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true });

	test('phone-deploy', async ({ page }) => {
		const server = await startServer();
		try {
			await guardActions(page);
			await mockShell(page);
			seedService(server, { project: DEMO.project, name: 'api', image: `${DEMO.registry}/api:1.4.0`, containerPort: 8080, deploys: [{ number: 6, live: true }, { number: 7, status: 'queued' }] });
			await mockDeployGet(page, () => LIVE_DEPLOY);
			const secrets = await open(page, server);
			await page.goto(`${server.baseURL}/services/${DEMO.project}/api/deploys/7`);
			await expect(page.getByTestId('stage-health')).toHaveAttribute('data-state', 'running');
			await capture(page, server, secrets, byId('phone-deploy'));
		} finally {
			await server.stop();
		}
	});
});

// ---- the capture's own assertions ------------------------------------------------------------------

test.describe('leak check', () => {
	const secrets: Secrets = { exact: ['planted-runtime-value-123'] };
	test('finds a planted runtime value, a token, an address, a host and an email', () => {
		expect(findLeaks('a planted-runtime-value-123 here', secrets)).not.toEqual([]);
		expect(findLeaks('sd_AbCdEfGhIjKlMnOpQr', secrets)).not.toEqual([]);
		expect(findLeaks('http://127.0.0.1:8080', secrets)).not.toEqual([]);
		expect(findLeaks('open box.internal-corp.com', secrets)).not.toEqual([]);
		expect(findLeaks('mail me@corp.io', secrets)).not.toEqual([]);
		expect(findLeaks('0123456789abcdef0123456789abcdef0123456789abcdefXYZ', secrets)).not.toEqual([]);
	});
	test('passes demo data and the allowlisted digest', () => {
		expect(findLeaks('registry.example.test/demo/api:1.4.0 on api.example.test, deploy #7', secrets)).toEqual([]);
		expect(findLeaks(`digest ${DEMO.digests[0]}`, secrets)).toEqual([]);
	});
	test('a page with a planted runtime value or a planted form value fails the check', async ({ page }) => {
		const box = { x: 0, y: 0, width: 800, height: 400 };
		await page.setContent('<main><p>a planted-runtime-value-123 here</p></main>');
		await expect(assertNoLeaks(page, secrets, 'planted text', box)).rejects.toThrow(/would show/);
		await page.setContent('<main><label>Name <input value="planted-runtime-value-123"></label></main>');
		await expect(assertNoLeaks(page, secrets, 'planted value', box)).rejects.toThrow(/would show/);
		await page.setContent('<main><p>registry.example.test/demo/web:2.1.0</p></main>');
		await assertNoLeaks(page, secrets, 'clean page', box);
		await page.setContent('<main><p style="margin-top:900px">planted-runtime-value-123</p></main>');
		await assertNoLeaks(page, secrets, 'text below the clip is not in the image', box);
	});
	test('an action the view calls without a mock fails the capture and is answered with an error, not real data', async ({ page, allow5xx }) => {
		allow5xx();
		await guardActions(page);
		await mockAction(page, 'system.info', INFO);
		guards.get(page)!.armed = true;
		await page.route('**/planted', (route) => route.fulfill({ contentType: 'text/html', body: '<main></main>' }));
		await page.goto('https://capture.example.test/planted');
		const status = (name: string) => page.evaluate((n) => fetch(`/api/v1/actions/${n}`, { method: 'POST' }).then((r) => r.status), name);
		expect(await status('system.info')).toBe(200); // mocked
		expect(await status('shield.status')).toBe(503); // not mocked: never reaches a server
		expect(() => assertAllMocked(page, 'planted')).toThrow(/not mocked/);
		expect(guards.get(page)!.unmocked).toEqual(['shield.status']);
	});
	test('stripWebpMetadata drops ICCP, EXIF and XMP and keeps the image chunks', () => {
		const chunk = (id: string, body: number[]) => Buffer.concat([Buffer.from(id, 'latin1'), Buffer.from(new Uint32Array([body.length]).buffer), Buffer.from(body), Buffer.from(body.length % 2 ? [0] : [])]);
		const vp8x = chunk('VP8X', [0x2c, 0, 0, 0, 1, 0, 0, 1, 0, 0]); // ICC + EXIF + XMP flags (0x20 | 0x08 | 0x04) and the alpha flag 0x10
		const body = Buffer.concat([Buffer.from('WEBP', 'latin1'), vp8x, chunk('ICCP', [1, 2, 3]), chunk('VP8L', [47, 0, 0, 0, 0]), chunk('EXIF', [9, 9]), chunk('XMP ', [8])]);
		const riff = Buffer.concat([Buffer.from('RIFF', 'latin1'), Buffer.from(new Uint32Array([body.length]).buffer), body]);
		const out = stripWebpMetadata(riff);
		const ids: string[] = [];
		for (let at = 12; at < out.length; ) {
			ids.push(out.toString('latin1', at, at + 4));
			const size = out.readUInt32LE(at + 4);
			at += 8 + size + (size % 2);
		}
		expect(ids).toEqual(['VP8X', 'VP8L']);
		expect(out.readUInt32LE(4) + 8).toBe(out.length);
		expect(out[20] & (0x20 | 0x08 | 0x04)).toBe(0);
	});
	test('badValues accepts the demo answers and rejects a state, stage or status the product does not have', () => {
		for (const answer of [SERVICES, HISTORY, LIVE_DEPLOY, service('api')]) expect(badValues(answer)).toEqual([]);
		expect(badValues({ ...service('api'), state: 'runing' })).toHaveLength(1);
		expect(badValues({ ...LIVE_DEPLOY, stages: [{ stage: 'pull', state: 'done' }] })).toHaveLength(1);
		expect(badValues({ ...LIVE_DEPLOY, stages: [{ stage: 'warm_up', state: 'ok' }] })).toHaveLength(1);
		expect(badValues({ ...LIVE_DEPLOY, deploy: { ...LIVE_DEPLOY.deploy, status: 'deploying' } })).toHaveLength(1);
		expect(badValues({ ...HISTORY, deploys: [{ ...HISTORY.deploys[0], kind: 'rolled_back' }] })).toHaveLength(1);
		expect(badValues({ ...SERVICES, services: [{ ...SERVICES.services[0], strategy: 'canary' }] })).toHaveLength(1);
	});
	test('the output directory refuses site/public/screens, the repository root, /, home and a parent of the working directory', () => {
		expect(() => outDir(resolve('..', 'site', 'public', 'screens'))).toThrow(/must not be/);
		expect(() => outDir(resolve('..', 'site', 'public', 'screens', 'sub'))).toThrow(/must not be/);
		expect(() => outDir(resolve('..'))).toThrow(/must not be/); // the repository root
		expect(() => outDir('/')).toThrow(/must not be/);
		expect(() => outDir(homedir())).toThrow(/must not be/);
		expect(() => outDir(resolve('.'))).toThrow(/must not be/); // the working directory itself (an ancestor of itself)
		expect(() => outDir('')).toThrow(/must name a scratch/);
		expect(outDir(join(tmpdir(), 'serverdock-screens-test-new'))).toContain('serverdock-screens-test-new');
	});
	test('a SCREENS_OUT that is a symlink to site/public/screens is refused', () => {
		const link = join(tmpdir(), `sd-screens-link-${process.pid}`);
		rmSync(link, { force: true });
		mkdirSync(COMMITTED, { recursive: true });
		const created = !existsSync(COMMITTED);
		symlinkSync(COMMITTED, link);
		try {
			expect(() => outDir(link)).toThrow(/must not be/);
			expect(() => outDir(join(link, 'sub'))).toThrow(/must not be/);
		} finally {
			rmSync(link, { force: true });
			if (created) rmSync(COMMITTED, { recursive: true, force: true });
		}
	});
	test('prepareOut: a non-empty directory it did not make throws; its own marked directory is emptied; stray webp files are replaced', () => {
		const base = join(tmpdir(), `sd-screens-prepare-${process.pid}`);
		rmSync(base, { recursive: true, force: true });
		try {
			const foreign = join(base, 'foreign');
			mkdirSync(foreign, { recursive: true });
			writeFileSync(join(foreign, 'notes.txt'), 'mine');
			expect(() => prepareOut(foreign)).toThrow(/not empty/);
			expect(existsSync(join(foreign, 'notes.txt'))).toBe(true);
			const mine = join(base, 'mine');
			prepareOut(mine);
			writeFileSync(join(mine, 'a.webp'), 'x');
			mkdirSync(join(mine, 'sub'));
			prepareOut(mine); // marked: emptied
			expect(readdirSync(mine)).toEqual([MARKER]);
			const old = join(base, 'old');
			mkdirSync(old, { recursive: true });
			writeFileSync(join(old, 'a.webp'), 'x');
			writeFileSync(join(old, 'entries.json'), '{}');
			prepareOut(old); // only webp and entries.json: replaced
			expect(readdirSync(old)).toEqual([MARKER]);
		} finally {
			rmSync(base, { recursive: true, force: true });
		}
	});
});
