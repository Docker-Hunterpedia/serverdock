// Which of Stop and Start a service offers, and what the question before a Stop says (plan 0052).
import assert from 'node:assert/strict';
import test from 'node:test';
import { ADMIN_STOPPED, alsoStarts, canStart, canStop, powerEnd, powerEntries, stopLines , stopNews, stoppingText } from '../src/lib/power.ts';

const svc = (over = {}) => ({ service: 'shop/web', state: 'running', active_deploy: 3, ...over });
const stopped = (over = {}) => svc({ state: 'stopped', stop: { at: '2026-01-01T00:00:00Z' }, ...over });
const act = { stop() {}, start() {} };
const labels = (s, admin) => powerEntries(s, admin, act).map((e) => e.label);

test('a running service offers Stop, a stopped one Start', () => {
	assert.deepEqual(labels(svc(), true), ['Stop']);
	assert.deepEqual(labels(stopped(), true), ['Start']);
	assert.deepEqual(labels(svc({ state: 'stop_failed', stop: { at: 'x' } }), true), ['Start', 'Retry stop']);
	assert.deepEqual(labels(svc({ state: 'start_failed', stop: { reason: 'r' } }), true), ['Start', 'Stop']);
});

test('a service that is stopping offers neither, until it has stopped', () => {
	const stopping = svc({ state: 'stopping', stop: { at: '2026-01-01T00:00:00Z' } });
	assert.deepEqual(labels(stopping, true), []);
	assert.equal(canStart(stopping, true), false);
});

test('nothing for a service never deployed, moved away or a preview, or a database of a member', () => {
	for (const s of [svc({ active_deploy: undefined }), svc({ state: 'moved' }), svc({ move_left: 'left' }), svc({ environment: 'pr-4' })]) assert.deepEqual(labels(s, true), []);
	assert.equal(canStop(svc({ database: true }), false), false);
	assert.equal(canStart(stopped({ database: true }), false), false);
});

test('a member sees why an administrator’s Stop is not theirs to end', () => {
	const [e] = powerEntries(stopped({ stop: { at: 'x', by_admin: true } }), false, act);
	assert.equal(e.disabled, true);
	assert.equal(e.why, ADMIN_STOPPED);
});

test('a deploy of a stopped service says that it starts it', () => {
	assert.deepEqual(alsoStarts(svc()), []);
	assert.equal(alsoStarts(stopped()).length, 1);
	// After a Stop that failed the app still runs: no dialog calls it stopped.
	assert.deepEqual(alsoStarts(stopped({ state: 'stop_failed' })), []);
});

test('the question names the addresses, the port and who uses it, and says when that is not known', () => {
	const s = svc({ domains: [{ name: 'shop.example.com' }], public_port: 9000 });
	const said = stopLines(s, ['api']).join(' ');
	assert.match(said, /shop\.example\.com/);
	assert.match(said, /Port 9000/);
	assert.match(said, /use it and may fail: api\./);
	assert.match(stopLines(s, undefined).join(' '), /could not be read/);
});

test('the end of a Stop or a Start is said only when the server says it ended, and as it says it', () => {
	const at = (state, reason) => powerEnd(svc({ state, stop: reason ? { reason } : null }), 'Word');
	assert.equal(at('starting'), undefined);
	assert.equal(at('stopping'), undefined);
	assert.deepEqual(at('running'), { text: 'shop/web is running.', failed: false });
	assert.deepEqual(at('published'), { text: 'shop/web is running.', failed: false });
	assert.deepEqual(at('stopped'), { text: 'shop/web is stopped.', failed: false });
	for (const state of ['exited', 'missing', 'restarting']) assert.deepEqual(at(state), { text: 'shop/web: Word.', failed: true });
	assert.equal(at('start_failed', 'not healthy.').text, 'shop/web failed to start: not healthy.');
});

const stopping = (progress, more = {}) => ({ state: 'stopping', stop: { progress, ...more } });
const job = (j) => `the ${j}`;

test('the banner of a stop counts only with an answer that is not old (plan 0069, D9)', () => {
	const p = { elapsed_s: 0, longest_s: 30, over: false };
	assert.equal(stoppingText(stopping(p), false, job), 'Stopping, 0 of 30 s');
	assert.equal(stoppingText(stopping({ ...p, elapsed_s: 30, over: true }), false, job), 'Stopping. The 30 s are over; waiting for Docker to end it.');
	assert.equal(stoppingText(stopping(p), true, job), 'Stopping. Use Refresh to see how it goes.');
	assert.equal(stoppingText(stopping(undefined), false, job), 'Stopping. The app may still run.');
	assert.equal(stoppingText(stopping(p, { waiting_for: 'backup' }), false, job), 'Stopping: waiting for the backup to end. The app still runs.');
});

test('the status line speaks of a stop at its start and when the time is over, never the count (D10)', () => {
	const told = { start: false, over: false };
	const say = (s) => stopNews('shop/web', s, told);
	const p = (elapsed_s, over = false, longest_s = 30) => stopping({ elapsed_s, longest_s, over });
	assert.equal(say(p(0)), 'Stopping shop/web. This can take up to 30 seconds.');
	assert.equal(say(p(2)), '');
	assert.equal(say(p(30, true)), 'The 30 seconds are over. Waiting for Docker to end shop/web.');
	assert.equal(say(p(30, true)), '');
	// The next stop is told again.
	assert.equal(say({ state: 'stopped' }), '');
	assert.match(say(p(0)), /^Stopping shop\/web/);
	say({ state: 'stopped' });
	// First seen when the time is already over: one sentence.
	assert.match(say(p(30, true)), /are over/);
	assert.equal(say(p(30, true)), '');
	say({ state: 'stopped' });
	assert.equal(say(p(0, false, 9)), '');
	assert.equal(say(p(9, true, 9)), '');
	assert.equal(say(stopping(undefined)), '');
});
