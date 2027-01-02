import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { STORED_ONLY, TABLE_CODES, again, againCall, whyBuildFailed, whyFailed } from '../src/lib/whyfailed.ts';

// Every Go file that writes a code to deploys.reason_code or builds.reason_code (plan 0055, S1).
const GO_FILES = [
	'deploy/rundeploy.go', 'deploy/alloc.go', 'deploy/deploycommands.go', 'deploy/static.go', 'deploy/files.go',
	'deploy/stopfirst.go', 'deploy/projectnet.go', 'deploy/interrupted.go', 'deploy/buildrun.go', 'deploy/switch.go',
	'deploy/resync.go', 'deploy/autoupdate_record.go', 'jobs/store.go', 'jobs/build.go', 'build/builder.go', 'build/readconfig.go'
];
// Constants of those files that are not the code of a deploy or a build.
const NOT_DEPLOY_CODES = [];

function goCodes() {
	const found = new Set();
	for (const f of GO_FILES) {
		const src = readFileSync(new URL(`../../internal/${f}`, import.meta.url), 'utf8');
		// Constants named Code…, and any code still written as a literal.
		for (const re of [/\bCode[A-Za-z0-9]*\s*=\s*"([a-z0-9_]+)"/g, /\bcode: "([a-z0-9_]+)"/g, /\bfail\("([a-z0-9_]+)"/g, /reason_code = '([a-z0-9_]+)'/g]) {
			for (const m of src.matchAll(re)) found.add(m[1]);
		}
	}
	return [...found].filter((c) => !NOT_DEPLOY_CODES.includes(c));
}

const SECRET = 'hunter2-SECRET';
const service = { memory_mb: 512, server: 'local', active_deploy: 17, image_ref: 'registry.example.com/shop/api:2' };
const input = (code, over = {}) => ({
	project: 'shop', name: 'api', admin: true, newest: true, hostMB: 4096, limitMB: 512, service,
	deploy: { number: 18, kind: 'deploy', stage: 'health', reason_code: code, reason: `boom ${SECRET}`, image_ref: 'registry.example.com/shop/api:2' },
	...over
});

test('every code of the Go files is in the table or in the list "stored reason only"', () => {
	const codes = goCodes();
	for (const c of ['oom', 'health_timeout', 'interrupted', 'job_failed', 'image_gone', 'deploy_not_queued', 'build_oom']) assert.ok(codes.includes(c), `the scan should find ${c}`);
	assert.deepEqual(codes.filter((c) => !TABLE_CODES.includes(c) && !STORED_ONLY.includes(c)), []);
	assert.deepEqual(TABLE_CODES.filter((c) => STORED_ONLY.includes(c)), []);
});

test('the question never holds the reason, an image or a server name, for any code, deploys and builds', () => {
	for (const code of [...goCodes(), 'a_code_from_the_future', SECRET, undefined]) {
		const over = { service: { ...service, server: `${SECRET}-server`, image_ref: `${SECRET}:1`, git: { branch: SECRET } }, fileKeys: [SECRET], builds: [{ number: 9, status: 'running', ref: SECRET, commit: SECRET }] };
		for (const limitMB of [512, undefined]) {
			const q = whyFailed(input(code, { ...over, limitMB })).question;
			assert.ok(!q.includes(SECRET), `${code}: ${q}`);
			assert.match(q, /^My app shop\/api failed to deploy on ServerDock\. Deploy 18 stopped/);
			assert.match(q, /Do not change anything yet\.$/);
		}
		const b = whyBuildFailed({ project: 'shop', name: 'api', admin: true, server: `${SECRET}-server`, build: { number: 4, stage: 'build', reason_code: code, reason: SECRET, ref: SECRET, image_tag: SECRET } }).question;
		assert.ok(!b.includes(SECRET), `${code}: ${b}`);
		assert.match(b, /Build 4 stopped at "building"/);
	}
});

test('each code of the table has its own words; the others and unknown ones have fixed words and no sentence', () => {
	for (const code of TABLE_CODES) {
		const q = whyFailed(input(code)).question;
		assert.doesNotMatch(q, /did not recognise|tools report/, code);
	}
	for (const code of STORED_ONLY) {
		const w = whyFailed(input(code));
		assert.match(w.question, /for a reason that ServerDock's tools report/, code);
		assert.equal(w.text, undefined, code);
		assert.equal(w.fix, undefined, code);
	}
	const unknown = whyFailed(input('new_code'));
	assert.match(unknown.question, /for a reason ServerDock did not recognise/);
	assert.equal(unknown.text, undefined);
	assert.equal(
		whyFailed(input('oom')).question,
		'My app shop/api failed to deploy on ServerDock. Deploy 18 stopped at "Health check": the app reached its 512 MB memory limit. Use ServerDock\'s tools to see why the deploy failed and what changed since the last version that went live. If your access allows it, also read the log of deploy 18. Then tell me what to change. Do not change anything yet.'
	);
});

test('the fix of each code', () => {
	const fix = (code) => {
		const w = whyFailed(input(code));
		return [w.fix, w.links.map((l) => l.href)];
	};
	assert.deepEqual(fix('oom'), ['raise', []]);
	assert.equal(whyFailed(input('oom')).toMB, 1024);
	assert.deepEqual(fix('health_timeout'), [undefined, ['/services/shop/api#h-fields']]);
	assert.deepEqual(fix('exited'), [undefined, []]);
	assert.deepEqual(fix('wrong_arch'), [undefined, []]);
	assert.deepEqual(fix('pull_failed'), ['deploy', ['/settings/registries']]);
	for (const c of ['pull_stalled', 'timeout', 'interrupted', 'shutdown']) assert.deepEqual(fix(c), ['deploy', []], c);
	assert.deepEqual(fix('disk_full'), [undefined, ['/servers/local/disk']]);
	for (const c of ['env_lost', 'env_gone']) assert.deepEqual(fix(c), [undefined, ['/services/shop/api/environment']], c);
	for (const c of ['command_failed', 'command_timeout']) {
		assert.deepEqual(fix(c), [undefined, []], c);
		assert.deepEqual(whyFailed(input(c, { hasCommands: true })).links.map((l) => l.href), ['#cmds-title'], c);
	}
	for (const c of ['server_offline', 'server_disconnected', 'agent_too_old']) assert.deepEqual(fix(c), [undefined, ['/servers']], c);
	assert.deepEqual(whyFailed(input('oom', { limitMB: undefined })).links.map((l) => l.href), ['/servers/local']);
	// A page the person may not open is not linked.
	const member = whyFailed(input('health_timeout', { admin: false, open: () => false }));
	assert.deepEqual(member.links, []);
	assert.match(member.note, /administrator/);
});

test('raising the limit is offered only when it can work', () => {
	const cases = [
		[{ admin: false }, undefined, /An administrator can raise the limit/],
		[{ newest: false }, undefined, /under Resources on the app’s page/],
		[{ deploy: { number: 18, kind: 'rollback', reason_code: 'oom' } }, undefined, /under Resources on the app’s page/],
		[{ deploy: { number: 18, kind: 'auto_update', reason_code: 'oom' } }, undefined, /under Resources on the app’s page/],
		[{ deploy: { number: 18, kind: 'something_new', reason_code: 'oom' } }, undefined, /under Resources on the app’s page/],
		[{ service: { ...service, memory_mb: 2048 } }, 'deploy', /already higher: 2,048 MB/],
		[{ service: { ...service, memory_mb: undefined } }, 'deploy', /no memory limit now/],
		[{ service: { ...service, memory_mb: 256 } }, undefined, /changed since/],
		[{ fileKeys: ['app.memory'] }, undefined, /comes from serverdock\.toml/],
		[{ service: { ...service, server: 'eu-1' } }, undefined, /another server/],
		[{ service: { ...service, replicas: 2 } }, undefined, /more than one container/],
		[{ service: { ...service, processes: [{ name: 'worker' }] } }, undefined, /more than one container/],
		[{ hostMB: undefined }, undefined, /cannot read this server's memory/],
		[{ hostMB: 768 }, undefined, /cannot be raised to/],
		[{ service: undefined }, undefined, undefined],
		[{ noStart: true }, undefined, undefined]
	];
	for (const [over, fix, note] of cases) {
		const w = whyFailed(input('oom', over));
		assert.equal(w.fix, fix, JSON.stringify(over));
		if (note) assert.match(w.note, note, JSON.stringify(over));
	}
	assert.equal(whyFailed(input('oom', { hostMB: 1024 })).fix, 'raise');
});

test('which request runs the version that failed', () => {
	const call = (kind, over = {}) => againCall(input('timeout', { deploy: { number: 18, kind, image_ref: 'registry.example.com/shop/api:2' }, ...over }));
	assert.equal(call('deploy'), 'deploy');
	assert.equal(call('deploy', { service: { ...service, git: { branch: 'main' } }, builds: [{ number: 4, status: 'succeeded', deploy: 18, commit: 'c'.repeat(40), ref: 'main' }] }), 'git');
	assert.equal(call('redeploy'), 'redeploy');
	assert.equal(call('redeploy', { folder: true }), 'redeploy');
	assert.equal(call('redeploy', { service: { ...service, active_deploy: null } }), undefined);
	assert.equal(call('deploy', { folder: true }), undefined);
	assert.equal(call('deploy', { newest: false }), undefined);
	assert.equal(call('deploy', { newest: undefined }), undefined);
	assert.equal(call('deploy', { noStart: true }), undefined);
	for (const k of ['rollback', 'auto_update', 'something_new']) assert.equal(call(k), undefined, k);
	const rolled = whyFailed(input('timeout', { deploy: { number: 18, kind: 'rollback', reason_code: 'timeout' } }));
	assert.deepEqual(rolled.links.map((l) => l.href), ['/services/shop/api']);
});

test('builds: links only', () => {
	for (const code of ['build_oom', 'disk_full', 'token_lost', 'source_gone', 'build_failed', 'timeout']) {
		const w = whyBuildFailed({ project: 'shop', name: 'api', admin: true, build: { number: 4, reason_code: code } });
		assert.ok(w.text, code);
		assert.equal(w.fix, undefined, code);
	}
	assert.equal(whyBuildFailed({ project: 'shop', name: 'api', admin: true, build: { number: 4, reason_code: 'precheck' } }).text, undefined);
});

// ---- the code review: no button unless it runs the version that failed ----

const IMG = 'registry.example.com/shop/api:2';
const plain = (code, over = {}) => input(code, { deploy: { number: 18, kind: 'deploy', reason_code: code, image_ref: IMG }, service: { ...service, image_ref: IMG }, ...over });
const GIT = { ...service, git: { branch: 'main' } };
const made = { number: 4, status: 'succeeded', deploy: 18, commit: 'c'.repeat(40), ref: 'main', source: 'git' };

test('1: a deploy that changes data has no button and no raise', () => {
	for (const code of ['timeout', 'oom', 'pull_failed']) {
		const w = whyFailed(plain(code, { changesData: true, deploy: { number: 18, kind: 'redeploy', reason_code: code } }));
		assert.equal(w.fix, undefined, code);
		assert.match(w.note, /changed the app's data.*where it was started/, code);
	}
});

test('2: a limit that serverdock.toml set is changed there, whatever the panel says', () => {
	for (const memory_mb of [1024, undefined, 512]) {
		const w = whyFailed(plain('oom', { fileKeys: ['app.memory'], service: { ...service, image_ref: IMG, memory_mb } }));
		assert.equal(w.fix, undefined, String(memory_mb));
		assert.equal(w.note, 'The limit comes from serverdock.toml: change it there.');
	}
	// The panel's number was the smaller one: the button goes up to the file's.
	const w = whyFailed(plain('oom', { fileKeys: ['app.memory'], lowered: [{ key: 'app.memory', file: 768, used: 512 }] }));
	assert.deepEqual([w.fix, w.toMB], ['raise', 768]);
});

test('3: a Git app has a button only for the commit it knows, and names newer builds', () => {
	const git = (over = {}) => plain('timeout', { service: GIT, builds: [made], ...over });
	assert.equal(whyFailed(git()).fix, 'deploy');
	assert.deepEqual(again(git({ builds: [{ number: 6, status: 'running', ref: 'main', source: 'git' }, { number: 5, status: 'queued', ref: 'main', source: 'git' }, made] })).pending, [6, 5]);
	for (const [over, note] of [
		[{ builds: [] }, /which commit/],
		[{ builds: [{ ...made, ref: 'experiment' }] }, /branch experiment.*builds main/],
		[{ admin: false }, /A member cannot choose the commit/],
		[{ admin: false, builds: [{ number: 6, status: 'running' }, made] }, /Build #6 is waiting or running/]
	]) {
		const w = whyFailed(git(over));
		assert.equal(w.fix, undefined, JSON.stringify(over));
		assert.match(w.note, note);
		assert.deepEqual(w.links.map((l) => l.href), ['/services/shop/api/builds']);
	}
	assert.equal(whyFailed(git({ builds: undefined })).fix, undefined);
});

test('4: another image than the saved one, or than the newest upload, has no button', () => {
	const other = whyFailed(plain('timeout', { service: { ...service, image_ref: 'registry.example.com/shop/api:3' } }));
	assert.equal(other.fix, undefined);
	assert.match(other.note, /saved image is not the one/);
	assert.deepEqual(other.links.map((l) => l.href), ['/services/shop/api']);
	const b1 = 'serverdock.invalid/shop/api:b1';
	const up = (saved, used, builds) => whyFailed(plain('timeout', { service: { ...service, image_ref: saved }, deploy: { number: 18, kind: 'deploy', reason_code: 'timeout', image_ref: used }, builds })).fix;
	const upload = (number, image_tag) => ({ number, status: 'succeeded', source: 'upload', image_tag });
	assert.equal(up(b1, b1, [upload(1, b1)]), 'deploy');
	assert.equal(up(b1, 'serverdock.invalid/shop/staging:b7', [upload(1, b1)]), undefined);
	assert.equal(up(b1, b1, [upload(2, 'serverdock.invalid/shop/api:b2'), upload(1, b1)]), undefined);
	assert.equal(up(b1, b1, undefined), undefined);
});

test('5: a preview has no button unless the failed deploy was a redeploy', () => {
	const service_ = { ...service, image_ref: IMG, environment: 'pr-12' };
	for (const code of ['oom', 'timeout']) {
		const w = whyFailed(plain(code, { service: service_ }));
		assert.equal(w.fix, undefined, code);
		assert.match(w.note, /This is a preview/);
		assert.deepEqual(w.links.map((l) => l.href), ['/projects/shop/previews']);
	}
	// A preview's page may stand under a name of its own: its previews are those of the project it copies.
	const copy = whyFailed(plain('timeout', { project: 'shop-pr-12', service: { ...service_, environment_of: 'shop' } }));
	assert.deepEqual(copy.links.map((l) => l.href), ['/projects/shop/previews']);
	assert.equal(againCall(plain('timeout', { service: service_, deploy: { number: 18, kind: 'redeploy' } })), 'redeploy');
});

test('a build with a full disk links the server only when it was built there', () => {
	const href = (server, builder) => whyBuildFailed({ project: 'shop', name: 'api', admin: true, server, build: { number: 4, reason_code: 'disk_full', builder } }).links.map((l) => l.href);
	assert.deepEqual(href('local', undefined), ['/servers/local/disk']);
	assert.deepEqual(href('eu-1', 'eu-1'), ['/servers/eu-1']);
	assert.deepEqual(href('eu-1', undefined), ['/servers']);
	assert.deepEqual(href('local', 'eu-1'), ['/servers']);
});

test('a person who may not start the stopped app is offered nothing that deploys it', () => {
	const why = 'An administrator stopped this service; ask one to start it.';
	const i = { project: 'shop', name: 'api', deploy: { number: 2, kind: 'deploy', reason_code: 'timeout', image_ref: 'x:1' }, service: { image_ref: 'x:1' }, newest: true, admin: false, open: () => true };
	assert.equal(again(i).call, 'deploy');
	assert.deepEqual(again({ ...i, startRefused: why }), { note: why, link: ['/services/shop/api', 'Open shop/api'], why: true, pending: [] });
});

test('the last output is linked on the same page only when the kept log holds some (plan 0069, D7)', () => {
	const links = (code, over) => whyFailed(input(code, over)).links.filter((l) => l.href === '#log-title');
	for (const code of ['oom', 'exited', 'health_timeout']) {
		assert.deepEqual(links(code, { hasOutput: true }), [{ href: '#log-title', label: 'Go to its last output' }], code);
		assert.deepEqual(links(code, {}), [], code);
	}
	assert.deepEqual(links('pull_failed', { hasOutput: true }), []);
	assert.deepEqual(links('build_failed', { hasOutput: true }), []);
});

test('an app that ran out of its limit says how much it used lately, and only when that is known', () => {
	const with_ = { ...service, recent_memory_mb: 1412 };
	assert.equal(whyFailed(input('oom', { service: with_ })).used, 'The most measured in the last 7 days was 1,412 MB.');
	// A member reads it too; the question is the same with and without it.
	assert.equal(whyFailed(input('oom', { service: with_, admin: false })).used, 'The most measured in the last 7 days was 1,412 MB.');
	assert.equal(whyFailed(input('oom', { service: with_ })).question, whyFailed(input('oom')).question);
	// The button stays as it was.
	assert.equal(whyFailed(input('oom', { service: with_ })).toMB, 1024);
	for (const over of [{}, { service: with_, limitMB: undefined }]) assert.equal(whyFailed(input('oom', over)).used, undefined);
	assert.equal(whyFailed(input('exited', { service: with_ })).used, undefined);
});
