// The answers of the public demo (web/demo/): what is refused, what plays and how it ends, and that `npm run demo` still
// answers as it did. The clock is the test's.
import assert from 'node:assert/strict';
import { test } from 'node:test';
import { createDemo, NO_SAMPLE, NO_TERMINAL, NOTHING_CHANGED } from '../demo/answer.mjs';
import { fakeWebSocket, SAMPLE_OUTPUT } from '../demo/sockets.mjs';

function demoAt(opts = {}) {
	let t = Date.parse('2027-01-02T12:00:00Z');
	const demo = createDemo({ version: '9.8.7', now: () => t, ...opts });
	const ask = (name, body = {}, headers = {}) => demo.answer('POST', `/api/v1/actions/${name}`, headers, body);
	return { demo, ask, data: (name, body) => ask(name, body).body.data, pass: (ms) => (t += ms) };
}
const words = (out) => out.body.error?.message;
const web = { service: 'shop/web' };

test('signed in, set up, and the version is the one asked for', () => {
	const { demo, data } = demoAt();
	assert.equal(demo.answer('GET', '/api/v1/auth/session').body.user.username, 'admin');
	assert.equal(demo.answer('GET', '/api/v1/setup/status').body.setup_required, false);
	assert.equal(demo.answer('POST', '/api/v1/auth/logout').status, 200);
	assert.equal(data('system.info').version, '9.8.7');
	assert.equal(data('system.maintenance').update.newer, false);
});

test('every change that does not play is refused, and changes nothing', () => {
	const { demo, ask, data } = demoAt();
	for (const name of ['services.delete', 'host.ssh_key_remove', 'host.reboot', 'system.update', 'host.firewall_set', 'tokens.create']) assert.equal(words(ask(name, web)), NOTHING_CHANGED, name);
	for (const name of ['terminal.open', 'terminal.open_host', 'host.terminal_on']) assert.equal(words(ask(name, web)), NO_TERMINAL, name);
	for (const path of ['/api/v1/join/begin', '/api/v1/setup/complete', '/api/v1/reset/begin', '/api/v1/auth/login']) assert.equal(words(demo.answer('POST', path, {}, {})), NOTHING_CHANGED, path);
	assert.equal(data('services.get', web).state, 'running');
});

test('a read without a sample says so, and never that nothing was changed', () => {
	const { ask } = demoAt();
	assert.equal(words(ask('something.new')), NO_SAMPLE);
	assert.equal(words(ask('constructor')), NO_SAMPLE);
});

test('a service, project or server the demo does not have is a 404, and nothing throws', () => {
	for (const local of [false, true]) {
		const { demo, ask } = demoAt({ local });
		for (const [name, body] of [
			['services.get', { service: 'no/such' }],
			['deploys.list', { service: 'no/such' }],
			['deploys.get', { service: 'internal/reports', number: 1 }],
			['services.versions', { service: 'no/such' }],
			['projects.networks', { project: 'no-such' }],
			['servers.get', { name: 'no-such' }]
		]) {
			const out = ask(name, body);
			assert.equal(out.status, 404, `${name} (local: ${local})`);
			assert.equal(out.body.error.code, 'not_found');
		}
		assert.equal(demo.answer('POST', '/api/v1/actions/services.get', {}, null).status < 600, true);
	}
});

test('a deploy plays through its steps to live, and a new start forgets it', () => {
	const { ask, data, pass } = demoAt();
	const queued = data('services.deploy', web);
	assert.equal(queued.deploy, 19);
	assert.equal(ask('services.redeploy', web).status, 409);
	const seen = [];
	for (let i = 0; i < 4; i++) {
		seen.push(data('deploys.get', { ...web, number: 19 }).deploy.stage);
		pass(1900);
	}
	assert.deepEqual([...new Set(seen)].length, 4, `the steps move on: ${seen}`);
	assert.equal(data('services.get', web).active_deploy, 18);
	assert.equal(data('activity.recent').items[0].status, 'running');
	pass(1000);
	const d = data('deploys.get', { ...web, number: 19 });
	assert.equal(d.deploy.status, 'succeeded');
	assert.ok(d.stages.every((s) => s.state === 'ok'));
	assert.equal(data('services.get', web).active_deploy, 19);
	assert.equal(data('deploys.list', web).deploys.filter((x) => x.active).length, 1);
	assert.equal(data('activity.recent').items[0].status, 'succeeded');
	assert.match(data('services.runtime', web).containers[0].name, /-d19-/);
	assert.equal(demoAt().data('services.get', web).active_deploy, 18);
});

