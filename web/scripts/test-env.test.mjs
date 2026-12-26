// A test server makes no outside request through a proxy-honouring client: its default environment sends every
// outside address to a closed loopback port, whatever the machine's own proxy settings are.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { serverEnv } from '../e2e/test-env.ts';

const env = serverEnv({ PATH: '/bin', HTTPS_PROXY: 'http://proxy.example.com:3128', https_proxy: 'http://proxy.example.com:3128', NO_PROXY: '*' });
const loopback = /^(localhost|127\.|::1)/;
const local = /^(localhost|127\.|::1|10\.|172\.16\.|192\.168\.)/;

test('every proxy is a closed loopback port, in both spellings', () => {
	for (const name of ['HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY', 'http_proxy', 'https_proxy', 'all_proxy']) {
		const url = new URL(env[name]);
		assert.match(url.hostname, loopback, name);
		assert.equal(url.port, '9', name);
	}
});

test('only this machine and private networks go around the proxy', () => {
	for (const name of ['NO_PROXY', 'no_proxy']) for (const host of env[name].split(',')) assert.match(host, local, `${name}: ${host}`);
	assert.equal(env.PATH, '/bin');
});

test('startServer runs the server in this environment', () => {
	const src = readFileSync(new URL('../e2e/server.ts', import.meta.url), 'utf8');
	assert.match(src, /env: serverEnv\(process\.env, fixed\?\.env\)/);
});
