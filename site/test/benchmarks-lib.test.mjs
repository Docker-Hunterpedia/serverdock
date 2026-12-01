import { test } from 'node:test';
import assert from 'node:assert/strict';
import { BAND_SOURCE_PHRASES, bandSources, leadingInteger, rowA } from '../src/lib/benchmarks.ts';

test('leadingInteger reads the integer at the start, and throws when there is none', () => {
	assert.equal(leadingInteger('0, in 3 of 3 runs'), 0);
	assert.equal(leadingInteger('20 stages, 3 runs'), 20);
	assert.equal(leadingInteger('007 x'), 7);
	for (const bad of ['', 'about 20', ' 20', '-1', 'x20']) assert.throws(() => leadingInteger(bad), /does not start with an integer/, bad);
});

test('the real rows give the band figures', () => {
	assert.equal(leadingInteger(rowA('zero-downtime').value), 0);
	assert.equal(leadingInteger(rowA('crash-points').value), 20);
	assert.equal(rowA('crash-points').match_value, '20');
	assert.equal(rowA('crash-points').match_label, 'The kill -9 suite ×3');
	assert.equal(rowA('idle-cpu').value, '0.00%');
});

test('bandSources: a fixed phrase per row, dates from the data, no repeats, and unknown ids throw', () => {
	const rows = [
		{ id: 'idle-ram', date: '2026-11-28' }, { id: 'idle-cpu', date: '2026-11-28' },
		{ id: 'zero-downtime', date: '2026-11-27' }, { id: 'crash-points', date: null }, { id: 'other', date: '2026-01-01' },
	];
	assert.deepEqual(bandSources(['idle-ram', 'idle-cpu', 'zero-downtime', 'crash-points'], rows), [
		{ phrase: BAND_SOURCE_PHRASES['idle-ram'], date: '2026-11-28' },
		{ phrase: BAND_SOURCE_PHRASES['zero-downtime'], date: '2026-11-27' },
		{ phrase: BAND_SOURCE_PHRASES['crash-points'], date: null },
	]);
	assert.throws(() => bandSources(['other'], rows), /no source phrase for row "other"/);
	assert.throws(() => bandSources(['zero-downtime'], []), /no Table A row/);
	assert.match(BAND_SOURCE_PHRASES['crash-points'], /kill -9 test suite, 3 runs/);
	assert.deepEqual(bandSources(['idle-ram', 'idle-cpu', 'zero-downtime', 'crash-points']).length, 3);
});
