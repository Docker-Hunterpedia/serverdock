// Who is signed in (src/lib/api.ts): every way of getting another session tells whoever listens, so that what one
// person asked for is never carried on in another's session.
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import { join } from 'node:path';
import test from 'node:test';
import { pathToFileURL } from 'node:url';

const cache = new URL('../node_modules/.cache/', import.meta.url).pathname;
mkdirSync(cache, { recursive: true });
const dir = mkdtempSync(join(cache, 'session-'));
test.after(() => rmSync(dir, { recursive: true, force: true }));
const source = readFileSync(new URL('../src/lib/api.ts', import.meta.url), 'utf8');
writeFileSync(join(dir, 'api.mjs'), stripTypeScriptTypes(source, { mode: 'transform' }));
const api = await import(pathToFileURL(join(dir, 'api.mjs')));

let token = 0;
let status = 200;
globalThis.fetch = async () => new Response(JSON.stringify(status === 200 ? { csrf: `token-${++token}` } : { error: { code: 'revoked', message: 'ended' } }), { status });
let ends = 0;
api.onSessionEnd(() => ends++);

const signIns = {
	setupComplete: () => api.setupComplete({}),
	twoFactor: () => api.twoFactor({ code: '1' }),
	joinComplete: () => api.joinComplete({}),
	resetComplete: () => api.resetComplete({}),
	passkeyLogin: () => api.passkeyLogin({}),
	getSession: () => api.getSession()
};

for (const [name, signIn] of Object.entries(signIns)) {
	test(`${name} with a session before it ends that session`, async () => {
		status = 200;
		await api.getSession();
		ends = 0;
		await signIn();
		assert.equal(ends, 1);
	});
}

test('signing out and a 401 end the session', async () => {
	status = 200;
	await api.getSession();
	ends = 0;
	await api.logout();
	assert.equal(ends, 1);
	await api.getSession();
	ends = 0;
	status = 401;
	await assert.rejects(api.systemInfo());
	assert.equal(ends, 1);
});

test('a 401 that comes late, for a session that is over, does not end the one after it', async () => {
	status = 200;
	await api.getSession();
	const answer = globalThis.fetch;
	let late;
	globalThis.fetch = () => new Promise((r) => (late = r));
	const old = assert.rejects(api.systemInfo());
	globalThis.fetch = answer;
	await api.logout();
	await api.getSession();
	ends = 0;
	late(new Response('{}', { status: 401 }));
	await old;
	assert.equal(ends, 0);
	let sent;
	globalThis.fetch = async (to, init) => ((sent = init.headers['X-SD-CSRF']), answer(to, init));
	const mine = `token-${token}`;
	await api.logout();
	globalThis.fetch = answer;
	assert.equal(sent, mine);
});

test('a sign-out the server did not confirm is said to have failed; a newer session in the cookie is ended too', async () => {
	const answer = globalThis.fetch;
	const refuse = (code, st = 403) => new Response(JSON.stringify({ error: { code, message: 'refused' } }), { status: st });
	const run = async (answers) => {
		status = 200;
		globalThis.fetch = answer;
		await api.getSession();
		const sent = [];
		globalThis.fetch = async (to, init) => {
			if (!to.endsWith('/logout')) return answer(to, init);
			sent.push(init.headers['X-SD-CSRF']);
			const next = answers.shift();
			if (next === 'none') throw new TypeError('no connection');
			return next ? refuse(...next) : new Response('{}', { status: 200 });
		};
		const out = await api.logout().then(() => 'out', () => 'still in');
		globalThis.fetch = answer;
		return [out, sent.length, new Set(sent).size];
	};
	assert.deepEqual(await run([['csrf']]), ['out', 2, 2]);
	assert.deepEqual(await run([['csrf'], ['csrf']]), ['still in', 2, 2]);
	assert.deepEqual(await run(['none']), ['still in', 1, 1]);
	assert.deepEqual(await run([['error', 524]]), ['still in', 1, 1]);
	assert.deepEqual(await run([['revoked', 401]]), ['out', 1, 1]);
});

test('after a sign-out that failed, the page does not act in the newer session it met', async () => {
	const answer = globalThis.fetch;
	for (const second of ['csrf', 'none']) {
		status = 200;
		await api.getSession();
		const mine = `token-${token}`;
		let outs = 0;
		let sent;
		globalThis.fetch = async (to, init) => {
			if (to.endsWith('/logout')) {
				if (++outs === 2 && second === 'none') throw new TypeError('no connection');
				return new Response(JSON.stringify({ error: { code: 'csrf', message: 'refused' } }), { status: 403 });
			}
			if (to.endsWith('/reauth')) sent = init.headers['X-SD-CSRF'];
			return answer(to, init);
		};
		await assert.rejects(api.logout());
		await api.reauth('123456');
		globalThis.fetch = answer;
		assert.equal(outs, 2);
		assert.equal(sent, mine);
	}
});
