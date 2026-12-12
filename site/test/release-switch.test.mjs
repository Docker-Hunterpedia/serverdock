import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { RELEASE_MARKED, gateReleaseSwitch } from '../scripts/gates.mjs';

// Gate 14 (plan 0024 D7): a fixture repo in a temp folder, in both release states.
const PRE = '<!-- release-switch:pre -->\n> Not released yet.\n<!-- /release-switch:pre -->\n';
const KEYS = ['0123456789abcdef', 'fedcba9876543210'];
const REL = { version: '0.1.0', date: '2026-12-20', key_ids: KEYS };

function repo({ release, stage, files = {}, changelog = '## Unreleased\n', dist = {} }) {
	const root = mkdtempSync(join(tmpdir(), 'sd-switch-'));
	const put = (f, text) => { mkdirSync(dirname(join(root, f)), { recursive: true }); writeFileSync(join(root, f), text); };
	for (const f of RELEASE_MARKED) put(f, release ? `# ${f}\nv0.1.0 ${KEYS.join(' ')}\n` : `# ${f}\n${PRE}`);
	for (const [f, text] of Object.entries(files)) put(f, text);
	put('CHANGELOG.md', changelog);
	put('site/src/data/status.json', JSON.stringify({ stage, release }));
	for (const [f, text] of Object.entries(dist)) put(join('dist', f), text);
	return { root, siteDir: join(root, 'site'), dist: join(root, 'dist') };
}
const run = (opts) => {
	const r = repo(opts);
	try { return gateReleaseSwitch(r.siteDir, r.dist); } finally { rmSync(r.root, { recursive: true, force: true }); }
};

test('gate 14, no release: marked notices and the Pre-release stage pass', () => {
	assert.deepEqual(run({ release: null, stage: 'Pre-release' }), []);
});

test('gate 14, no release: a missing notice, another stage, or a claimed release each fail', () => {
	assert.match(run({ release: null, stage: 'Pre-release', files: { 'README.md': '# no notice\n' } }).join('\n'), /README\.md: no release is published/);
	assert.match(run({ release: null, stage: 'Early' }).join('\n'), /must be "Pre-release"/);
	assert.match(run({ release: null, stage: 'Pre-release', changelog: '## v0.1.1 — 2026-12-21\n\n## v0.1.0 — 2026-12-20\n' }).join('\n'), /claims a release/);
	// The tagged, not yet published first release: its section waits for the flip.
	assert.deepEqual(run({ release: null, stage: 'Pre-release', changelog: '## v0.1.0 — 2026-12-20\n\n## v0.1.0-rc.1 — 2026-12-14\n' }), []);
	// A release candidate heading claims only the rc.
	assert.deepEqual(run({ release: null, stage: 'Pre-release', changelog: '## v0.1.0-rc.1 — 2026-12-14\n\n## Unreleased\n' }), []);
});

test('gate 14, released: a clean flip passes', () => {
	assert.deepEqual(run({ release: REL, stage: 'Early', changelog: '## v0.1.0 — 2026-12-20\n', dist: { 'index.html': '<p>ok</p>' } }), []);
});

test('gate 14, released: every leftover is refused', () => {
	const base = { release: REL, stage: 'Early', changelog: '## v0.1.0 — 2026-12-20\n' };
	assert.match(run({ ...base, files: { 'docs/install.md': `v0.1.0\n${PRE}` } }).join('\n'), /docs\/install\.md: a release is published/);
	assert.match(run({ ...base, stage: 'Pre-release' }).join('\n'), /must not be "Pre-release"/);
	assert.match(run({ ...base, files: { 'SECURITY.md': '# no ids\n' } }).join('\n'), /SECURITY\.md does not contain the release key id/);
	assert.match(run({ ...base, files: { 'README.md': '# no version\n' } }).join('\n'), /README\.md does not mention/);
	assert.match(run({ ...base, changelog: '## Unreleased\n' }).join('\n'), /has 0 "## v0\.1\.0" sections/);
	assert.match(run({ ...base, dist: { 'install/index.html': '<div data-release="pre">x</div>' } }).join('\n'), /pre-release notice is still in the built page/);
	assert.deepEqual(run({ ...base, dist: { 'styleguide/index.html': '<div data-release="pre">x</div>' } }), []);
	assert.match(run({ ...base, release: { ...REL, key_ids: ['short'] } }).join('\n'), /two key ids/);
});

test('gate 14: unbalanced markers fail', () => {
	assert.match(run({ release: null, stage: 'Pre-release', files: { 'README.md': '<!-- release-switch:pre -->\nx\n' } }).join('\n'), /1 release-switch markers open but 0 close/);
});

test('gate 14 passes on this repository as it is', () => {
	assert.deepEqual(gateReleaseSwitch(fileURLToPath(new URL('..', import.meta.url)), fileURLToPath(new URL('../dist', import.meta.url))), []);
});
