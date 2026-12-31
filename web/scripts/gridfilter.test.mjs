import assert from 'node:assert/strict';
import { test } from 'node:test';
import { engineOf, filterServices, hasFailed } from '../src/lib/gridfilter.ts';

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

test('a deliberately stopped service sorts under the failed ones', () => {
	const all = ['stopped', 'running', 'stop_failed', 'start_failed', 'stopping', 'starting'].map((state) => s(state, state, ''));
	assert.deepEqual(filterServices(all, '', 'all', 'state').map((x) => x.name), ['stop_failed', 'start_failed', 'stopping', 'starting', 'running', 'stopped']);
});
test('which cards are marked as failed, and what a database card names', () => {
	assert.equal(hasFailed({ state: 'running', last_deploy: { status: 'failed' } }), true);
	assert.equal(hasFailed({ state: 'exited' }), true);
	assert.equal(hasFailed({ state: 'stopped' }), false);
	assert.equal(engineOf('postgres:17-alpine'), 'Postgres 17');
	assert.equal(engineOf('docker.io/library/mariadb:11.4@sha256:abc'), 'MariaDB 11');
	assert.equal(engineOf('registry.example.com:5000/x/redis'), 'Redis');
	assert.equal(engineOf('example/own-db:3'), 'Database');
});
