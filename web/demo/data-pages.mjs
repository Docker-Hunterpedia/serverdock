// The sample answers of the reads a page makes only when somebody opens a certain tab or presses a button that only
// looks. Made-up names and numbers, shaped as the API describes them (scripts/demo-types.test.mjs).
import { TEMPLATES } from './templates.mjs';

export function createPageReads({ SERVICES, DOMAINS, find, ago, ahead }) {
	const MIB = 1024 ** 2;
	const GIB = 1024 ** 3;
	const said = (code, heading, happened, todo) => ({ code, happened, heading, todo });
	const pooler = (b) => ({ applied: false, present: false, service: b.service, direct_holders: ['shop/api'], pooled_holders: [], direct_url: 'postgres://shop:***@db:5432/shop', update_available: false });
	const move = { id: 1, from: 'blog/site', from_server: 'local', from_was: 'running', to: 'blog/site', to_server: 'web1', to_was: 'none', mode: 'copy', state: 'done', step: '', bytes: 420 * MIB, created_at: ago(9000), up_at: ago(8996) };
	return {
		'access.check': () => ({ reasons: [], warnings: [], weakens: false }),
		'adopt.list': () => ({ adoptions: [] }),
		'adopt.plan': (b) => ({
			ready: true, project: b.project ?? 'analytics', source: 'containers', digest: 'demo', by_hand: [], not_carried: [],
			downtime: { copy_bytes: 0, limit_min: 10, text: 'The app is down for about a minute.' },
			services: (b.containers ?? []).map((c) => ({ container: c, container_id: c, name: c, adopted: true, running: true, changed_files: 0, image: 'example/analytics:2' }))
		}),
		'builds.get': (b) => ({ cancellable: false, build: { number: b.number, source: 'git', status: 'succeeded', stage: 'done', ref: 'main', commit: '4f2a9c1d', trigger: 'user', triggered_by: 'admin', created_at: ago(200), started_at: ago(200), finished_at: ago(197) } }),
		'builds.log': (b) => ({ kept: true, live: false, next: 3, truncated: false, text: b.after ? '' : '#1 load the Dockerfile\n#2 npm ci\n#3 export the image\n' }),
		'certificates.get': () => undefined,
		'certificates.inspect': () => ({ covers: ['shop.example.com'], sans: ['shop.example.com'], issuer: 'Example CA', not_before: ago(1440), not_after: ahead(89), sha256: 'AB:CD' }),
		'cf_analytics.lookup': () => ({ cut: false, empty: 'No event was found in this time.', events: [], from: ago(1440), to: ago(0), more: false, sampled: '', scope: 'zone' }),
		'ci.workflow': (b) => ({ service: b.service, exists: false, environment: `serverdock-${b.service.replace('/', '.')}`, file: `serverdock-${b.service.replace('/', '-')}.yml`, registry_credential: true, repository: 'ghcr.io/example/shop-web', secrets: ['SERVERDOCK_HOOK_URL', 'SERVERDOCK_HOOK_SECRET'], warnings: [], workflow: '# A sample workflow of the demo.\nname: deploy\n' }),
		'compose.check': () => ({ ok: true, digest: 'demo', env_files: [], notes: [], ports: [], problems: [], services: [{ service: 'web', image: 'nginx:1.27', exists: false, changes: [], container_port: 80 }] }),
		'databases.access_ca': () => ({ pem: '-----BEGIN CERTIFICATE-----\nDEMO\n-----END CERTIFICATE-----\n' }),
		'databases.pooler_get': pooler,
		'databases.upgrade_check': (b) => ({ service: b.service, from: '17', to: '18', image: 'postgres:18', facts: ['The data is copied into a new volume. The old one is kept.'], losses: [], problems: [] }),
		'dns.zones_list': () => ({ address: { ipv4: '203.0.113.20' }, pending_deletions: [], server_addresses: [{ server: 'local', ipv4: '203.0.113.20' }], zones: [{ zone: 'example.com', state: 'ok', records: 5, token_set: true, token_hint: 'demo', dns01_domains: [], checked_at: ago(30) }] }),
		'domains.check': (b) => ({ name: b.name, code: 'ok', stored: DOMAINS.some((d) => d.name === b.name), checked_at: ago(0), findings: [], message: said('ok', 'The name points here', 'It points to this server.', 'Nothing to do.'), server_addrs: ['203.0.113.20'] }),
		'environments.diff': (b) => ({ from: b.from, to: b.to, services: [], services_only_in_from: [], services_only_in_to: [] }),
		'explorer.tables': (b) => ({ enabled: true, engine: b.service === 'blog/cache' ? 'redis' : 'postgres', tables: [['customers', 128], ['orders', 2410], ['products', 64]].map(([name, estimate]) => ({ schema: 'public', name, kind: 'table', estimate, openable: true })) }),
		'explorer.rows': (b) => ({
			columns: [{ name: 'id', type: 'integer', key: true }, { name: 'name', type: 'text', key: false }], estimate: 3, offset: b.offset ?? 0, more: false,
			rows: ['Example one', 'Example two', 'Example three'].map((text, i) => [{ kind: 'number', size: 1, text: String(i + 1) }, { kind: 'text', size: text.length, text }])
		}),
		'explorer.keys': () => ({ note: 'Sample keys of the demo.', keys: [{ id: 'cache:products', name: 'cache:products', type: 'string', ttl_ms: 300_000, binary: false }] }),
		'explorer.key': () => ({ value: { type: 'string', ttl_ms: 300_000, bytes: 12, count: 1, items: [], value: { kind: 'text', size: 12, text: 'sample value' } } }),
		'guard.bans': () => ({ bans: [], ranges: [] }),
		// One app of each kind, so that the list shows what it can say: on, watching, off, and one under attack.
		'guard.overview': () => ({ apps: SERVICES.filter((s) => s.domains.length).map((s, i) => ({ service: s.service, status: { state: ['enforcing', 'watching', 'off', 'enforcing'][i % 4] }, ...(i % 4 === 3 ? { attack_until: new Date(Date.now() + 36e5).toISOString() } : {}) })), log_mb: 12, member_addresses: false, rules_status: { state: 'applied' }, rules_version: 1, servers_behind: [] }),
		'image_hooks.get': (b) => ({ service: b.service, exists: false, registry_credential: true, repository: 'ghcr.io/example/shop-web' }),
		'internal_ca.get': () => ({ cas: [] }),
		'members.list': () => ({ invitations: [], people: [{ id: 1, username: 'admin', role: 'admin', joined: ago(90 * 1440), last_seen_at: ago(0), sessions: 2, tokens: 1, passkeys: 1, auto_updates: 1 }] }),
		'moves.list': () => ({ moves: [move] }),
		'moves.get': (b) => (b.move === 1 ? move : undefined),
		'moves.plan': (b) => ({
			ready: true, can_copy: true, can_keep_name: false, service: b.service, project: b.service.split('/')[0], from: 'local', to: b.server, image: find(b.service).image_ref, plan: 'demo', outage: 'The app is down for about a minute.',
			blocks: [], covered_names: [], domains: [], files: 0, secrets: 0, variables: 2, volumes: [], stays: [], ticks: []
		}),
		'moves.back_plan': () => ({ ready: false, blocks: ['This app was not moved.'], covered_names: [], domains: [], notes: [], ticks: [] }),
		'netdata.status': () => ({ items: [{ kind: 'country', auto: true, present: true, fetched_at: 1796094000, entries: 412000, list_date: '2026-12', source: { name: 'DB-IP', url: 'https://db-ip.com/', licence: 'CC BY 4.0' }, servers: [{ server: 'local', state: 'current' }] }] }),
		'ports.activity': () => ({ active: 0, counts: {}, dropped: 0, last: [] }),
		'previews.compose_diff': (b) => ({ available: false, project: b.project, number: b.number, message: 'This preview was not made from a Compose file.' }),
		'projects.variables_reveal': (b) => ({ project: b.project, scope: b.scope, version: 1, variables: [{ name: 'LOG_LEVEL', value: 'info' }] }),
		'push.devices': () => ({ public_key: `B${'A'.repeat(86)}`, devices: [{ id: 'demo', label: 'Phone', provider: 'Apple', show_names: true, created_at: ago(20 * 1440), last_ok_at: ago(600) }] }),
		'requests.search': (b) => ({
			service: b.service, addresses: true, done: true, disk_lines: 3, examined: 3, limited_lines: 0, logging: 'all',
			lines: [['GET', '/', 200, 14], ['GET', '/products', 200, 22], ['POST', '/cart', 201, 31]].map(([method, path, status, ms], i) => ({ id: `demo-${i}`, time: ago(i + 1), method, path, status, duration_ms: ms, bytes: 2048, via: 'proxy', address: '203.0.113.7' }))
		}),
		'requests.trace': (b) => ({ id: b.id, at: ago(1), notes: ['Sample of the demo.'], output: [] }),
		'services.delete_result': () => ({ service: 'shop/web', state: 'succeeded', finished_at: ago(0), volumes: [] }),
		'services.env_reveal': (b) => ({ service: b.service, name: b.name, version: 3, value: 'sample-value-of-the-demo' }),
		'services.file_reveal': (b) => ({ service: b.service, path: b.path, version: 2, content: 'A sample file of the demo.\n' }),
		'templates.list': () => ({ installed: [], templates: TEMPLATES }),
		'templates.get': (b) => {
			const t = TEMPLATES.find((x) => x.id === b.template);
			return t && { ...t, first_account: { kind: 'first_visit', note: 'The first person to open the app makes the account.' }, images: [{ service: 'app', image: `example/${t.id}:${t.app_version}` }], web: { service: 'app', port: 8080 }, volumes: ['data'] };
		},
		'templates.status': () => undefined,
		'templates.update_check': () => undefined,
		'tunnel.status': (b) => ({ server: b.server ?? 'local', exists: false, domains: [], warning: 'Traffic of the domains you move to the tunnel passes through Cloudflare.', remove_warning: 'Domains on the tunnel stop answering until they point to the server again.' }),
		'volumes.backups': (b) => ({ service: b.service, volume: b.volume, backups: [{ id: 3, kind: 'scheduled', mode: 'stopped', state: 'succeeded', started_at: ago(400), finished_at: ago(399), stored_bytes: 2 * GIB }] })
	};
}
