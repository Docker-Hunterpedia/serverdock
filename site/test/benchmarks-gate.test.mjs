import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gateBenchmarks, hasValue, headingAnchors, headingSlug } from '../scripts/gates.mjs';

const DOC = '# Notes\n\n## Footprint\n\n| S2 (CI) | **54.0** median |\n| S9 | 154.0 and 54.05 |\n\nS4 is 46.5, then 7.\n\n## Footprint\n';
const row = (over = {}) => ({
	id: 'a', label: 'L', value: '54.0 MB', match_label: 'S2 (CI)', match_value: '54.0',
	source_path: 'docs/r.md', source_anchor: 'footprint', primary_url: 'https://example.com/x',
	environment: 'e', commit: null, date: '2026-11-28', ...over,
});

/** A repo root with docs/r.md and site/src/data/benchmarks.json. */
function build(rows, { doc = DOC, extra = {} } = {}) {
	const root = mkdtempSync(join(tmpdir(), 'bench-gate-'));
	const put = (p, c) => {
		mkdirSync(dirname(join(root, p)), { recursive: true });
		writeFileSync(join(root, p), c);
	};
	if (doc !== null) put('docs/r.md', doc);
	put('site/src/data/benchmarks.json', JSON.stringify({ asOf: '2026-11-29', tableA: rows, tableB: rows.map((r) => ({ ...r, id: r.id + 'b' })), notMeasured: [{ id: 'n', label: 'x', why: 'y' }], ...extra }));
	return root;
}
const run = (rows, opts) => {
	const root = build(rows, opts);
	try { return gateBenchmarks(join(root, 'site')); } finally { rmSync(root, { recursive: true, force: true }); }
};

test('a good row passes', () => assert.deepEqual(run([row()]), []));

test('a missing source file fails, and so does a path that leaves the repository', () => {
	assert.match(run([row({ source_path: 'docs/none.md' })]).join(), /does not exist/);
	assert.match(run([row({ source_path: '../outside.md' })]).join(), /does not exist/);
	assert.match(run([row()], { doc: null }).join(), /does not exist/);
});

test('the value on a different line from the label fails', () => {
	const errs = run([row({ match_label: 'S2 (CI)', match_value: '46.5' })]);
	assert.match(errs.join(), /match_value is not on the line with match_label/);
});

test('a label that is not in the file fails', () => {
	assert.match(run([row({ match_label: 'nowhere' })]).join(), /match_label is not in/);
});

