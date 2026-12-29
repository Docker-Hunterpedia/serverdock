import assert from 'node:assert/strict';
import { test } from 'node:test';
import { filterServices } from '../src/lib/gridfilter.ts';

const s = (name, state, at, extra = {}) => ({ name, state, image_ref: 'nginx:1', last_deploy: at ? { created_at: at } : undefined, ...extra });
const list = [s('web', 'running', '2026-01-02T00:00:00Z', { domains: [{ name: 'shop.example.com', unicode: '' }] }), s('db', 'running', '2026-01-03T00:00:00Z', { database: true }), s('worker', 'exited', '')];
const names = (q, type, sort) => filterServices(list, q, type, sort).map((x) => x.name);

test('search reads the name, the state and the domains', () => {
	assert.deepEqual(names('SHOP.', 'all', 'name'), ['web']);
	assert.deepEqual(names('exited', 'all', 'name'), ['worker']);
});
test('type and order', () => {
	assert.deepEqual(names('', 'data', 'name'), ['db']);
	assert.deepEqual(names('', 'app', 'name'), ['web', 'worker']);
	assert.deepEqual(names('', 'all', 'recent'), ['db', 'web', 'worker']);
	assert.deepEqual(names('', 'all', 'state'), ['worker', 'db', 'web']);
});
