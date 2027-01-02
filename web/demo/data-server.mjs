// The demo's answers for the pages of the server: services, logs, settings, check and updates. Here a job only pretends:
// each one "runs" for three seconds, and no setting of a server changes (the firewall keeps its choice in memory). What
// the public demo lets play is decided in answer.mjs. No Node and no browser code: the public demo runs it in the page.
// `ufw` shows a server where ufw is on, to look at taking it over (`DEMO_UFW=1 npm run demo`).
export function createServerData({ now = Date.now, ufw: ufwOn = false } = {}) {
	const GIB = 1024 ** 3;
	const MIB = 1024 ** 2;
	const min = 60_000;
	const DAY = 1440;
	const ago = (m) => new Date(now() - m * min).toISOString();

	const unit = (name, description, active, sub, file_state, important = false, cuts_off = false) => ({ name: `${name}.service`, description, active, sub, file_state, important, cuts_off, can_start: true, can_stop: name !== 'serverdock', can_restart: true });
	const UNITS = [
		unit('serverdock', 'ServerDock control plane', 'active', 'running', 'enabled', true, true),
		unit('docker', 'Docker Application Container Engine', 'active', 'running', 'enabled', true, true),
		unit('containerd', 'containerd container runtime', 'active', 'running', 'enabled', true, true),
		unit('ssh', 'OpenBSD Secure Shell server', 'active', 'running', 'enabled', true),
		unit('cron', 'Regular background program processing daemon', 'active', 'running', 'enabled'),
		unit('nightly-report', 'Nightly report', 'failed', 'failed', 'disabled'),
		unit('rsyslog', 'System Logging Service', 'active', 'running', 'enabled'),
		unit('unattended-upgrades', 'Unattended Upgrades Shutdown', 'active', 'running', 'enabled'),
		unit('apt-daily', 'Daily apt download activities', 'inactive', 'dead', 'static'),
		unit('fstrim', 'Discard unused blocks', 'inactive', 'dead', 'static')
	];
	const LINES = [
		[42, 'serverdock', 6, 'Deploy 18 of shop/web started'],
		[41, 'serverdock', 6, 'Deploy 18 of shop/web is live'],
		[30, 'serverdock', 4, 'The certificate of shop.example.com ends in 21 days; renewal starts tonight'],
		[22, 'serverdock', 6, 'Health check of shop/web passed'],
		[14, 'serverdock', 3, 'Could not reach the backup target nightly: connection timed out'],
		[13, 'serverdock', 6, 'The backup target nightly answers again'],
		[2, 'serverdock', 6, 'Signed in: admin']
	];
	const line = ([m, source, priority, text]) => ({ time: ago(m), source, priority, text });
	const NAMES = { serverdock: 'serverdock', docker: 'dockerd', signins: 'sshd', kernel: 'kernel' };
	const level = (l) => (l === 'error' ? 3 : l === 'warning' ? 4 : 7);
	function logs(b) {
		const source = b.source === 'service' ? String(b.unit).replace(/\.service$/, '') : NAMES[b.source];
		const q = (b.search ?? '').toLowerCase();
		const lines = LINES.map(([m, , p, t]) => line([m, source, p, source === 'serverdock' ? t : t.replace(/ServerDock/g, source)])).filter((l) => l.priority <= level(b.level) && l.text.toLowerCase().includes(q));
		return { lines, token: 'demo', truncated: false, persistent: true };
	}

	const KEY = (n) => `SHA256:${'nQ7rT2yB5mK9vL1xC4dF8gH0jP3sW6zAeUoIaSdFgHj'.slice(n)}${'nQ7rT2'.slice(0, n)}`;
	const PACKAGES = [
		{ name: 'libssl3t64', from: '3.0.13-0ubuntu3.4', to: '3.0.13-0ubuntu3.5', security: true },
		{ name: 'openssl', from: '3.0.13-0ubuntu3.4', to: '3.0.13-0ubuntu3.5', security: true },
		{ name: 'curl', from: '8.5.0-2ubuntu10.5', to: '8.5.0-2ubuntu10.6' },
		{ name: 'tzdata', from: '2026a-0ubuntu0.24.04', to: '2026b-0ubuntu0.24.04' }
	];
	const check = (id, group, title, state, detail, more = {}) => ({ id, group, title, state, detail, ...more });

	let job;
	let next = 40;
	function start(name, body) {
		job = { id: ++next, job: name.replace(/^host\./, ''), unit: body.unit, at: now() };
		return { job: job.id, status: 'queued' };
	}
	function jobNow() {
		if (!job) return undefined;
		const t = now() - job.at;
		const state = t < 1000 ? 'queued' : t < 3000 ? 'running' : 'succeeded';
		return { id: job.id, job: job.job, unit: job.unit, state, outcome: state === 'succeeded' ? 'succeeded' : 'running' };
	}
	const port = (proto, num, owner, name, reach, more = {}) => ({ proto, port: num, owner, name, reach, ...more });
	// The firewall's choice. Turning it on or changing it waits for Keep as on a real server, and
	// goes back by itself after a minute; nothing is changed anywhere.
	let ufw = ufwOn;
	let rule = { on: !ufw, ssh: 'everybody', addresses: [], keep: ['tcp/25'] };
	let change;
	const UFW = {
		seen: 'a'.repeat(64), keep: ['tcp/25'], addresses: [], closing: ['tcp/8080'], docker: false, blocked: [],
		ports: [{ port: 'tcp/22', everybody: false, from: ['203.0.113.0/24'] }, { port: 'tcp/80', everybody: true, from: [] }, { port: 'tcp/443', everybody: true, from: [] }, { port: 'tcp/9000', everybody: true, from: [] }],
		lost: ['ufw limit 2000/tcp']
	};
	const FIREWALL = () => {
		if (change && now() > change.until) change = undefined;
		const r = change?.rule ?? rule;
		const reach = (name, mine) => (!r.on || mine || r.keep.includes(name) ? 'open' : 'closed');
		const mine = (proto, num, owner, name, more = {}) => port(proto, num, owner, name, reach(`${proto}/${num}`, owner !== 'other'), more);
		return {
			state: change ? 'waiting' : rule.on ? 'on' : 'off', on: !change && rule.on, ssh: r.ssh, addresses: r.addresses, keep: r.keep, ssh_ports: [22], address: '198.51.100.7', warnings: ufw ? ['ufw is on.'] : [],
			...(ufw ? { ufw: UFW, blocker: 'other' } : {}),
			...(change ? { change_id: 'c'.repeat(32), seconds_left: Math.ceil((change.until - now()) / 1000), can_keep: true } : {}),
			ports: [
				port('tcp', 22, 'ssh', 'SSH', r.on && r.ssh === 'these' ? 'limited' : 'open'),
				mine('tcp', 25, 'other', 'master', { kept: r.keep.includes('tcp/25') }),
				mine('tcp', 80, 'serverdock', 'ServerDock'),
				mine('tcp', 443, 'serverdock', 'ServerDock'),
				mine('tcp', 6379, 'other', 'redis-server', { kept: r.keep.includes('tcp/6379') }),
				mine('tcp', 9000, 'serverdock', 'ServerDock', { app: { service: 'shop/api' } })
			],
			docker: [{ container: 'analytics', proto: 'tcp', port: 8123 }]
		};
	};
	function setFirewall(b) {
		const next = { on: !!b.on, ssh: b.ssh ?? 'everybody', addresses: b.addresses ?? [], keep: b.keep ?? [] };
		if (next.on) change = { rule: next, until: now() + 60_000, replace: !!b.replace_ufw };
		else [rule, change] = [next, undefined];
		return start('host.firewall_set', b);
	}
	const JOBS = ['host.service_control', 'host.service_control_important', 'host.disk_clean_logs', 'host.disk_clean_packages', 'host.timezone_set', 'host.swap_make', 'host.swap_remove', 'host.autoupdates_set', 'host.updates_set', 'host.folder_allow', 'host.folder_remove', 'host.ssh_key_add', 'host.ssh_key_remove', 'host.terminal_on', 'host.terminal_off', 'host.repair_serverdock', 'host.repair_packages'];

	return {
		'host.jobs_status': () => ({ state: 'on', can_enable: false, job: jobNow() }),
		'host.services': () => ({ more: false, services: UNITS }),
		'host.firewall': FIREWALL,
		'host.firewall_keep': () => ((rule = change?.rule ?? rule), (ufw &&= !change?.replace), (change = undefined), { done: true }),
		'host.firewall_back': () => ((change = undefined), { done: true }),
		'host.logs': logs,
		'host.logs_follow': () => ({ lines: Math.random() < 0.5 ? [line([0, 'serverdock', 6, 'Health check of shop/web passed'])] : [], token: 'demo', truncated: false, persistent: true }),
		'host.server_settings': () => ({
			read: true, time_zone: 'Europe/Berlin', time_zones: ['UTC', 'America/New_York', 'Asia/Dubai', 'Asia/Tokyo', 'Europe/Berlin', 'Europe/London'],
			swap: { active: false, leftover: false, other: [], supported: true, memory_bytes: 8 * GIB, free_bytes: 97 * GIB },
			auto_updates: { installed: true, on: true, security_only: true, by_hand: false, ours: true, masked_timers: [], origins: ['Ubuntu noble-security'], day: 'daily', hour: '3', reboot: false, docker_from_distribution: false },
			journal_bytes: 512 * MIB, package_cache_bytes: 184 * MIB, updates: 'on', disk_free_bytes: 97 * GIB, disk_full: false, clean_commands: [],
			terminal: { state: 'off' }, backup_folders: [{ path: '/mnt/backups' }]
		}),
		'host.ssh_keys': () => ({
			accounts: [
				{ name: 'deploy', sudo: true, can_become_root: true, keys: [{ fingerprint: KEY(0), name: 'laptop', type: 'ssh-ed25519', removable: true, last_used: ago(200) }, { fingerprint: KEY(3), name: 'office-pc', type: 'ssh-rsa', removable: true }] },
				{ name: 'root', root: true, can_become_root: true, keys: [] }
			],
			ssh: { changeable: true, password_login: 'off', accepts_passwords: 'off', other_server: false, pubkey_off: false, unsure: [], authorized_keys_files: ['.ssh/authorized_keys'], authorized_keys_command: false },
			protection: { state: 'ready', password: 'off', root: 'keys', root_now: 'keys', own_password: 'on', seen: 'demo', notice: '', refusals: { password_off: '', root_keys: '', root_off: '' }, provers: { password_off: [{ account: 'deploy', fingerprints: [KEY(0)] }], root_keys: [{ account: 'deploy', fingerprints: [KEY(0)] }], root_off: [{ account: 'deploy', fingerprints: [KEY(0)] }] }, listens: ['*:22'], configured: ['*:22'] }
		}),
		'host.ssh_wait': () => ({ mine: false, last_id: '', last_kept: false, password: 'off', root: 'keys', console_off: false }),
		'host.ssh_signins': () => ({ known: true, since: Math.floor(now() / 1000) - 7 * 86400, failed: 214, more: false, judged: true, top: [{ address: '203.0.113.77', count: 96 }, { address: '198.51.100.231', count: 61 }, { address: '2001:db8::5c', count: 22 }], guessed: [], keys: [], password_accounts: ['backup'], password_since: Math.floor(now() / 1000) - 30 * 86400 }),
		'host.check': () => ({
			at: ago(0), packages: 'ok', repair: { known: true, differs: [], foreign: [], blocked: false },
			lines: [
				check('files', 'serverdock', "ServerDock's own files", 'ok', 'Every file is as the signed release has it.'),
				check('running', 'serverdock', 'ServerDock is running', 'ok', 'The service runs and starts at boot.'),
				check('docker', 'docker', 'Docker', 'ok', 'Docker 29.7.2 answers.'),
				check('ports', 'network', 'Ports 80 and 443', 'ok', 'ServerDock listens on both.'),
				check('security-updates', 'security', 'Security updates', 'warning', '2 security updates are waiting.', { fix: { action: 'host.updates_upgrade', does: 'Installs the waiting updates.', code: true, input: { list_sha256: 'demo' } } }),
				check('ssh', 'security', 'SSH sign-in', 'ok', 'Only keys are accepted.'),
				check('disk-data', 'disk', 'Free space', 'ok', '97 GB are free.'),
				check('failed-service:nightly-report.service', 'disk', 'nightly-report.service', 'problem', 'nightly-report.service has failed.', { fix: { action: 'host.service_control', does: 'Restarts nightly-report.service.', code: false, input: { unit: 'nightly-report.service', op: 'restart' } } }),
				check('packages', 'server', "The server's packages", 'ok', 'No package is half installed.'),
				check('memory', 'server', 'Memory', 'ok', '8 GB, and no swap is needed.')
			]
		}),
		'host.updates_status': () => ({ state: 'on', hostname: 'demo-server', boot_id: 'demo', uptime_s: 9 * 86400, checked: true, last_check_at: ago(200), pending: PACKAGES.length, security: 2, docker: false, automatic: 'on', restart_needed: 'on', dpkg_interrupted: false, list_sha256: 'demo', run: { kind: 'upgrade', state: 'succeeded', interrupted: false, seq: 7, started_at: ago(6 * DAY), finished_at: ago(6 * DAY - 3), message: '6 packages were installed.' } }),
		'host.updates_packages': () => ({ at: ago(200), more: 0, packages: PACKAGES, pending: PACKAGES.length, security: 2 }),
		'host.updates_log': () => ({ seq: 7, running: false, cut: false, text: '' }),
		'terminal.list': () => ({ shell: { enabled: false }, terminals: [] }),
		'cleanup.preview': () => ({ images: [{ id: 'sha256:demo1', refs: ['ghcr.io/example/shop:v17'], size: 640 * MIB }, { id: 'sha256:demo2', refs: ['ghcr.io/example/blog:v3'], size: 590 * MIB }], images_bytes: 1230 * MIB, kept: 9, summary: '2 images can be removed.' }),
		'docker.prune_preview': (b) => ({ kind: b.kind, items: b.kind === 'containers' ? [{ ref: 'demo', fingerprint: 'demo', label: 'old-proxy', bytes: 24 * MIB, preselect: true }] : [], total: b.kind === 'containers' ? 1 : 0, sampled_at: ago(0) }),
		'docker.volume_sizes': () => ({ sampled_at: ago(0), volumes: [{ name: 'sd-shop-db-data', size: 9.4 * GIB, size_known: true }, { name: 'analytics_data', size: 3.4 * GIB, size_known: true }] }),
		...Object.fromEntries(JOBS.map((name) => [name, (b) => start(name, b)])),
		'host.firewall_set': setFirewall
	};
}
