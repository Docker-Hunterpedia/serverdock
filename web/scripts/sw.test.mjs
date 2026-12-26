// The service worker (plan 0047, 47-E2), run against stand-ins: what it caches, what it answers and what it never does.
import test from 'node:test';
import assert from 'node:assert/strict';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import vm from 'node:vm';

const at = (p) => new URL(`../static/${p}`, import.meta.url);
const source = readFileSync(at('sw.js'), 'utf8');
const ORIGIN = 'https://panel.example.com';

function worker({ offline = false, windows = [] } = {}) {
	const handlers = {};
	const cached = new Map();
	const seen = { fetched: [], shown: [], opened: [], focused: 0 };
	const cache = { addAll: async (requests) => requests.forEach((r) => cached.set(r.url, `cached ${r.url}`)) };
	const self = {
		location: new URL(ORIGIN),
		addEventListener: (name, fn) => (handlers[name] = fn),
		skipWaiting() {},
		registration: { showNotification: async (title, options) => seen.shown.push({ title, ...options }) },
		clients: { matchAll: async () => windows, openWindow: async (u) => seen.opened.push(u) }
	};
	vm.runInNewContext(source, {
		self,
		URL,
		Request: class {
			constructor(url) {
				this.url = url;
			}
		},
		Response: { error: () => 'error' },
		caches: { open: async () => cache, match: async (p) => cached.get(p), keys: async () => [], delete: async () => true },
		fetch: async (r) => {
			seen.fetched.push(r.url);
			if (offline) throw new TypeError('no network');
			return 'from the network';
		}
	});
	const fire = async (name, event = {}) => {
		let waited, answer;
		handlers[name]({ ...event, waitUntil: (p) => (waited = p), respondWith: (p) => (answer = p) });
		await waited;
		return answer;
	};
	const load = (path, mode = 'no-cors', method = 'GET') => fire('fetch', { request: { url: ORIGIN + path, mode, method } });
	return { cached, seen, fire, load };
}

test('the cache holds exactly three files', async () => {
	const w = worker();
	await w.fire('install');
	assert.deepEqual([...w.cached.keys()], ['/offline.html', '/offline.css', '/icon-192.png']);
	for (const file of w.cached.keys()) assert.ok(readFileSync(at(file.slice(1))).length > 0, file);
});

test('a page load that fails is answered with the offline page; nothing of the panel or the API is touched or kept', async () => {
	const on = worker();
	await on.fire('install');
	assert.equal(await on.load('/services', 'navigate'), 'from the network');
	for (const [path, mode, method] of [['/api/v1/actions/system.info', 'cors'], ['/_app/immutable/x.js'], ['/api/v1/actions/x', 'cors', 'POST']])
		assert.equal(await on.load(path, mode, method), undefined, `${path} is intercepted`);
	const off = worker({ offline: true });
	await off.fire('install');
	assert.equal(await off.load('/services', 'navigate'), 'cached /offline.html');
	assert.equal(await off.load('/offline.css'), 'cached /offline.css');
	assert.equal(await off.load('/api/v1/events', 'cors'), undefined);
	assert.doesNotMatch(source, /\.put\(|\.add\(/, 'only install writes the cache');
});

test('it does nothing on its own: no timer, no sync', () => {
	assert.doesNotMatch(source, /setTimeout|setInterval|periodicsync|'sync'|importScripts/);
});

test('every push shows a notification, also an unreadable one', async () => {
	const w = worker();
	await w.fire('push', { data: { json: () => ({ body: 'A deploy failed', tag: 'abc' }) } });
	await w.fire('push', { data: { json: () => JSON.parse('nonsense') } });
	await w.fire('push', { data: null });
	assert.equal(w.seen.shown.length, 3);
	assert.deepEqual([w.seen.shown[0].title, w.seen.shown[0].body, w.seen.shown[0].tag, w.seen.shown[0].renotify], ['ServerDock', 'A deploy failed', 'abc', true]);
	for (const s of w.seen.shown.slice(1)) assert.equal(s.body, 'Something needs a look. Open ServerDock.');
});

test('a click opens the Overview, where what needs attention is, and moves no window that is elsewhere', async () => {
	const click = { notification: { close() {} } };
	const none = worker({ windows: [{ url: `${ORIGIN}/services/new`, focus: () => assert.fail('a half-filled form was taken') }] });
	await none.fire('notificationclick', click);
	assert.deepEqual(none.seen.opened, ['/']);
	let focused = 0;
	const open = worker({ windows: [{ url: `${ORIGIN}/`, focus: async () => focused++ }] });
	await open.fire('notificationclick', click);
	assert.deepEqual([focused, open.seen.opened], [1, []]);
});

test('the manifest names icons that are there, in the sizes it says', () => {
	const m = JSON.parse(readFileSync(at('manifest.webmanifest'), 'utf8'));
	for (const key of ['name', 'start_url', 'display', 'id']) assert.ok(m[key], key);
	for (const icon of m.icons) {
		const png = readFileSync(at(icon.src.slice(1)));
		assert.equal(`${png.readUInt32BE(16)}x${png.readUInt32BE(20)}`, icon.sizes, icon.src);
	}
	assert.deepEqual(m.icons.map((i) => i.purpose ?? 'any'), ['any', 'any', 'maskable']);
	assert.match(readFileSync(new URL('../src/app.html', import.meta.url), 'utf8'), /<link rel="manifest" href="\/manifest.webmanifest"/);
});

// A device keeps the offline files until the cache has another name. So a change of one of them needs a new CACHE in
// sw.js, and then the new name and sum here.
test('the offline files change only together with the name of the cache', () => {
	const sum = createHash('sha256');
	for (const file of ['offline.html', 'offline.css', 'icon-192.png']) sum.update(readFileSync(at(file)));
	assert.deepEqual(
		{ cache: source.match(/const CACHE = '([^']+)'/)[1], sha256: sum.digest('hex') },
		{ cache: 'serverdock-offline-1', sha256: 'cb91c12cda61e4454c35807ff60f070f7110de40c78e1f678cc91a4c61975e90' }
	);
});
