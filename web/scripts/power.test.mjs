// Which of Stop and Start a service offers, and what the question before a Stop says (plan 0052).
import assert from 'node:assert/strict';
import test from 'node:test';
import { ADMIN_STOPPED, alsoStarts, canStart, canStop, powerEnd, powerEntries, stopLines } from '../src/lib/power.ts';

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
