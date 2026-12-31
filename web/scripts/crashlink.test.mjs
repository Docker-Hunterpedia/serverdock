import assert from 'node:assert/strict';
import { test } from 'node:test';
import { oomLink, openLink } from '../src/lib/crashlink.ts';

const app = (over) => ({ project: 'shop', name: 'web', service: 'shop/web', state: 'running', ...over });
const link = (s) => [(s.oom ? oomLink : openLink)(app(s))].filter(Boolean);
const kill = { at: '2026-12-23T14:02:00.000Z', live: true, deploy: 4, memory_mb: 256 };

test('a crash links to the output where it can be (plan 0069, D7)', () => {
	assert.deepEqual(link({ oom: { ...kill, logs_from: '2026-12-23T13:57:00.000Z', logs_until: '2026-12-23T14:02:10.000Z' } }), [
		{ href: '/services/shop/web/logs?since=2026-12-23T13%3A57%3A00.000Z&until=2026-12-23T14%3A02%3A10.000Z#search', text: 'See the output before it' }
	]);
	// The clock differs too much or is not known: no times.
	assert.deepEqual(link({ oom: kill }), [{ href: '/services/shop/web/logs#search', text: 'Open its output' }]);
	assert.deepEqual(link({ oom: { ...kill, live: false } }), [{ href: '/services/shop/web/deploys/4#log', text: 'See the output of deploy #4' }]);
	assert.deepEqual(link({ oom: { ...kill, live: false, deploy: undefined } }), []);
	assert.deepEqual(link({ oom: kill, static: { dir: 'dist' } }), []);
	assert.deepEqual(link({}), [{ href: '/services/shop/web/logs#search', text: 'Open its output' }]);
	assert.deepEqual(link({ static: { dir: 'dist' } }), []);
});
