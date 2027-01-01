// The demo stays out of the program: the app does not name web/demo/, and the search of the build finds a planted file,
// also a compressed one.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gzipSync } from 'node:zlib';
import { test } from 'node:test';
import { MARKERS } from '../demo/markers.mjs';

const web = fileURLToPath(new URL('..', import.meta.url));

test('nothing in web/src or vite.config.ts names the demo', () => {
	const files = ['vite.config.ts', ...readdirSync(join(web, 'src'), { recursive: true }).filter((f) => /\.(ts|js|svelte|html|css)$/.test(f)).map((f) => join('src', f))];
	for (const f of files) assert.doesNotMatch(readFileSync(join(web, f), 'utf8'), /(\.\.\/|web\/)demo\/|sd-demo/, f);
});

test('the search of the build passes without demo code and fails with it', () => {
	const dir = mkdtempSync(join(tmpdir(), 'sd-no-demo-'));
	const run = () => spawnSync(process.execPath, [join(web, 'scripts/no-demo.mjs')], { env: { ...process.env, NO_DEMO_ROOT: dir }, encoding: 'utf8' });
	try {
		writeFileSync(join(dir, 'app.js'), 'const panel = 1;');
		assert.equal(run().status, 0);
		for (const [name, content] of [['planted.js', `x("${MARKERS[0]}")`], ['planted.js.gz', gzipSync(MARKERS.at(-1))]]) {
			writeFileSync(join(dir, name), content);
			const out = run();
			assert.equal(out.status, 1, name);
			assert.match(out.stderr, /planted/);
			rmSync(join(dir, name));
		}
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});

test('the Go test of the embedded files searches for the same texts', () => {
	const go = readFileSync(join(web, 'ui_spa_test.go'), 'utf8');
	for (const m of MARKERS) assert.ok(go.includes(`"${m}"`), m);
});

test('demo.yml runs on main, and only its deploy step has a secret', () => {
	const yml = readFileSync(join(web, '../.github/workflows/demo.yml'), 'utf8');
	const [build, deploy] = yml.split('\n  deploy:\n');
	assert.doesNotMatch(build, /secrets\.|environment:|pull_request|actions\/cache|cache:/);
	assert.match(build, /\n {4}if: github\.ref == 'refs\/heads\/main'\n/);
	assert.match(deploy, /\n {4}if: github\.ref == 'refs\/heads\/main' &&/);
	assert.match(deploy, /\n {4}environment: production\n {4}permissions: \{\}\n/);
	assert.equal(deploy.match(/secrets\./g).length, 1);
	assert.ok(deploy.indexOf('demo/gates.mjs "$RUNNER_TEMP/dist"') < deploy.indexOf('secrets.'), 'the gates run before the token step');
});
