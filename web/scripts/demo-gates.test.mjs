// The demo's gates (demo/gates.mjs) with one broken example each, and which versions the demo may show (demo/release.mjs).
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { randomBytes } from 'node:crypto';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { gates, headers, LIMIT } from '../demo/gates.mjs';
import { refusal } from '../demo/release.mjs';

const HTML = '<head><script>theme()</script><link rel="stylesheet" href="/demo.css" /></head><body><aside id="sd-demo-bar" aria-label="Demo"></aside><div class="app-root"><script>start()</script></div></body>';

function built(change = {}) {
	const dir = mkdtempSync(join(tmpdir(), 'sd-demo-gates-'));
	const files = { 'index.html': HTML, 'demo.css': 'aside {}', 'version.txt': 'v0.3.0\n', '_app/404.html': '', '_app/demo.js': '"sd-demo-layer"', ...change };
	files._headers ??= headers(files['index.html']);
	mkdirSync(join(dir, '_app'), { recursive: true });
	for (const [name, text] of Object.entries(files)) {
		if (text === null) continue;
		mkdirSync(join(dir, name, '..'), { recursive: true });
		writeFileSync(join(dir, name), text);
	}
	return dir;
}
function faults(change, tag = 'v0.3.0') {
	const dir = built(change);
	try {
		return gates(dir, tag).join('\n');
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}

test('a good build passes', () => assert.equal(faults(), ''));

test('the headers have the computed hashes and forbid every connection', () => {
	const text = headers(HTML);
	assert.equal(text.match(/'sha256-/g).length, 2);
	assert.match(text, /connect-src 'none'/);
	assert.match(text, /X-Robots-Tag: noindex, nofollow/);
	assert.doesNotMatch(text, /unsafe-/);
});

test('each broken example fails', () => {
	for (const [change, said] of [
		[{ _headers: headers(HTML).replace("connect-src 'none'", "connect-src 'self'") }, /_headers/],
		[{ _headers: `${headers(HTML)}  Access-Control-Allow-Origin: *\n` }, /_headers/],
		[{ 'index.html': HTML.replace('start()', 'other()'), _headers: headers(HTML) }, /_headers/],
		[{ 'index.html': HTML.replace('<aside id="sd-demo-bar" aria-label="Demo"></aside>', '') }, /demo bar/],
		[{ 'index.html': `${HTML}<script>more()</script>` }, /two inline scripts/],
		[{ 'sw.js': '' }, /sw\.js: not allowed/],
		[{ 'manifest.webmanifest': '{}' }, /not allowed/],
		[{ _redirects: '/* / 200' }, /not allowed/],
		[{ 'functions/a.js': '' }, /not allowed/],
		[{ 'key.pem': '' }, /a file type/],
		[{ '404.html': '' }, /404\.html at the root/],
		[{ '_app/404.html': null }, /_app\/404\.html/],
		[{ 'signin.html': '<input type="password">' }, /signin\.html: a page/],
		[{ '_app/404.html': '<meta http-equiv="refresh" content="0;url=https://example.com">' }, /elsewhere/],
		[{ 'version.txt': 'next\n' }, /version\.txt/],
		[{ '_app/demo.js': null }, /demo layer is not in the build/],
		[{ '_app/demo.js': `"sd-demo-layer" ${randomBytes(LIMIT * 2).toString('base64')}` }, /over the limit/]
	]) {
		assert.match(faults(change), said);
	}
	assert.match(faults({}, 'v0.4.0'), /v0\.4\.0 was asked for/);
});

test('only a published release from v0.3.0 on, with a layer from main', () => {
	const published = (tagName, over = {}) => ({ tagName, isDraft: false, isPrerelease: false, ...over });
	for (const tag of ['v0.3.0', 'v0.4.2', 'v1.0.0', 'v0.10.0']) assert.equal(refusal(tag, published(tag), true), '', tag);
	assert.match(refusal('v0.3.0', published('v0.3.0', { isDraft: true }), true), /draft/);
	assert.match(refusal('v0.4.0', published('v0.4.0', { isPrerelease: true }), true), /pre-release/);
	assert.match(refusal('v0.2.9', published('v0.2.9'), true), /older/);
	assert.match(refusal('v0.3.0-rc.1', published('v0.3.0-rc.1'), true), /not a version/);
	assert.match(refusal('v0.4.0', published('v0.3.0'), true), /no release/);
	assert.match(refusal('v0.3.0', published('v0.3.0'), false), /not on main/);
});
