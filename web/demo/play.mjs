// What the playing buttons of the public demo do. There are no timers: a play has a start and an end, and every request
// first settles what is over and then shows how far the rest has got. A reload starts the sample data anew.
const DEPLOY_MS = 8000;
const RESTART_MS = 5000;
const POWER_MS = 4000;
const JOB_MS = 5000;
const UPDATE_MS = 10_000;
/** For the actions the dashboard waits for: the answer itself comes after this. */
const WAIT_MS = 3000;
const LOG = ['Pulling the image', 'Starting the new version', 'Health check passed', 'Traffic switched to the new version', 'Old version stopped'];

export function createPlays(data, reads) {
	const { SERVICES, deploysOf, find, ago, now } = data;
	const MIB = 1024 ** 2;
	let pending = [];
	let job;
	let nextJob = 40;
	let upgrade;
	let upgraded = false;
	const freed = { images: false, containers: false, cache: false, logs: false, packages: false };
	let freedBytes = 0;
	const activity = [];
	// When each played deploy started, and how long it takes.
	const played = new WeakMap();
	const iso = () => new Date(now()).toISOString();

	const after = (ms, done) => pending.push({ at: now() + ms, done });
	function settle() {
		const due = pending.filter((p) => now() >= p.at);
		pending = pending.filter((p) => now() < p.at);
		for (const p of due) p.done();
	}

	const ok = (body, delay) => ({ status: 200, body: { data: body, audit: 'not_audited' }, ...(delay ? { delay } : {}) });
	const busy = (message) => ({ status: 409, body: { error: { code: 'conflict', message } } });
	const record = (kind, subject, more = {}) => {
		const item = { kind, at: iso(), by: 'you', result: 'ok', subject, ...more };
		activity.unshift(item);
		return item;
	};

	/** One deploy of a service, from queued to live. */
	function deploy(s, number, ms = DEPLOY_MS) {
		const history = deploysOf(s);
		const d = { number, kind: 'deploy', status: 'running', stage: 'pull', image_ref: s.image_ref, strategy: s.strategy, active: false, was_live: false, image_removed: false, log_kept: true, triggered_by: 'user', created_at: iso(), finished_at: undefined };
		played.set(d, { at: now(), ms });
		s.history = [d, ...history.filter((x) => x.number !== number)];
		s.last_deploy = { number, kind: 'deploy', status: 'running', image_ref: s.image_ref, created_at: d.created_at };
		const item = record('deploy', s.service, { number, status: 'running', deploy_kind: 'deploy', active_number: s.active_deploy });
		after(ms, () => {
			for (const x of s.history) x.active = false;
			Object.assign(d, { status: 'succeeded', stage: 'done', active: true, was_live: true, finished_at: iso() });
			Object.assign(s.last_deploy, { status: 'succeeded', finished_at: d.finished_at });
			Object.assign(s, { state: 'running', active_deploy: number, stop: undefined, updated_at: d.finished_at });
			Object.assign(item, { status: 'succeeded', active_number: number });
		});
		return d;
	}

	/** One job on the server, as host.jobs_status and host.updates_status show it. */
	function startJob(name, unit, ms, done) {
		const mine = { id: ++nextJob, job: name, unit, at: now(), ms };
		job = mine;
		after(ms, () => {
			done?.();
		});
		return mine;
	}
	const jobNow = () => {
		if (!job) return undefined;
		const t = now() - job.at;
		const state = t < 800 ? 'queued' : t < job.ms ? 'running' : 'succeeded';
		return { id: job.id, job: job.job, unit: job.unit, state, outcome: state === 'succeeded' ? 'succeeded' : 'running' };
	};
	const jobRuns = () => job && now() - job.at < job.ms;

	// The shop's API is in the middle of a deploy when the demo opens, as in the sample data: it ends by itself.
	const api = find('shop/api');
	deploy(api, api.last_deploy.number, DEPLOY_MS);
	activity.length = 0;

	const PLANS = {
		'services.deploy': (b) => `Deploys ${b.service}.`,
		'services.redeploy': (b) => `Redeploys ${b.service}.`,
		'services.restart': (b) => `Restarts ${b.service}.`,
		'services.stop': (b) => `Stops ${b.service}.`,
		'services.start': (b) => `Starts ${b.service}.`,
		'services.lock_deploys': (b) => `Locks the deploys of ${b.service}.`,
		'services.unlock_deploys': (b) => `Lifts the lock of ${b.service}.`,
		'host.service_control': (b) => `Runs ${b.op} on ${b.unit}.`,
		'host.service_control_important': (b) => `Runs ${b.op} on ${b.unit}.`,
		'host.updates_upgrade': () => 'Installs the waiting updates.',
		'cleanup.run': () => 'Removes the images that no kept version uses.',
		'docker.prune': () => 'Removes the chosen stopped containers.',
		'builds.clear_cache': () => 'Clears the build cache.',
		'host.disk_clean_logs': () => 'Removes system logs older than 14 days.',
		'host.disk_clean_packages': () => 'Removes downloaded update files.'
	};

	const RUN = {
		'services.deploy': (b) => queueDeploy(b),
		'services.redeploy': (b) => queueDeploy(b),
		'services.restart': (b) => {
			const s = find(b.service);
			if (s.state !== 'running' || s.restart) return busy('The app is not running, or a restart of it is already on its way.');
			s.restart = { container: 1, of: 1 };
			s.last_restart = undefined;
			after(RESTART_MS, () => {
				s.restart = undefined;
				s.last_restart = { state: 'succeeded' };
				record('service_restarted', s.service);
			});
			return ok({ service: s.service, job: ++nextJob, status: 'queued' });
		},
		'services.stop': (b) => power(find(b.service), 'stopping', 'stopped', 'service_stopped'),
		'services.start': (b) => power(find(b.service), 'starting', 'running', 'service_started'),
		'services.lock_deploys': (b) => {
			const out = reads['services.lock_deploys'](b);
			record('deploys_locked', b.service);
			return ok(out);
		},
		'services.unlock_deploys': (b) => {
			const out = reads['services.unlock_deploys'](b);
			record('deploys_unlocked', b.service);
			return ok(out);
		},
		'host.service_control': (b) => control(b),
		'host.service_control_important': (b) => control(b),
		'host.updates_upgrade': () => {
			if (upgraded || upgrade) return busy('No update is waiting.');
			if (jobRuns()) return busy('Another job runs on the server.');
			const count = reads['host.updates_status']().pending;
			upgrade = { at: now(), started_at: iso(), count };
			const j = startJob('updates_upgrade', undefined, UPDATE_MS, () => {
				upgraded = true;
				upgrade.finished_at = iso();
			});
			return ok({ job: j.id, kind: 'upgrade', status: 'queued' });
		},
		'cleanup.run': () => {
			const before = reads['cleanup.preview']();
			freed.images = true;
			freedBytes += before.images_bytes;
			return ok({ ...before, summary: `Removed ${before.images.length} old images.` }, WAIT_MS);
		},
		'docker.prune': (b) => {
			if (b.kind !== 'containers') return { status: 409, body: { error: { code: 'demo', message: 'This is the demo: nothing was changed.' } } };
			freed.containers = true;
			freedBytes += 24 * MIB;
			const refs = (b.items ?? []).map((i) => String(i.ref));
			return ok({ kind: b.kind, removed: refs.length, kept: 0, not_tried: 0, outcomes: refs.map((ref) => ({ ref, status: 'removed' })), summary: `Removed ${refs.length} stopped container.`, space_reclaimed: 24 * MIB }, WAIT_MS);
		},
		'builds.clear_cache': () => {
			freed.cache = true;
			return ok({ removed: true, summary: 'The build cache was cleared.', was_bytes: 819 * MIB }, WAIT_MS);
		},
		'host.disk_clean_logs': () => clean('disk_clean_logs', 'logs', 512 * MIB),
		'host.disk_clean_packages': () => clean('disk_clean_packages', 'packages', 184 * MIB)
	};

	function queueDeploy(b) {
		const s = find(b.service);
		if (s.lock) return busy('the service is locked');
		if (s.last_deploy?.status === 'running') return busy(`Deploy #${s.last_deploy.number} is still running.`);
		const d = deploy(s, (s.last_deploy?.number ?? 0) + 1);
		return ok({ service: s.service, deploy: d.number, job: ++nextJob, status: 'queued' });
	}
	function power(s, during, then, kind) {
		if (s.state === 'stopping' || s.state === 'starting' || s.state === then) return busy(`The app is already ${s.state}.`);
		s.state = during;
		s.stop = during === 'stopping' ? { at: iso() } : undefined;
		after(POWER_MS, () => {
			s.state = then;
			record(kind, s.service);
		});
		return ok({ service: s.service, job: ++nextJob, status: 'queued' });
	}
	function control(b) {
		const unit = reads['host.services']().services.find((u) => u.name === b.unit);
		if (!unit) return { status: 404, body: { error: { code: 'not_found', message: 'Not found.' } } };
		if (!['start', 'stop', 'restart'].includes(b.op)) return { status: 409, body: { error: { code: 'demo', message: 'This is the demo: nothing was changed.' } } };
		if (jobRuns()) return busy('Another job runs on the server.');
		const j = startJob('service_control', unit.name, JOB_MS, () => {
			Object.assign(unit, b.op === 'stop' ? { active: 'inactive', sub: 'dead' } : { active: 'active', sub: 'running' });
		});
		return ok({ job: j.id, status: 'queued' });
	}
	function clean(name, what, bytes) {
		if (jobRuns()) return busy('Another job runs on the server.');
		const j = startJob(name, undefined, JOB_MS, () => {
			freed[what] = true;
			freedBytes += bytes;
		});
		return ok({ job: j.id, status: 'queued' });
	}

	// The reads that show what was played.
	const wrap = (name, change) => {
		const read = reads[name];
		reads[name] = (b) => change(read(b), b);
	};
	wrap('host.jobs_status', (r) => ({ ...r, job: jobNow() }));
	wrap('activity.recent', (r) => ({ ...r, items: [...activity, ...r.items] }));
	wrap('deploys.get', (r, b) => {
		const d = deploysOf(find(b.service)).find((x) => x.number === b.number);
		const run = d && played.get(d);
		if (!run || d.status !== 'running') return r;
		const at = Math.min(r.stages.length - 1, Math.floor(((now() - run.at) / run.ms) * r.stages.length));
		d.stage = r.stages[at].stage;
		return { ...r, deploy: d, stages: r.stages.map((x, i) => ({ stage: x.stage, state: i < at ? 'ok' : i > at ? 'pending' : 'running', ...(i <= at ? { started_at: d.created_at } : {}), ...(i < at ? { finished_at: d.created_at } : {}) })) };
	});
	wrap('deploys.log', (r, b) => {
		const d = deploysOf(find(b.service)).find((x) => x.number === b.number);
		const run = d && played.get(d);
		if (!run) return r;
		const lines = d.status === 'running' ? Math.max(1, Math.ceil(((now() - run.at) / run.ms) * LOG.length)) : LOG.length;
		return { ...r, text: `${LOG.slice(0, lines).join('\n')}\n` };
	});
	wrap('host.updates_status', (r) => {
		const current = jobNow();
		const withJob = current?.job === 'updates_upgrade' ? { ...r, job: { id: current.id, state: current.state } } : r;
		if (!upgrade) return withJob;
		const run = { kind: 'upgrade', seq: 8, interrupted: false, started_at: upgrade.started_at };
		if (!upgraded) return { ...withJob, run: { ...run, state: 'running', message: `Installing ${upgrade.count} packages.` } };
		return { ...withJob, pending: 0, security: 0, last_check_at: upgrade.finished_at, run: { ...run, state: 'succeeded', finished_at: upgrade.finished_at, message: `${upgrade.count} packages were installed. No restart ran: this is the demo.` } };
	});
	wrap('host.updates_log', (r) => {
		if (!upgrade) return r;
		const lines = ['Reading the package lists', 'Unpacking the new versions', 'Setting up the new versions', 'Done'];
		const shown = upgraded ? lines.length : Math.max(1, Math.ceil(((now() - upgrade.at) / UPDATE_MS) * (lines.length - 1)));
		return { seq: 8, running: !upgraded, cut: false, text: `${lines.slice(0, shown).join('\n')}\n` };
	});
	wrap('host.updates_packages', (r) => (upgraded ? { ...r, packages: [], pending: 0, security: 0 } : r));
	wrap('host.check', (r) => (upgraded ? { ...r, lines: r.lines.map((l) => (l.id === 'security-updates' ? { id: l.id, group: l.group, title: l.title, state: 'ok', detail: 'No security update is waiting.' } : l)) } : r));
	wrap('cleanup.preview', (r) => (freed.images ? { ...r, images: [], images_bytes: 0, summary: 'There is no old image to remove.' } : r));
	wrap('docker.prune_preview', (r, b) => (freed.containers && b.kind === 'containers' ? { ...r, items: [] } : r));
	wrap('docker.inventory', (r) => (freed.containers ? { ...r, containers: r.containers.filter((c) => c.name !== 'old-proxy'), images: r.images.map((i) => (i.tags[0] === 'nginx:1.25' ? { ...i, used_by: { known: true, names: [] } } : i)), cleanup: { containers: 0 } } : r));
	wrap('host.server_settings', (r) => ({ ...r, journal_bytes: freed.logs ? 0 : r.journal_bytes, package_cache_bytes: freed.packages ? 0 : r.package_cache_bytes, disk_free_bytes: r.disk_free_bytes + freedBytes }));
	wrap('system.host', (r) => ({ ...r, disk_free_bytes: r.disk_free_bytes + freedBytes }));
	wrap('housekeeping.disk', (r) => {
		const gone = { app_images_not_kept: freed.images, build_cache: freed.cache, containers_stopped: freed.containers, journal: freed.logs };
		const bytes = r.rows.reduce((sum, row) => sum + (gone[row.key] ? row.bytes : 0), 0);
		return { ...r, disk: { ...r.disk, used_bytes: r.disk.used_bytes - bytes, free_bytes: r.disk.free_bytes + bytes }, rows: r.rows.map((row) => (gone[row.key] ? { ...row, bytes: 0 } : row)) };
	});
	// A list or a service says what is played, not the sample it started from.
	wrap('services.get', (r) => r && { ...r, history: undefined });
	wrap('services.list', (r) => ({ ...r, services: SERVICES.map((s) => ({ ...s, history: undefined })) }));

	return {
		settle,
		run(name, b, dry) {
			if (dry) return { status: 200, body: { plan: { summary: PLANS[name](b), steps: [] } } };
			return RUN[name](b);
		}
	};
}
