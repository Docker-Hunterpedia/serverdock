// Tests for size-check.mjs: it must fail on a build over the JS allowance and over the CSS allowance,
// and pass on one inside both (plan 0016 step 1). Run by `npm run check` (node --test).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { BUDGET, CSS_ALLOWANCE, CSS_BASELINE, FIRST_LOAD, JS_ALLOWANCE, JS_BASELINE, JS_CEILING, JS_TRACKS, TERMINAL_LIMIT } from './size-limits.mjs';

const script = new URL('./size-check.mjs', import.meta.url).pathname;

// Random bytes do not compress, so n bytes of file are about n bytes of gzip.
// preloadedBytes of a second script are in index.html's preloads: the first load.
function fixtureBuild(jsBytes, cssBytes, preloadedBytes = 0) {
	const dir = mkdtempSync(join(tmpdir(), 'size-check-'));
	const imm = join(dir, '_app', 'immutable');
	mkdirSync(imm, { recursive: true });
	writeFileSync(join(dir, 'index.html'), '<!doctype html><link rel="modulepreload" href="/_app/immutable/first.js">');
	writeFileSync(join(imm, 'first.js'), randomBytes(preloadedBytes));
	writeFileSync(join(imm, 'a.js'), randomBytes(jsBytes));
	writeFileSync(join(imm, 'a.css'), randomBytes(cssBytes));
	return dir;
}
function run(jsBytes, cssBytes, preloadedBytes = 0) {
	const dir = fixtureBuild(jsBytes, cssBytes, preloadedBytes);
	try {
		const r = spawnSync(process.execPath, [script], { env: { ...process.env, SIZE_ROOT: dir }, encoding: 'utf8' });
		return { code: r.status, out: r.stdout + r.stderr };
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}

test('the baseline plus the allowance fits the hard budget, and the budget is a multiple of 500 (plan 0019)', () => {
	assert.ok(JS_BASELINE + JS_ALLOWANCE <= BUDGET, `${JS_BASELINE} + ${JS_ALLOWANCE} is over ${BUDGET}`);
	assert.equal(BUDGET % 500, 0);
});

test('a build inside both allowances passes', () => {
	const r = run(JS_BASELINE, CSS_BASELINE);
	assert.equal(r.code, 0, r.out);
});

test('a build over the JS baseline allowance fails', () => {
	const r = run(JS_BASELINE + JS_ALLOWANCE + 2000, CSS_BASELINE);
	assert.equal(r.code, 1, r.out);
	assert.match(r.out, /js size: over the baseline allowance/);
});

test('a build over the CSS baseline allowance fails', () => {
	const r = run(JS_BASELINE, CSS_BASELINE + CSS_ALLOWANCE + 2000);
	assert.equal(r.code, 1, r.out);
	assert.match(r.out, /css size: over the baseline allowance/);
});

test('a first load over its limit fails, although the total is inside its own', () => {
	const over = run(0, CSS_BASELINE, FIRST_LOAD + 1000);
	assert.equal(over.code, 1, over.out);
	assert.match(over.out, /the first load is over its limit/);
	const inside = run(0, CSS_BASELINE, FIRST_LOAD - 1000);
	assert.equal(inside.code, 0, inside.out);
});

test('a build over the JS budget fails', () => {
	const r = run(BUDGET + 1000, CSS_BASELINE);
	assert.equal(r.code, 1, r.out);
	assert.match(r.out, /over the budget/);
});

test('every recent track is a multiple of 100, and the hard budget (a ceiling the maintainer approved) holds all tracks', () => {
	// Tracks from plan 0019 on are rounded up to 100 B (the older ones keep their measured figures).
	for (const name of ['versionsAndDisk', 'dockerPage', 'uxPolish', 'hostUpdates', 'autoUpdate', 'signInSetupIcons', 'smallItems', 'dailyFeatures', 'operatorTools', 'environments', 'people', 'appProtection', 'backupTargets', 'databaseEngines', 'databasePooler', 'volumeBackups', 'databaseUpgrade', 'volumeRestoreNotes', 'upgradeFacts', 'openDatabaseWarning', 'processScreens', 'portScreens', 'ipv6State', 'releaseStepWords', 'staticScreens', 'screenFindings', 'accessFindings', 'configFile', 'composeFiles', 'uploadScreens', 'remoteVolumes', 'appTemplates', 'ciSteps', 'previewScreens', 'composeChanges', 'adoptScreens', 'terminalPage', 'terminalHost', 'pushWorker', 'pushDevices', 'mergedBlocks34', 'internalCA', 'alertsPerApp', 'explorerPage'])
		assert.equal(JS_TRACKS[name] % 100, 0, name);
	assert.ok(JS_TRACKS.uxPolish > 0);
	assert.ok(BUDGET >= JS_BASELINE + JS_ALLOWANCE, 'the tracks fit under the hard budget');
	// 500 KB (2026-12-22, ADR 0036); higher for Phase 2, as far as it is measured (2026-12-23; 800 KB set by the maintainer, 2026-12-26, and 1 MB, 2027-01-02, ADR 0042).
	assert.ok(BUDGET <= 1_000_000, 'the hard budget is not raised further without the measured size and its reason, inside the maintainer\'s written approval');
});

// ADR 0042: the terminal chunk counts apart. files: path under _app/immutable to [text, bytes of padding].
function runFiles(files, index = '<!doctype html>') {
	const dir = mkdtempSync(join(tmpdir(), 'size-check-'));
	const imm = join(dir, '_app', 'immutable');
	mkdirSync(join(imm, 'chunks'), { recursive: true });
	mkdirSync(join(imm, 'nodes'), { recursive: true });
	writeFileSync(join(dir, 'index.html'), index);
	for (const [path, [text, pad]] of Object.entries(files)) writeFileSync(join(imm, path), Buffer.concat([Buffer.from(text), randomBytes(pad)]));
	try {
		const r = spawnSync(process.execPath, [script], { env: { ...process.env, SIZE_ROOT: dir }, encoding: 'utf8' });
		return { code: r.status, out: r.stdout + r.stderr };
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
}
const xterm = 'e.className="xterm-helper-textarea";';
const page = ['import("../chunks/T.js");', JS_BASELINE + JS_ALLOWANCE - 1000];

test('the terminal chunk counts apart from the budget, and both are printed with their sum', () => {
	const r = runFiles({ 'nodes/1.js': page, 'chunks/T.js': [xterm, 80_000] });
	assert.equal(r.code, 0, r.out);
	assert.match(r.out, /terminal chunk: 80\.\d KB gzip \(limit 90\.0 KB\); normal use and terminal \d+\.\d KB/);
});

test('a terminal chunk over its limit fails', () => {
	const r = runFiles({ 'chunks/T.js': [xterm, TERMINAL_LIMIT + 500] });
	assert.equal(r.code, 1, r.out);
	assert.match(r.out, /terminal chunk is over its limit/);
});

test('xterm.js anywhere but in the one chunk loaded on demand fails', () => {
	for (const [name, files, index, want] of [
		['a second chunk', { 'chunks/T.js': [xterm, 10], 'chunks/U.js': [xterm, 10] }, undefined, /in 2 files/],
		['a page', { 'nodes/1.js': [xterm, 10] }, undefined, /not a chunk loaded on demand/],
		['preloaded', { 'chunks/T.js': [xterm, 10] }, '<link rel="modulepreload" href="/_app/immutable/chunks/T.js">', /preloaded/],
		['imported', { 'chunks/T.js': [xterm, 10], 'nodes/1.js': ['import{a as b}from"../chunks/T.js";', 10] }, undefined, /statically/],
		['imported for its effect', { 'chunks/T.js': [xterm, 10], 'chunks/L.js': ['import"./T.js";', 10] }, undefined, /statically/]
	]) {
		const r = runFiles(files, index);
		assert.equal(r.code, 1, `${name}: ${r.out}`);
		assert.match(r.out, want, name);
	}
});

test('the budget stays under the ceiling and the terminal limit is 90 KB (ADR 0042)', () => {
	assert.ok(BUDGET <= JS_CEILING);
	assert.equal(JS_CEILING, 1_000_000);
	assert.equal(TERMINAL_LIMIT, 90_000);
});

test('the plain files go last: only a file with a .gz beside it, and then nothing is measured any more', () => {
	const dir = fixtureBuild(1000, 1000);
	try {
		const imm = join(dir, '_app', 'immutable');
		writeFileSync(join(imm, 'a.js.gz'), 'packed');
		const drop = spawnSync(process.execPath, [new URL('./drop-plain.mjs', import.meta.url).pathname], { env: { ...process.env, DROP_ROOT: dir }, encoding: 'utf8' });
		assert.equal(drop.status, 0, drop.stderr);
		assert.deepEqual(['a.js', 'a.js.gz', 'a.css'].map((f) => existsSync(join(imm, f))), [false, true, true]);
		assert.ok(existsSync(join(dir, 'index.html')));
		const size = spawnSync(process.execPath, [script], { env: { ...process.env, SIZE_ROOT: dir }, encoding: 'utf8' });
		assert.equal(size.status, 1);
		assert.match(size.stderr, /plain files are gone/);
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});