test('a missing anchor fails; a repeated heading gets -1', () => {
	assert.match(run([row({ source_anchor: 'nope' })]).join(), /no heading .* gives the anchor #nope/);
	assert.deepEqual(run([row({ source_anchor: 'footprint-1' })]), []);
});

test('a value that matches only inside a longer number fails (54.0 against 154.0 and 54.05)', () => {
	const doc = '## H\n| S9 (CI) | 154.0 and 54.05 and 1,54.0 |\n';
	assert.match(run([row({ match_label: 'S9 (CI)', match_value: '54.0', source_anchor: 'h' })], { doc }).join(), /match_value is not on the line/);
	assert.deepEqual(run([row({ match_label: 'S9 (CI)', match_value: '54.0', source_anchor: 'h' })], { doc: '## H\n| S9 (CI) | 154.0 and **54.0** |\n' }), []);
});

test('hasValue: token boundaries', () => {
	assert.equal(hasValue('x 54.0 y', '54.0'), true);
	assert.equal(hasValue('(54.0)', '54.0'), true);
	assert.equal(hasValue('154.0', '54.0'), false);
	assert.equal(hasValue('54.05', '54.0'), false);
	assert.equal(hasValue('54.0, 54.8', '54.0'), false);
	assert.equal(hasValue('a 154.0 b 54.0 c', '54.0'), true);
	assert.equal(hasValue('x', ''), false);
});

test('a label that is on two lines is ambiguous and fails, even when both lines carry the value', () => {
	const doc = '## H\n| min | 2 GB here |\n| min | 2 GB there |\n';
	assert.match(run([row({ match_label: 'min', match_value: '2 GB', value: '2 GB', source_anchor: 'h' })], { doc }).join(), /is on 2 lines/);
	// A label unique to the cited line passes even when another line carries the same value.
	const doc2 = '## H\n| other | 2 GB |\n| min | 2 GB |\n';
	assert.deepEqual(run([row({ match_label: '| min |', match_value: '2 GB', value: '2 GB', source_anchor: 'h' })], { doc: doc2 }), []);
});

test('the displayed value must contain match_value (a dash and " to " are the same)', () => {
	assert.match(run([row({ value: '55.0 MB' })]).join(), /displayed value does not contain match_value/);
	// token boundaries apply to the displayed value too
	assert.match(run([row({ value: '154.0 MB' })]).join(), /displayed value does not contain match_value/);
	const doc = '## H\n| S2 (CI) | 800–850 MiB |\n';
	assert.deepEqual(run([row({ match_value: '800–850 MiB', value: '800 to 850 MiB', source_anchor: 'h' })], { doc }), []);
	assert.deepEqual(run([row({ match_value: '800 to 850 MiB', value: '800–850 MiB', source_anchor: 'h' })], { doc: '## H\n| S2 (CI) | 800 to 850 MiB |\n' }), []);
});

test('fail closed: a benchmarks.json that is null, a list or invalid is an error', () => {
	for (const body of ['null', '[]', '{bad', '"x"']) {
		const root = mkdtempSync(join(tmpdir(), 'bench-gate-'));
		try {
			mkdirSync(join(root, 'site', 'src', 'data'), { recursive: true });
			writeFileSync(join(root, 'site', 'src', 'data', 'benchmarks.json'), body);
			assert.notEqual(gateBenchmarks(join(root, 'site')).length, 0, body);
		} finally { rmSync(root, { recursive: true, force: true }); }
	}
});

test('a symlink inside the repository that points outside it is rejected', () => {
	const outside = mkdtempSync(join(tmpdir(), 'bench-outside-'));
	const root = build([row({ source_path: 'docs/link.md' })]);
	try {
		writeFileSync(join(outside, 'x.md'), DOC);
		symlinkSync(join(outside, 'x.md'), join(root, 'docs', 'link.md'));
		assert.match(gateBenchmarks(join(root, 'site')).join(), /does not exist in the repository/);
	} finally { rmSync(root, { recursive: true, force: true }); rmSync(outside, { recursive: true, force: true }); }
});

test('headingSlug follows GitHub: links, punctuation, case', () => {
	assert.equal(headingSlug('Coolify ([coollabsio/coolify](https://github.com/coollabsio/coolify))'), 'coolify-coollabsiocoolify');
	assert.equal(headingSlug('Restart outage (QM3a-9)'), 'restart-outage-qm3a-9');
	assert.equal(headingSlug('The snake_case name'), 'the-snake_case-name');
	assert.equal(headingSlug('M3a: outage while `x` is killed'), 'm3a-outage-while-x-is-killed');
	assert.ok(headingAnchors('```\n# in a fence\n```\n# Real\n').has('real'));
	assert.ok(!headingAnchors('```\n# in a fence\n```\n').has('in-a-fence'));
});

test('bad shapes fail: unknown key, null value, duplicate id, http URL, bad date', () => {
	assert.match(run([row({ extra: 1 })]).join(), /keys must be exactly/);
	assert.match(run([row({ value: null })]).join(), /value must be a non-empty string/);
	assert.match(run([row(), row()]).join(), /duplicate id/);
	assert.match(run([row({ primary_url: 'http://example.com' })]).join(), /must be https/);
	assert.match(run([row({ date: '28/11/2026' })]).join(), /YYYY-MM-DD/);
});

test('the real benchmarks.json passes against the real research files', () => {
	const site = fileURLToPath(new URL('..', import.meta.url));
	assert.deepEqual(gateBenchmarks(site), []);
});
