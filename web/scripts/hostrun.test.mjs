// The runner of a change on the server (src/lib/host/run.svelte.ts), run as it is against stubbed requests: what a page
// cannot show well, such as a chain that must stop and a request that never answers.
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { join } from 'node:path';
import test from 'node:test';
import { pathToFileURL } from 'node:url';
import { compileModule } from 'svelte/compiler';

const STUB = `
export class ApiError extends Error {
	constructor(status, code, message) { super(message); this.status = status; this.code = code; }
}
export const signedOutReason = () => 'ended';
export const onSessionEnd = () => {};
export const hasSession = () => !!world.session;
export const goto = async (to) => void world.went.push(to);
export const mutationMessage = (e) => e.message;
export const followJob = () => async () => ({ state: 'done' });
export const jobsStatus = async () => (world.jobs ? world.jobs() : { state: 'on' });
export const hostStatus = async () => (world.updates ? world.updates() : { state: 'on' });
export const world = { went: [] };
`;

// Inside node_modules, so that what the compiled module imports of Svelte is found.
const cache = new URL('../node_modules/.cache/', import.meta.url).pathname;
mkdirSync(cache, { recursive: true });
const dir = mkdtempSync(join(cache, 'hostrun-'));
test.after(() => rmSync(dir, { recursive: true, force: true }));
globalThis.location = { pathname: '/servers/local' };
const source = stripTypeScriptTypes(readFileSync(new URL('../src/lib/host/run.svelte.ts', import.meta.url), 'utf8'));
// The server build of a module keeps $state as a plain value, so it needs nothing of Svelte at run time.
const code = compileModule(source, { generate: 'server', filename: 'run.svelte.js' }).js.code.replace(/from\s+'(\$app\/navigation|\.\.\/[^']+|\.\/[^']+)'/g, "from './stub.mjs'");
writeFileSync(join(dir, 'stub.mjs'), STUB);
writeFileSync(join(dir, 'run.mjs'), code);
const run = await import(pathToFileURL(join(dir, 'run.mjs')));
const { ApiError, world } = await import(pathToFileURL(join(dir, 'stub.mjs')));

const spec = (steps, more = {}) => ({ doing: 'Doing it', done: 'It is done.', steps: steps.map((go, i) => ({ label: `step ${i + 1}`, go })), ...more });
async function chain(steps, first, more) {
	const l = run.claim(spec(steps, more));
	await run.work(l, first);
	return l;
}
const follow = (f) => ({ follow: f });

test('a step that failed stops the chain: no later step is asked for', { timeout: 10_000 }, async () => {
	let later = 0;
	const l = await chain([async () => {}, async () => later++], follow(async () => ({ state: 'failed', text: 'No room.' })));
	assert.equal(later, 0);
	assert.equal(l.phase, 'failed');
});

test('a 403 while following ends at once as unknown, also in a chain of independent steps', { timeout: 10_000 }, async () => {
	let later = 0;
	let looks = 0;
	const l = await chain(
		[async () => {}, async () => later++],
		follow(async () => {
			looks++;
			throw new ApiError(403, 'csrf', 'Refused.');
		}),
		{ apart: true }
	);
	assert.deepEqual([looks, later, l.phase], [1, 0, 'unknown']);
	assert.match(l.result, /may not see the job/);
	assert.equal(run.busyWith(), '');
});

test('a look that never answers is given up after its time limit and counts as failed', { timeout: 10_000 }, async (t) => {
	t.mock.timers.enable({ apis: ['setTimeout', 'Date'] });
	let looks = 0;
	let ended = false;
	const p = chain([async () => {}], follow(() => (looks++, looks === 1 ? new Promise(() => {}) : Promise.resolve({ state: 'done' })))).then((l) => ((ended = true), l));
	for (let i = 0; i < 200 && !ended; i++) {
		t.mock.timers.tick(1000);
		await new Promise((r) => setImmediate(r));
	}
	assert.equal((await p).phase, 'done');
	assert.equal(looks, 2);
});

test('an answer that cannot be read is a failed look, and the place is freed at the end', { timeout: 10_000 }, async () => {
	let looks = 0;
	const l = await chain(
		[async () => {}],
		follow(async () => {
			if (++looks === 1) throw new SyntaxError('not JSON');
			return { state: 'done' };
		})
	);
	assert.equal(l.phase, 'done');
	assert.equal(run.busyWith(), '');
});

test('words that cannot be made at the end still free the place', { timeout: 10_000 }, async () => {
	const l = await chain([async () => {}], undefined, {
		done: () => {
			throw new TypeError('no job');
		}
	});
	assert.notEqual(l.phase, 'run');
	assert.equal(run.busyWith(), '');
	assert.deepEqual(world.went, []);
});

test('every 5xx without ServerDock\'s own words is a lost answer, one with them is a refusal', () => {
	for (const status of [500, 502, 504, 520, 522, 524]) assert.equal(run.isLost(new ApiError(status, 'error', '')), true, `${status}`);
	assert.equal(run.isLost(new ApiError(500, 'internal', 'It broke.')), false);
	assert.equal(run.isLost(new ApiError(503, 'unavailable', 'Off.')), false);
	assert.equal(run.isLost(new ApiError(403, 'error', '')), false);
});

test('a lost answer and then a 403 at the look: no later step is sent', { timeout: 10_000 }, async () => {
	world.jobs = () => {
		throw new ApiError(403, 'csrf', 'Refused.');
	};
	let later = 0;
	const l = run.claim(spec([async () => {}, async () => later++], { apart: true }));
	await run.work(l, undefined, new ApiError(524, 'error', ''));
	world.jobs = undefined;
	assert.deepEqual([later, l.phase], [0, 'unknown']);
	assert.equal(run.busyWith(), '');
});

test('a page opened while a change goes on reads again when it ends, once, and not after it was left', { timeout: 10_000 }, async () => {
	let read = 0;
	let left = 0;
	let release;
	const held = new Promise((r) => (release = r));
	run.afterRunning(() => read++); // nothing is running: nothing to wait for
	const l = run.claim(spec([() => held]));
	const done = run.work(l, follow(async () => (await held, { state: 'done' })));
	run.afterRunning(() => read++);
	run.afterRunning(() => left++)();
	release();
	await done;
	assert.deepEqual([read, left], [1, 0]);
	await chain([async () => {}]);
	assert.equal(read, 1);
});

test('after a lost answer, nothing is said to have ended that is not known to have', { timeout: 10_000 }, async () => {
	const lost = async () => {
		const l = run.claim(spec([async () => {}]));
		await run.work(l, undefined, new ApiError(524, 'error', ''));
		return l.result;
	};
	assert.match(await lost(), /No job is running on the server now, but this work may still be going on: it may not have started, may still be running, or may have ended\./);
	world.updates = () => {
		throw new ApiError(500, 'internal', 'No.');
	};
	assert.match(await lost(), /The server.s jobs cannot be read either\./);
	world.updates = undefined;
});

test('an outcome the server calls unknown ends as unknown', { timeout: 10_000 }, async () => {
	const l = run.claim(spec([async () => {}]));
	await run.work(l, undefined, new ApiError(409, 'unknown', 'Two may or may not be gone.'));
	assert.equal(l.phase, 'unknown');
});

test('a late 401 does not send whoever signed in meanwhile to the signed-out page', async () => {
	world.session = true;
	await run.signedOut(new ApiError(401, 'revoked', ''), false);
	assert.deepEqual(world.went, []);
	world.session = false;
});
