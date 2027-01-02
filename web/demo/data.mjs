// The sample data of the demo: example names only. One source for the public demo in the browser and for `npm run demo`.
// createData gives a fresh copy with its own state, kept in memory only. No Node and no browser code.
import { createServerData } from './data-server.mjs';

export function createData({ version = '0.3.0', now = Date.now, ufw = false } = {}) {
	const MIB = 1024 ** 2;
	const GIB = 1024 ** 3;
	const DAY = 1440;
	const ago = (min) => new Date(now() - min * 60_000).toISOString();
	const ahead = (days) => new Date(now() + days * 86_400_000).toISOString();
	const sha = (n) => `sha256:${n.toString(16).padStart(2, '0').repeat(32)}`;

	const dep = (number, over = {}) => ({ number, kind: 'deploy', status: 'succeeded', created_at: ago(180), finished_at: ago(178), ...over });
	const service = (project, name, tag, over = {}) => {
		const image_ref = over.image_ref ?? `ghcr.io/example/${project}-${name}:${tag}`;
		return {
			service: `${project}/${name}`, project, name, environment: 'production', environment_of: '', server: 'local', image_ref, container_port: 8080, public_port: null,
			health: { kind: 'http', path: '/healthz', timeout_s: 60, passes: 3 }, strategy: 'blue_green', drain_s: 10, stop_grace_s: 10,
			state: 'running', active_deploy: 6, routes_stale: false, routes_ready: true, warnings: [], keep_versions: 10, volumes: [],
			created_at: ago(60 * DAY), updated_at: ago(178), domains: [], ...over,
			last_deploy: over.last_deploy === null ? undefined : dep(6, { image_ref, ...(over.last_deploy ?? {}) })
		};
	};
	const domain = (svc, name, over = {}) => ({ name, service: svc, source: 'automatic', state: 'secure', primary: true, issuer: "Let's Encrypt", not_after: ahead(71), days_left: 71, ...over });

	const DOMAINS = [
		domain('shop/web', 'shop.example.com'),
		domain('shop/web', 'www.shop.example.com', { primary: false, redirect_to: 'shop.example.com', redirect_permanent: true }),
		domain('shop/api', 'api.shop.example.com'),
		domain('blog/site', 'blog.example.com', { not_after: ahead(38), days_left: 38 }),
		domain('monitoring/grafana', 'grafana.example.com')
	];
	const own = (s) => DOMAINS.filter((d) => d.service === s);
	const SERVICES = [
		service('shop', 'web', '2.4.1', { before_deploy: { command: ['/bin/sh', '-c', 'npm run migrate'], timeout_s: 600 }, domains: own('shop/web'), active_deploy: 18, last_deploy: { number: 18, created_at: ago(42), finished_at: ago(41) } }),
		service('shop', 'api', '1.9.0', { domains: own('shop/api'), last_deploy: { number: 7, status: 'running', created_at: ago(1), finished_at: undefined } }),
		service('shop', 'worker', '1.9.0', { container_port: null, health: { kind: 'running', timeout_s: 60, passes: 3 }, last_deploy: { number: 6, created_at: ago(300), finished_at: ago(299) } }),
		service('shop', 'db', '17', { image_ref: 'postgres:17', database: true, container_port: 5432, strategy: 'stop_first', active_deploy: 1, last_deploy: { number: 1, created_at: ago(40 * DAY), finished_at: ago(40 * DAY) } }),
		service('blog', 'site', '5.2', { lock: { at: ago(3 * DAY), by: 'anna', by_admin: true, reason: 'No changes before the newsletter is sent' }, domains: own('blog/site'), image_ref: 'ghost:5.2', last_deploy: { number: 4, created_at: ago(3 * DAY), finished_at: ago(3 * DAY) }, active_deploy: 4 }),
		service('blog', 'cache', '7', { image_ref: 'redis:7', database: true, container_port: 6379, active_deploy: 1, last_deploy: { number: 1, created_at: ago(20 * DAY), finished_at: ago(20 * DAY) } }),
		service('monitoring', 'grafana', '11.4', { domains: own('monitoring/grafana'), image_ref: 'grafana/grafana:11.4', active_deploy: 2, server: 'local', memory_mb: 512, recent_memory_mb: 498, last_deploy: { number: 3, status: 'failed', app_safe: 'yes', created_at: ago(2 * DAY), finished_at: ago(2 * DAY) } }),
		service('internal', 'admin', '0.3.0', { public_port: 9000, state: 'exited', active_deploy: 3, last_deploy: { number: 3, created_at: ago(9 * DAY), finished_at: ago(9 * DAY) } }),
		service('internal', 'reports', '0.1.0', { state: 'not_deployed', active_deploy: undefined, last_deploy: null })
	];
	// Why a service's last deploy failed: the deploy says it, the service's summary does not.
	const WHY = { 'monitoring/grafana': 'the new version ran out of memory (its memory limit is 512 MB)' };
	const find = (ref) => SERVICES.find((s) => s.service === ref);

	const deploysOf = (s) => {
		if (s.history) return s.history; // what was played in the public demo (play.mjs)
		const top = s.last_deploy?.number ?? 0;
		return Array.from({ length: Math.min(top, 8) }, (_, i) => {
			const number = top - i;
			const base = { number, kind: number === 5 ? 'rollback' : 'deploy', status: 'succeeded', stage: 'done', image_ref: s.image_ref.replace(/\d+$/, String(Math.max(0, 9 - i))), strategy: s.strategy, active: number === s.active_deploy, was_live: true, image_removed: false, log_kept: i < 3, triggered_by: i % 3 === 2 ? 'webhook' : 'user', created_at: ago(60 + i * 1900), finished_at: ago(58 + i * 1900) };
			if (i === 0) Object.assign(base, { status: s.last_deploy.status, was_live: base.active, created_at: s.last_deploy.created_at, finished_at: s.last_deploy.finished_at, reason: s.last_deploy.status === 'failed' ? WHY[s.service] : undefined, app_safe: s.last_deploy.app_safe, image_ref: s.image_ref }, s.last_deploy.status === 'running' ? { stage: 'health' } : s.last_deploy.status === 'failed' ? { stage: 'health', reason_code: 'oom' } : {});
			return base;
		});
	};
	const NIGHTLY = ['/bin/sh', '-c', 'node scripts/cleanup.js --days 30'];
	const taskRun = (id, job, min, over = {}) => ({ id, kind: 'cron', job, state: 'succeeded', started_at: ago(min), finished_at: new Date(now() - min * 60_000 + 14_000).toISOString(), exit_code: 0, has_output: true, version: 18, ...over });
	const RUNS = [
		taskRun(9, 'sync-prices', 12, { state: 'running', finished_at: undefined, exit_code: undefined, has_output: false }),
		taskRun(8, 'nightly-cleanup', 420),
		taskRun(7, 'weekly-report', 2 * DAY, { state: 'failed', exit_code: 1, reason: 'The command ended with exit code 1.' }),
		taskRun(6, 'nightly-cleanup', 420 + DAY, { manual: true })
	];
	const JOBS = [
		{ name: 'nightly-cleanup', schedule: '0 3 * * *', timezone: 'Europe/Berlin', command: NIGHTLY, timeout_s: 3600, next_at: ahead(0.6), last: RUNS[1] },
		{ name: 'sync-prices', schedule: '*/15 * * * *', timezone: 'UTC', command: ['node', 'sync.js'], timeout_s: 600, next_at: ahead(0.01), running: true, last: RUNS[0] },
		{ name: 'weekly-report', schedule: '0 9 * * 1', timezone: 'Europe/Berlin', command: ['/bin/sh', '-c', 'npm run report && npm run mail'], timeout_s: 1800, off: true, last: RUNS[2] }
	];
	const STAGES = ['pull', 'check', 'start', 'health', 'switch', 'commit', 'drain', 'stop_old'];
	const ownBy = (project, svc) => ({ class: 'serverdock', links: [{ project, service: svc }] });
	const hex = (n) => n.toString(16).padStart(64, '0');
	const used = (...names) => ({ known: true, names });

	const checks = [
		['ssh-password', 'SSH password sign-in', 'ok', 'SSH accepts keys only.'],
		['updates', 'System updates', 'warning', '4 updates are waiting, 1 of them is a security update.'],
		['restart-needed', 'Restart needed', 'ok', 'No restart is needed.'],
		['open-ports', 'Open ports', 'ok', 'Only the expected ports listen on public addresses (SSH, 80, 443).'],
		['firewall', 'Firewall', 'ok', 'ufw is active.']
	].map(([id, title, state, detail]) => ({ id, title, state, detail, source: 'service', docs: `https://example.com/docs#${id}`, checked_at: ago(10) }));
	const SERVERS = [
		{ name: 'local', kind: 'local', state: 'enrolled', status: 'connected', connected: true, projects: 4, services: 9, created_at: ago(90 * DAY), hub_version: version },
		{ name: 'web1', kind: 'worker', state: 'enrolled', status: 'connected', connected: true, projects: 0, services: 0, created_at: ago(12 * DAY), agent_version: version, last_seen_at: ago(0), cert_not_after: ahead(80), docker_version: '29.1.0' }
	];
	const backup = (id, min, over = {}) => ({ id, kind: 'scheduled', state: 'succeeded', started_at: ago(min), finished_at: ago(min - 1), dump_bytes: 48 * MIB, stored_bytes: 12 * MIB, sha256: sha(id).slice(7), ...over });

	let restore = {};
	const COMPARISON = {
		counts: [{ what: 'Projects', now: 4, backup: 4 }, { what: 'Apps', now: 7, backup: 6 }, { what: 'People', now: 2, backup: 2 }],
		added_apps: ['shop/newsletter'],
		added_projects: [],
		added_servers: [],
		deployed_since: ['shop/web'],
		deleted_since: ['blog/old-site'],
		sign_in: [{ name: 'admin', why: 'admin' }, { name: 'sam', why: 'write' }],
		lost_sign_in: [],
		come_back: ['alex'],
		role_changes: [{ name: 'sam', why: 'read now, write after' }],
		credentials: ['sam: password'],
		revoked_servers: [],
		unchecked_servers: [],
		opens: [{ name: 'shop/admin', why: 'no site login in the backup' }],
		panel: []
	};

	/** Every read the panel makes. A function gets the request body. */
	const slowQueries = [
		[412, 38.2, 910, 'SELECT * FROM orders WHERE customer_id = $1 ORDER BY created_at DESC'],
		[96, 24.6, 310, 'UPDATE stock SET count = count - $1 WHERE product_id = $2'],
		[5210, 3.1, 88, 'SELECT id, name, price FROM products WHERE category = $1'],
		[18, 1.4, 6, 'INSERT INTO sessions (user_id, token) VALUES ($1, $2)']
	];
	const health = (service, texts) => ({
		service,
		engine: 'postgres',
		read_at: ago(0),
		texts,
		findings: [{ text: '84 of 100 connections are used.', try: 'Check for an app that opens many connections and does not close them.' }],
		slow: { state: 'on', can_turn_off: true, can_reset: true },
		reading: {
			connections: 84,
			max_connections: 100,
			size_bytes: 1.4 * GIB,
			cache_hit_pct: 99.2,
			longest_query_s: 4,
			idle_transaction_s: 0,
			lock_waits: 0,
			running: [{ kind: 'SELECT', seconds: 4 }],
			slow: slowQueries.map(([calls, mean_ms, max_ms, text], i) => ({ id: String(i + 1), calls, mean_ms, max_ms, ...(texts ? { text } : {}) }))
		}
	});
	// Security checks (plans 0059 and 0061).
	const VULNS = { state: 'ok', system: 'Ubuntu 24.04', checking: false, packages: 643, used_known: true, updates_known: true, pending: 4, counts: { total: 3, used: 1, critical: 0, high: 1, medium: 1, low: 1, unrated: 0, fixable: 1 }, not_checked: ['docker-ce', 'containerd.io'], not_checked_count: 2 };
	const READS = {
		...createServerData({ now, ufw }),
		'system.info': () => ({ version: version, uptime_seconds: 9 * 86400, cpu_seconds: 412 + now() / 1e6, goroutines: 48, rss_bytes: 85 * MIB, audit_head: 'demo', audit_rows: 214 }),
		'system.host': () => ({ hostname: 'demo-server', time_zone: 'Europe/Berlin', os_name: 'Ubuntu 24.04', sampled_at: ago(0), uptime_seconds: 9 * 86400 + 4 * 3600, cpu_count: 4, cpu_used_pct: 23.4, cpu_window_ms: 15000, load_avg: [0.64, 0.51, 0.48], mem_total_bytes: 8 * GIB, mem_available_bytes: 4.7 * GIB, disk_total_bytes: 160 * GIB, disk_free_bytes: 97 * GIB, swap_total_bytes: 2 * GIB, swap_free_bytes: 1.8 * GIB }),
		'system.docker': () => ({ available: true, engine: '29.7.2', api: '1.50', ncpu: 4, mem_total_mb: 8192, binds_enabled: false, containers_running: 9, containers_total: 12 }),
		'system.checks': () => ({ checks: [{ id: 'clock', title: 'Clock', detail: 'The clock matches the time servers.', docs: 'https://example.com/docs', state: 'ok' }, { id: 'supervised', title: 'ServerDock restarts by itself', detail: 'It runs under systemd.', docs: 'https://example.com/docs', state: 'ok' }] }),
		'system.exposure': () => ({ checked_at: ago(0), containers: [] }),
		'system.panel_cert': () => ({ fingerprint: 'DE:MO', created: ago(20 * DAY), not_after: ahead(340), renew_soon: false }),
		// The restore page: try a backup to see the practice run; confirm the restore (any code) to see the page after one.
		'state.restore_status': () => ({ supervised: true, name: 'panel.example.com', outside: [], unasked_servers: [], ...restore }),
		'state.restore_try': (b) => {
			restore.try = { id: 't'.repeat(32), source: b.source, name: b.name, state: 'ok', created: ago(3600 * 20), comparison: COMPARISON };
			return { id: restore.try.id };
		},
		'state.restore': () => {
			Object.assign(restore, {
				try: undefined,
				last: { id: 'demo', kind: 'restore', phase: 'done', source: 'storage', backup_time: ago(3600 * 20), job: 90 },
				back: { name: 'pre-restore-demo', until: ahead(7) },
				outside: [
					{ service: 2, name: 'shop/web', known: true },
					{ service: 99, name: 'shop/newsletter', known: false }
				]
			});
			return { job: 90 };
		},
		'state.outside_remove': (b) => {
			restore.outside = (restore.outside ?? []).filter((o) => o.service !== b.id);
			return { removed: 1 };
		},
		'state.restore_sources': () => ({ storage_label: 'serverdock-backups at s3.example.com', storage: [{ name: 'state-20261228T031500.000Z.sdstate', size: 1843200, at: ago(3600 * 20) }, { name: 'state-20261227T031500.000Z.sdstate', size: 1839104, at: ago(3600 * 44) }], server: [{ name: 'state-20261228T031500.000Z.sdstate', size: 1843200, at: ago(3600 * 20) }], server_dir: '/var/lib/serverdock/backups/state' }),
		'system.maintenance': () => ({ backup: { passphrase_set: true, daily_on: true, local_only: false, directory: '/var/lib/serverdock/backups/state', archives: [], stale: false, newest: ago(300) }, update: { current: version, check_on: true, newer: false, stale_file: false, releases_url: 'https://example.com/releases', self_update: true, checked_at: ago(120) }, attention: [] }),
		'overview.setup': () => ({ hidden: true, steps: [] }),
		'activity.recent': () => ({
			items: [
				{ kind: 'deploy', at: ago(1), by: 'you', result: 'ok', subject: 'shop/api', number: 7, status: 'running', deploy_kind: 'deploy', active_number: 6 },
				{ kind: 'deploy', at: ago(42), by: 'you', result: 'ok', subject: 'shop/web', number: 18, status: 'succeeded', deploy_kind: 'deploy', active_number: 18 },
				{ kind: 'environment_changed', at: ago(95), by: 'you', result: 'ok', subject: 'shop/api' },
				{ kind: 'signed_in', at: ago(125), by: 'you', result: 'ok' },
				{ kind: 'deploy', at: ago(300), by: 'you', result: 'ok', subject: 'shop/worker', number: 6, status: 'succeeded', deploy_kind: 'deploy', active_number: 6 },
				{ kind: 'deploy', at: ago(2 * DAY), by: 'you', result: 'failed', subject: 'monitoring/grafana', number: 3, status: 'failed', deploy_kind: 'deploy', active_number: 2 },
				{ kind: 'deploy', at: ago(3 * DAY), by: 'you', result: 'ok', subject: 'blog/site', number: 4, status: 'succeeded', deploy_kind: 'deploy', active_number: 4 }
			]
		}),
		'metrics.top': (b = {}) => {
			const rows = [['shop/api', 8.4, 412, 512], ['shop/web', 3.2, 196, 512], ['shop/db', 3.1, 640], ['monitoring/grafana', 1.1, 148], ['blog/site', 0.6, 210], ['shop/worker', 0.4, 122, 256], ['blog/cache', 0.2, 18]];
			const of = ([s, c, m, l]) => ({ cpu_pct: c, mem_bytes: m * MIB, ...(l ? { mem_limit_bytes: l * MIB } : {}) });
			const own = SERVICES.filter((s) => s.active_deploy);
			return b.all
				? { collected: true, mem_total_bytes: 8192 * MIB, items: rows.map((r) => ({ service: r[0], ...of(r) })), containers: rows.flatMap((r) => { const i = own.findIndex((s) => `${s.project}/${s.name}` === r[0]); return i < 0 ? [] : [{ id: hex(i + 1), ...of(r) }]; }) }
				: { collected: true, items: rows.slice(0, 5).map((r) => ({ service: r[0], ...of(r) })) };
		},
		'metrics.service': (b) => ({ service: b.service, range: b.range ?? '1h', step_s: 60, collected: true, mem_limit_bytes: 512 * MIB, latest: { t: ago(0), cpu_pct: 3.2, mem_bytes: 196 * MIB }, points: Array.from({ length: 60 }, (_, i) => ({ t: ago(59 - i), cpu_pct: Math.round((4 + 2.5 * Math.sin(i / 6)) * 10) / 10, mem_bytes: Math.round((190 + 12 * Math.sin(i / 9)) * MIB) })) }),
		'services.list': () => ({ services: SERVICES }),
		'services.get': (b) => find(b.service),
		'projects.links': (b) => ({ project: b.project, links: b.project === 'shop' ? [{ from: 'api', to: 'db', names: ['DATABASE_URL'] }, { from: 'web', to: 'api', names: ['API_URL'] }] : [], unread: [], positions: [], title: b.project === 'shop' ? 'Web shop' : '', description: b.project === 'shop' ? 'The shop, its API and its database.' : '' }),
		// Stop and Start change the demo's own data, so that a stopped service can be looked at; a restart of the demo puts it back.
		'services.stop': (b) => find(b.service) && (Object.assign(find(b.service), { state: 'stopped', stop: { at: ago(0) } }), { service: b.service, job: 41, status: 'queued' }),
		'services.start': (b) => find(b.service) && (Object.assign(find(b.service), { state: 'running', stop: undefined }), { service: b.service, job: 42, status: 'queued' }),
		// The deploy lock (plan 0074), in the demo's own data as Stop and Start are.
		'services.lock_deploys': (b) => {
			const s = find(b.service);
			if (!s) return;
			s.lock = { at: s.lock?.at ?? ago(0), by: 'admin', by_admin: true, reason: String(b.reason ?? '').slice(0, 200) };
			return { service: b.service, ...(s.last_deploy?.status === 'running' ? { running_deploy: s.last_deploy.number } : {}) };
		},
		'services.unlock_deploys': (b) => {
			const s = find(b.service);
			if (!s) return;
			s.lock = undefined;
			return { service: b.service };
		},
		'services.runtime': (b) => {
			const s = find(b.service);
			const off = s?.state === 'exited' || s?.state === 'stopped';
			return { service: b.service, sampled_at: ago(0), ...(off ? {} : { cpu_pct: 3.2, mem_bytes: 196 * MIB, mem_limit_bytes: 512 * MIB }), containers: s?.active_deploy ? [{ name: `sd-${s.project}-${s.name}-d${s.active_deploy}-a1`, role: 'live', state: off ? 'exited' : 'running', started_at: ago(s.last_deploy.status === 'succeeded' ? 41 : 4000), restart_count: 0 }] : [] };
		},
		'services.versions': (b) => {
			const s = find(b.service);
			const refs = deploysOf(s).slice(0, 3);
			return { service: b.service, keep_versions: 10, live_image_id: sha(1), note: 'Sizes include layers shared with other images, so deleting frees at most this much.', total_bytes: refs.length * 160 * MIB, versions: refs.map((d, i) => ({ image_id: sha(i + 1), refs: [d.image_ref], deploys: [d.number], size: (164 - i * 4) * MIB, state: d.active ? 'live' : 'kept', deletable: !d.active, if_deleted: 'pull_again', ...(d.active ? { why_not: 'Live versions are never deleted.' } : { rollback: 'ready' }) })) };
		},
		'services.config_file': (b) => ({ service: b.service, git: false, enabled: false, path: '', read_at: ago(0) }),
		'ports.list': () => ({ answered: true, ports: [] }),
		'volumes.list': (b) => ({ service: b.service, target: true, volumes: b.service === 'shop/db' ? [{ name: 'data', mount_path: '/var/lib/postgresql/data', database: 'postgres', schedule: '0 3 * * *', timezone: 'UTC', keep: 7, next_run: ahead(0.6) }] : [] }),
		'previews.list': (b) => ({ previews: b.project && b.project !== 'shop' ? [] : [
			{ number: 43, branch: 'feat/gift-cards', state: 'waiting', fork: true, needs_approval: true, addresses: [] },
			{ number: 42, branch: 'feat/new-checkout', state: 'active', behind_login: true, preview: 'shop-pr-42', addresses: ['pr-42.preview.example.com'] },
			{ number: 39, branch: 'fix/cart-total', state: 'failed', reason: 'web: the build failed', preview: 'shop-pr-39', addresses: [] }
		].map((p, i) => ({ project: 'shop', commit: sha(p.number).slice(7, 47), fork: false, needs_approval: false, behind_login: false, created_at: ago((i + 1) * 300), expires_at: ahead(6 - i), ...p })) }),
		'previews.settings_get': (b) => ({ project: b.project, configured: b.project === 'shop', enabled: b.project === 'shop', repository: 'https://github.com/example/shop', base_domain: 'preview.example.com', forks: false, max_open: 3, max_age_days: 7, open_previews: b.project === 'shop' ? 2 : 0, waiting_full: false, shared_site_ok: false, use_wildcard: false, seed: [], services: [], variables: [], memory_mb: 512, cpus_milli: 1000 }),
		'guard.get': (b) => ({ service: b.service, domains: own(b.service).length, version: 1, status: { state: 'applied' }, rules: [], settings: { log: { mode: 'errors', days: 7 }, headers: {}, sensitive: {}, excluded: [] } }),
		'cf_analytics.list': () => ({ zones: [], max: 5, token_note: '' }),
		'services.env_get': (b) => ({ service: b.service, version: 3, live_version: 3, applied: true, lost: false, vars: [{ name: 'DATABASE_URL', secret: true }, { name: 'LOG_LEVEL', secret: false, value: 'info' }, { name: 'NODE_ENV', secret: false, value: 'production' }, { name: 'SESSION_KEY', secret: true }] }),
		'services.files_get': (b) => ({ service: b.service, version: 2, applied: true, lost: false, files: [{ path: '/etc/app/config.yml', mode: '0444', size: 38, secret: false, content: 'log:\n  level: info\nupload_limit: 20MB\n' }, { path: '/etc/app/license.key', mode: '0400', size: 451, secret: true }] }),
		'cron.list': (b) => ({ service: b.service, jobs: b.service === 'shop/web' ? JOBS : [] }),
		'cron.runs': (b) => ({ service: b.service, runs: b.service === 'shop/web' ? RUNS : [] }),
		'services.command_runs': (b) => ({ service: b.service, runs: b.service === 'shop/web' ? [taskRun(5, undefined, 95, { kind: 'run', command: ['npm', 'run', 'migrate'] })] : [] }),
		'changes.list': () => ({ requests: [], pending: 0 }),
		'services.command_output': (b) => ({ run: RUNS.find((x) => x.id === b.run) ?? taskRun(b.run, undefined, 42, { kind: 'before_deploy' }), text: 'Connecting to the database\nRemoving carts older than 30 days\n1,204 rows removed\nDone in 13.8 s\n' }),
		'services.site': (b) => ({ service: b.service, maintenance: false, logins: b.service === 'internal/admin' ? [{ username: 'sara', updated_at: ago(3 * DAY) }, { username: 'omar', updated_at: ago(9 * DAY) }] : [], plain_http: b.service === 'internal/admin', redirects: b.service === 'shop/web' ? [{ from: '/old-shop', to: '/products', permanent: true }, { from: '/help', to: 'https://help.example.com', permanent: false }] : [] }),
		'deploys.list': (b) => ({ service: b.service, deploys: deploysOf(find(b.service)) }),
		'deploys.recent': (b) => ({
			deploys: SERVICES.filter((s) => s.last_deploy)
				.flatMap((s) => deploysOf(s).map(({ number, kind, status, image_ref, active, created_at, started_at, finished_at }) => ({ service: s.service, number, kind, status, image_ref, active, created_at, ...(status === 'queued' ? {} : { started_at: started_at ?? created_at }), ...(status === 'running' || status === 'queued' || !finished_at ? {} : { finished_at }) })))
				.sort((x, y) => Date.parse(y.created_at) - Date.parse(x.created_at))
				.slice(0, b.limit || 8)
		}),
		'deploys.get': (b) => {
			const d = deploysOf(find(b.service)).find((x) => x.number === b.number) ?? deploysOf(find(b.service))[0];
			if (!d) return undefined;
			const cmd = !!find(b.service).before_deploy;
			const list = cmd ? STAGES.toSpliced(4, 0, 'before_deploy') : STAGES;
			const at = d.status === 'succeeded' ? list.length : 3;
			return { service: b.service, ...(d.reason_code === 'oom' ? { config: { memory_mb: 512 } } : {}), cancellable: d.status === 'running', deploy: d, commands: cmd ? [taskRun(100, undefined, 42, { kind: 'before_deploy' })] : [], stages: list.map((stage, i) => ({ stage, state: i < at ? 'ok' : i > at ? 'pending' : d.status === 'failed' ? 'failed' : 'running', ...(i <= at ? { started_at: d.created_at } : {}), ...(i < at ? { finished_at: d.created_at } : {}) })) };
		},
		'deploys.log': (b) => ({ kept: true, number: b.number, service: b.service, text: 'Listening on :8080\nConnected to the database\nReady in 412 ms\n' }),
		'domains.list': (b) => ({ domains: DOMAINS.filter((d) => !b.service || d.service === b.service) }),
		'panel.status': () => ({ applied: true, trusted: true, trusted_for_redirects: true, keep_ip: false, keep_ip_source: 'none', dropped_events: 0, domain: 'panel.example.com', state: 'secure', not_after: ahead(64) }),
		'projects.list': () => ({ projects: ['shop', 'blog', 'monitoring', 'internal'].map((name) => ({ name, title: '', environment: 'production', environment_of: '', created_at: ago(60 * DAY), services: SERVICES.filter((s) => s.project === name).length })) }),
		'environments.get': (b) => ({ project: b.project, production_missing: false, environments: [{ project: b.project, environment: 'production', server: 'local', services: SERVICES.filter((s) => s.project === b.project).map((s) => ({ name: s.name, image: s.image_ref, state: s.state })) }] }),
		'projects.variables': (b) => ({ project: b.project, stale: [], scopes: [{ scope: 'project', version: 2, variables: [{ name: 'DATABASE_URL', used_by: [`${b.project}/api`] }] }, { scope: 'environment', version: 1, variables: [{ name: 'LOG_LEVEL', used_by: [`${b.project}/api`, `${b.project}/worker`] }, { name: 'MAIL_API_KEY', used_by: [`${b.project}/worker`] }] }] }),
		'databases.list': () => ({ databases: [{ service: 'shop/db', engine: 'postgres', image: 'postgres:17', host: 'db', port: 5432, db_name: 'shop', user: 'shop', url: 'postgres://shop:***@db:5432/shop', password_variable: 'POSTGRES_PASSWORD', keep: 7, schedule: '0 3 * * *', timezone: 'UTC', last_backup_at: ago(400), created_at: ago(40 * DAY) }, { service: 'blog/cache', engine: 'redis', image: 'redis:7', host: 'cache', port: 6379, url: 'redis://cache:6379', password_variable: 'REDIS_PASSWORD', keep: 7, timezone: 'UTC', created_at: ago(20 * DAY) }], engines: [['mongodb', 'mongo:8.0.40', 'SSPL v1', 768], ['clickhouse', 'clickhouse/clickhouse-server:26.8.73-alpine', 'Apache-2.0', 1024]].map(([engine, image, licence, memory_mb]) => ({ engine, image, licence, memory_mb })) }),
		// Database health (plan 0064): a reading of the demo's Postgres, with and without the query texts.
		'databases.health': (b) => health(b.service, false),
		'databases.health_texts': (b) => health(b.service, true),
		// "Load a dump" (plan 0057): the demo has no load under way.
		'loads.get': () => ({}),
		'backups.list': (b) => ({ service: b.service, engine: b.service === 'blog/cache' ? 'redis' : 'postgres', keep: 7, restore_test_days: 0, schedule: '0 3 * * *', next_run: ahead(0.6), timezone: 'UTC', target: true, backups: [backup(12, 400), backup(11, 400 + DAY), backup(10, 400 + 2 * DAY)], restores: [] }),
		'backups.targets': () => ({ targets: [{ id: 1, name: 'Offsite', kind: 's3', configured: true, default: true, copies: 3, endpoint: 'https://s3.example.com', bucket: 'serverdock-backups', region: 'eu-central-1', prefix: 'demo', access_key: 'DEMO', has_secret: true, allow_http: false, allow_private: false, path_style: false, state_archives: true, updated_at: ago(30 * DAY) }], backup_roots: [], default_dir: '/var/lib/serverdock/backups', waiting: '' }),
		'backups.target_get': () => ({ configured: true, endpoint: 'https://s3.example.com', bucket: 'serverdock-backups', region: 'eu-central-1', prefix: 'demo', access_key: 'DEMO', has_secret: true, allow_http: false, allow_private: false, path_style: false, updated_at: ago(30 * DAY) }),
		'servers.list': () => ({ enabled: true, servers: SERVERS }),
		'servers.get': (b) => ({ ...(SERVERS.find((s) => s.name === (b.name ?? b.server)) ?? SERVERS[0]), apps: b.name === 'web1' ? [] : SERVICES.map((s) => ({ service: s.service })), caps: [], docker_root_free_bytes: 97 * GIB, docker_version: '29.7.2' }),
		'shield.status': () => ({ access: { enabled: false, entries: 0, pending: false, unreadable: false }, alerts: [], alerts_delivered: true, app_protection: 'not_available', checks }),
		'access.get': () => ({ active: [], allowed_now: true, allowed_pending: false, behind_cdn: false, hooks_strict: false, loopback: false, max_entries: 100, pending: [], reset_command: 'sudo -u serverdock serverdock access reset --data /var/lib/serverdock', unreadable: false, window_seconds: 600, your_address: '203.0.113.7' }),
		'alerts.recent': () => ({ alerts: [] }),
		'security.status': () => ({ on: true, dates_from: '2026-12-21', sources: [], vulnerabilities: VULNS, end_of_support: [
			{ kind: 'system', name: 'Ubuntu 24.04', state: 'supported', date: '2029-05-31', extended: '2034-04-30' },
			{ kind: 'docker', name: 'Docker Engine', version: '29.7.2', state: 'supported' },
			{ kind: 'database', project: 'shop', name: 'db', product: 'PostgreSQL', version: '17', state: 'supported', date: '2029-11-08' },
			{ kind: 'app', project: 'shop', name: 'web', product: 'Node.js', version: '20', state: 'ended', date: '2026-04-30' },
			{ kind: 'app', project: 'blog', name: 'web', state: 'unknown', reason: 'The version cannot be told from the image.' }
		] }),
		'security.vulnerabilities': () => ({ vulnerabilities: VULNS, more: 0, items: [
			{ id: 'CVE-2026-31431', source: 'linux', installed: '6.8.0-90.91', fixed: '6.8.0-100.100', priority: 'high', used: true, action: 'update_waiting', summary: 'A flaw in the kernel.', binaries: [] },
			{ id: 'CVE-2026-28372', source: 'openssl', installed: '3.0.13-0ubuntu3.5', fixed: '3.0.13-0ubuntu3.6', priority: 'medium', action: 'restart', summary: 'A flaw in OpenSSL.', binaries: ['libssl3t64'] },
			{ id: 'CVE-2025-40909', source: 'perl', installed: '5.38.2-3.2', priority: 'low', action: 'no_fix', summary: 'A flaw in Perl.', binaries: [] }
		] }),
		'dependencies.status': () => ({ apps: [
			{ service: 'shop/web', on: true, state: 'ok', left_out: 0, deploy: 18, result_deploy: 18, file: 'package-lock.json', packages: 412, asked_at: ago(400), counts: { total: 2, harmful: 0, critical_high: 1 } },
			{ service: 'blog/web', on: false, state: 'off', left_out: 0, deploy: 4 },
			{ service: 'monitoring/grafana', on: false, state: 'unavailable', left_out: 0, reason: 'This app is not built from a Git repository, so its lock file cannot be read.' }
		] }),
		'dependencies.findings': () => ({ app: { service: 'shop/web', on: true, state: 'ok', left_out: 0 }, more: 0, items: [
			{ id: 'GHSA-35jh-r3h4-6jhm', cve: 'CVE-2021-23337', ecosystem: 'npm', package: 'lodash', version: '4.17.20', severity: 'high', summary: 'Command injection in lodash', fixed: ['4.17.21'], link: 'https://osv.dev/vulnerability/GHSA-35jh-r3h4-6jhm' },
			{ id: 'GHSA-93q8-gq69-wqmw', cve: 'CVE-2021-3807', ecosystem: 'npm', package: 'ansi-regex', version: '5.0.0', severity: 'medium', dev: true, summary: 'Slow matching of crafted text in ansi-regex', fixed: ['5.0.1'], link: 'https://osv.dev/vulnerability/GHSA-93q8-gq69-wqmw' }
		] }),
		'docker.inventory': () => ({
			sampled_at: ago(0),
			containers: [
				...SERVICES.filter((s) => s.active_deploy).map((s, i) => ({ id: hex(i + 1), name: `sd-${s.project}-${s.name}-d${s.active_deploy}-a1`, image: s.image_ref, state: s.state === 'exited' ? 'exited' : 'running', status: s.state === 'exited' ? 'Exited (1) 2 hours ago' : `Up ${i + 1} days`, created: ago((i + 1) * DAY), ports: [], managed: ownBy(s.project, s.name) })),
				{ id: hex(40), name: 'analytics', image: 'example/analytics:2', state: 'running', status: 'Up 5 weeks', created: ago(35 * DAY), ports: [{ ip: '0.0.0.0', public: 8000, private: 8000, type: 'tcp' }], compose_project: 'analytics', compose_service: 'app', managed: { class: 'foreign' } },
				{ id: hex(41), name: 'old-proxy', image: 'nginx:1.25', state: 'exited', status: 'Exited (0) 3 months ago', created: ago(100 * DAY), ports: [], managed: { class: 'foreign' } }
			],
			images: [...SERVICES.filter((s) => s.active_deploy).map((s, i) => ({ id: sha(i + 60), tags: [s.image_ref], size: (90 + i * 37) * MIB, created: ago((i + 3) * DAY), used_by: used(`sd-${s.project}-${s.name}-d${s.active_deploy}-a1`), managed: ownBy(s.project, s.name) })), { id: sha(90), tags: ['nginx:1.25'], size: 71 * MIB, created: ago(200 * DAY), used_by: used('old-proxy'), managed: { class: 'foreign' } }],
			volumes: [{ name: 'sd-shop-db-data', driver: 'local', used_by: used('sd-shop-db-d1-a1'), managed: ownBy('shop', 'db') }, { name: 'analytics_data', driver: 'local', used_by: used('analytics'), managed: { class: 'foreign' } }],
			networks: [{ id: hex(70), name: 'serverdock-demo', driver: 'bridge', used_by: used('sd-shop-web-d18-a1'), managed: { class: 'serverdock' } }, { id: hex(71), name: 'bridge', driver: 'bridge', used_by: used(), managed: { class: 'foreign' } }],
			containers_info: { total: 10 }, images_info: { total: 9 }, volumes_info: { total: 2 }, networks_info: { total: 2 }, cleanup: { containers: 1 }
		}),
		'updates.list': () => ({ services: [] }),
		'projects.networks': (b) => networksOf(b.project),
		'docker.networks': () => dockerNetworks(),
		// A test reads and changes nothing, so the demo answers it, by the same groups the page shows.
		'networks.test': (b) => {
			const together = b.from.project === b.to.project ? networksOf(b.from.project).networks.some((n) => [b.from.service, b.to.service].every((x) => n.members.some((m) => m.project === b.from.project && m.service === x))) || b.from.project !== 'shop' : networksOf(b.from.project).elsewhere.some((m) => m.project === b.to.project && m.service === b.to.service);
			const port = find(`${b.to.project}/${b.to.service}`)?.container_port ?? 8080;
			const name = b.from.project === b.to.project ? b.to.service : `${b.to.service}.${b.to.project}.internal`;
			return together ? { result: 'reached', name, port, ms: 2, through: b.from.project === 'shop' && b.to.service === 'db' ? 'database' : '' } : { result: 'not_found', name, port, ms: 3 };
		},
		'builds.list': () => ({ builds: [] }),
		'builds.settings_get': () => ({ image: 'moby/buildkit:v0.27', server_amd64: '', server_arm64: '', settings: { cache_mb: 2048, concurrency: 1, cpus_milli: 1000, memory_mb: 1024, timeout_s: 1800 } }),
		'github.status': () => ({ connected: false }),
		'git_tokens.list': () => ({ tokens: [{ name: 'deploy-key', host: 'github.com', username: 'example', has_token: true, used_by: 1, updated_at: ago(8 * DAY) }] }),
		'webhooks.get': (b) => ({ exists: false, service: b.service }),
		'registries.list': () => ({ registries: [{ host: 'ghcr.io', username: 'example', has_secret: true, allow_private: false, servers: [], updated_at: ago(15 * DAY) }] }),
		'notify.list': () => ({ channels: [{ name: 'team-chat', kind: 'telegram', enabled: true, has_secret: true, settings: { chat_id: '-100123' }, deploys: true, last_sent_at: ago(600), updated_at: ago(20 * DAY) }] }),
		'acme.get': () => ({ ca: 'letsencrypt', email: 'admin@example.com', email_set: true }),
		'certificates.list': () => ({ certificates: [] }),
		'housekeeping.status': () => ({ auto_cleanup: true, update_check: true, schedule: '30 3 * * *', last_run_ok: true, last_run_at: ago(380), last_run: 'Removed 2 old images.', auto_update: { due: 0, paused: 0, policies: 1 } }),
		'housekeeping.disk': () => ({ sampled_at: ago(1), complete: true, disk: { total_bytes: 160 * GIB, used_bytes: 63 * GIB, free_bytes: 97 * GIB, reserved_bytes: 0 }, rows: [['app_images_not_kept', 1.2], ['build_cache', 0.8], ['data', 0.4], ['backups', 0.2], ['app_images_kept', 4.6], ['app_volumes', 11], ['other_images', 2.1], ['other_images_unused', 0.3], ['other_volumes', 3.4], ['other_volumes_unused', 0], ['containers', 0.6], ['containers_stopped', 0.1], ['docker_build_cache', 0], ['docker_build_cache_reclaimable', 0], ['journal', 0.5]].map(([key, g]) => ({ key, bytes: Math.round(g * GIB) })), other: { bytes: 38 * GIB } }),
		'settings.summary': () => ({ security: { totp_on: true, passkeys: 1, recovery_codes_left: 8 }, sessions: { count: 2, others: 1 }, tokens: { active: 1, expiring_soon: 0 }, panel: { domain: 'panel.example.com', trusted: true }, https: { domains: 5, needs_action: 0 }, certificates: { count: 0, expiring: 0, expired: 0, unused: 0 }, notifications: { channels: 1, failing: 0, last_sent_at: ago(600) }, registries: { count: 1 }, builds: { github_app: false, git_tokens: 1 }, backups: { passphrase_set: true, daily_on: true, last_at: ago(300), last_outcome: 'ok', stale: false }, updates: { running: version, newer: false }, housekeeping: { last_at: ago(380), last_outcome: 'ok', disk_pct: 39 } }),
		'auth.session_info': () => ({ username: 'admin', public_id: 'demo', recovery_codes_left: 8, admin_created_at: ago(90 * DAY), admin_created_from: '203.0.113.7', abs_expires_at: ahead(20), idle_expires_at: ahead(1), mfa_fresh_until: ahead(1), notice: {} }),
		'auth.sessions_list': () => ({ sessions: [{ public_id: 'demo', created_at: ago(125), last_seen_at: ago(0), ip_key: '203.0.113.7', user_agent: 'Chrome on macOS', current: true }, { public_id: 'demo-2', created_at: ago(3 * DAY), last_seen_at: ago(900), ip_key: '203.0.113.9', user_agent: 'Safari on iPhone', current: false }] }),
		'auth.passkeys_list': () => ({ available: true, panel_domain: 'panel.example.com', passkeys: [{ id: 1, name: 'Laptop', created_at: ago(30 * DAY), last_used_at: ago(125), rp_id: 'panel.example.com', credential_hint: 'demo', transports: ['internal'], backup_eligible: true, usable_here: true }] }),
		'tokens.list': () => ({ tokens: [{ id: 1, name: 'ci', prefix: 'sd_demo', scope: 'deploy', created_at: ago(30 * DAY), expires_at: ahead(60), last_used_at: ago(42), revoked: false }] }),
		'logs.live': (b) => ({ ready: true, service: b.service }),
		'logs.search': (b) => {
			const ref = b.services?.[0] ?? 'shop/web';
			const start = Date.parse(b.since ?? b.until ?? ago(10));
			const end = b.until ? Date.parse(b.until) : start + 60_000;
			const at = (i) => new Date(Math.min(start + i * 7000, end - 1000)).toISOString();
			const lines = ['GET /healthz 200 1ms', 'GET /products 200 22ms', 'POST /import 202 8ms', 'import: 40000 rows read', 'warning: import holds 231 MB', 'import: 90000 rows read'];
			const timed = !!(b.since || b.until);
			const matches = timed ? lines.map((line, i) => ({ service: ref, line, time: at(i) })) : [];
			return { matches, services: [{ service: ref, searched: matches.length }], truncated: false };
		}
	};
	// The networks of the demo: shop keeps its database apart from the website, the worker has no way
	// out, and a network "reports" lets blog/site read shop's database. Every other project is as
	// ServerDock makes it.
	const member = (project, ...services) => services.map((service) => ({ project, service }));
	function networksOf(project) {
		const shop = project === 'shop';
		const services = SERVICES.filter((s) => s.project === project).map((s) => {
			const database = shop && s.name === 'db';
			const offline = shop && (s.name === 'db' || s.name === 'worker');
			return { name: s.name, kind: database ? 'database' : 'app', port: s.container_port ?? 0, no_internet: offline, internet: offline ? 'no' : 'yes', pending: false, public: (s.domains ?? []).map((d) => d.name), warnings: [] };
		});
		const shared = { id: 3, name: 'reports', shared: true, members: [...member('shop', 'db'), ...member('blog', 'site')], foreign: [] };
		const own = [
			{ id: 1, name: 'app', shared: false, members: member('shop', 'web', 'api', 'worker'), foreign: [] },
			{ id: 2, name: 'database', shared: false, members: member('shop', 'api', 'worker', 'db'), foreign: [] }
		];
		return {
			project, server: '', preview: false, preset: shop ? 'database' : 'open', services,
			networks: shop ? [...own, shared] : [shared],
			elsewhere: shop ? member('blog', 'site') : project === 'blog' ? member('shop', 'db') : []
		};
	}
	function dockerNetworks() {
		const app = 'serverdock-demo0000';
		return {
			networks: [
				{ docker_name: app, kind: 'web', members: member('shop', 'web', 'api') },
				{ docker_name: `${app}-off`, kind: 'web_off', members: member('shop', 'db', 'worker') },
				{ docker_name: `${app}-p2`, kind: 'project', project: 'blog', subnet: '10.90.0.0/25', members: member('blog', 'site', 'cache') },
				{ docker_name: `${app}-n1`, kind: 'own', id: 1, name: 'app', project: 'shop', subnet: '10.90.1.0/25', members: member('shop', 'web', 'api', 'worker') },
				{ docker_name: `${app}-n2`, kind: 'own', id: 2, name: 'database', project: 'shop', subnet: '10.90.1.128/25', members: member('shop', 'api', 'worker', 'db') },
				{ docker_name: `${app}-n3`, kind: 'shared', id: 3, name: 'reports', subnet: '10.90.2.0/25', members: [...member('shop', 'db'), ...member('blog', 'site')] }
			],
			services: SERVICES.filter((s) => s.active_deploy).map((s) => ({ project: s.project, service: s.name }))
		};
	}
	const LOG = ['GET /healthz 200 1ms', 'GET / 200 14ms', 'GET /products 200 22ms', 'POST /cart 201 31ms', 'cache hit products:list', 'GET /products/42 200 18ms'];

	return { READS, SERVICES, DOMAINS, deploysOf, find, ago, ahead, now };
}