test('a dry run says the plan and plays nothing', () => {
	const { ask, data, pass } = demoAt();
	const out = ask('services.deploy', web, { 'SD-Dry-Run': '1' });
	assert.equal(out.body.plan.summary, 'Deploys shop/web.');
	pass(60_000);
	assert.equal(data('services.get', web).last_deploy.number, 18);
});

test('restart, stop and start play', () => {
	const { ask, data, pass } = demoAt();
	assert.equal(data('services.restart', web).status, 'queued');
	assert.ok(data('services.get', web).restart);
	pass(6000);
	assert.equal(data('services.get', web).last_restart.state, 'succeeded');
	data('services.stop', web);
	assert.equal(data('services.get', web).state, 'stopping');
	assert.equal(ask('services.stop', web).status, 409);
	pass(5000);
	assert.equal(data('services.get', web).state, 'stopped');
	data('services.start', web);
	pass(5000);
	assert.equal(data('services.get', web).state, 'running');
});

test('a system service restarts through a job, and an update ends without a restart of the server', () => {
	const { ask, data, pass } = demoAt();
	const unit = () => data('host.services').services.find((u) => u.name === 'nightly-report.service');
	const { job } = data('host.service_control', { unit: 'nightly-report.service', op: 'restart' });
	assert.equal(data('host.jobs_status').job.state, 'queued');
	assert.equal(ask('host.updates_upgrade', { list_sha256: 'demo' }).status, 409);
	pass(6000);
	assert.equal(data('host.jobs_status').job.id, job);
	assert.equal(unit().active, 'active');

	data('host.updates_upgrade', { list_sha256: 'demo' });
	pass(3000);
	assert.equal(data('host.updates_status').run.state, 'running');
	assert.equal(data('host.updates_log').running, true);
	pass(8000);
	const status = data('host.updates_status');
	assert.equal(status.run.state, 'succeeded');
	assert.match(status.run.message, /No restart ran/);
	assert.equal(status.pending, 0);
	assert.equal(data('host.updates_packages').packages.length, 0);
});

test('freeing space follows in the lists and the numbers', () => {
	const { ask, data, pass } = demoAt();
	const free = () => data('system.host').disk_free_bytes;
	const before = free();
	assert.ok(ask('cleanup.run').delay >= 3000);
	assert.equal(data('cleanup.preview').images.length, 0);
	data('docker.prune', { kind: 'containers', items: [{ ref: 'demo', fingerprint: 'demo' }] });
	assert.equal(data('docker.prune_preview', { kind: 'containers' }).items.length, 0);
	data('host.disk_clean_logs');
	pass(6000);
	assert.equal(data('host.server_settings').journal_bytes, 0);
	assert.ok(free() > before);
});

test('`npm run demo` answers as before: jobs pretend, and the rest is refused', () => {
	const { ask, data } = demoAt({ local: true });
	assert.equal(words(ask('services.deploy', web)), 'This is the demo with sample data: nothing was changed.');
	assert.equal(data('host.swap_make').status, 'queued');
	assert.equal(data('services.stop', web).status, 'queued');
});

test('a live log says it is a sample, and its timer ends with the page', () => {
	const timers = new Set();
	const queue = [];
	let visible = true;
	const Socket = fakeWebSocket({ visible: () => visible, setTimeout: (f) => queue.push(f), setInterval: (f) => (timers.add(f), f), clearInterval: (f) => timers.delete(f) });
	const lines = [];
	const s = new Socket('wss://demo/api/v1/services/shop/web/logs/live?tail=200');
	s.onmessage = (e) => lines.push(e.data);
	queue.splice(0).forEach((f) => f());
	timers.forEach((f) => f());
	assert.equal(lines[0], `${SAMPLE_OUTPUT}\n`);
	assert.equal(lines.length, 2);
	s.close(1000, 'closed by the page');
	assert.equal(timers.size, 0);

	for (const url of ['wss://demo/api/v1/terminals/x/attach', 'wss://demo/api/v1/services/shop/web/logs/live']) {
		visible = !url.includes('logs');
		const other = new Socket(url);
		let closed;
		other.onclose = (e) => (closed = e.code);
		queue.splice(0).forEach((f) => f());
		assert.equal(closed, 1000, url);
		assert.equal(timers.size, 0);
	}
});
