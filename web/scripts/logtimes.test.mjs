import assert from 'node:assert/strict';
import { test } from 'node:test';
import { clockDiffers, fieldTime, linkFields, span, timeParams, yourTime } from '../src/lib/logtimes.ts';

test('the fields are UTC and To includes its second', () => {
	const from = fieldTime('2026-12-23T14:02');
	const to = fieldTime('2026-12-23T14:02:00');
	assert.equal(from.toISOString(), '2026-12-23T14:02:00.000Z');
	assert.deepEqual(timeParams(from, to), { since: '2026-12-23T14:02:00.000Z', until: '2026-12-23T14:02:01.000Z' });
	assert.deepEqual(timeParams(undefined, undefined), {});
	assert.equal(fieldTime(''), undefined);
	assert.equal(fieldTime('tomorrow'), undefined);
});

test('a link fills the fields, and its end is not one second later', () => {
	assert.deepEqual(linkFields('2026-12-23T13:57:00.000Z', '2026-12-23T14:02:10.000Z'), { from: '2026-12-23T13:57:00', to: '2026-12-23T14:02:09' });
	assert.deepEqual(linkFields(null, '2026-12-23T14:02:10.500Z'), { from: '', to: '2026-12-23T14:02:10' });
	assert.equal(linkFields('yesterday', null), null);
	assert.equal(linkFields(null, '14:00'), null);
});

test('the read time is named, with days when they differ', () => {
	const a = new Date('2026-12-23T14:02:00Z');
	assert.equal(span(a, new Date('2026-12-23T14:05:00Z')), 'from 14:02:00 to 14:05:00 UTC');
	assert.equal(span(a, new Date('2026-12-24T01:00:00Z')), 'from 2026-12-23 14:02:00 to 2026-12-24 01:00:00 UTC');
	assert.equal(span(a, undefined), 'from 14:02:00 UTC on');
	assert.equal(span(undefined, a), 'up to 14:02:00 UTC');
});

test('the person’s own time is said only off UTC', () => {
	const a = new Date('2026-12-23T14:02:00Z');
	const zone = process.env.TZ;
	try {
		process.env.TZ = 'UTC';
		assert.equal(yourTime(a, undefined), '');
		process.env.TZ = 'Asia/Damascus';
		assert.equal(yourTime(a, new Date('2026-12-23T14:05:07Z')), 'That is 17:02 to 17:05:07 your time.');
		assert.equal(yourTime(new Date('2026-12-23T22:00:00Z'), undefined), 'That is from 2026-12-24 01:00 your time.');
		assert.equal(yourTime(undefined, undefined), '');
	} finally {
		process.env.TZ = zone ?? '';
		if (zone === undefined) delete process.env.TZ;
	}
});

test('a clock that differs', () => {
	assert.equal(clockDiffers(240), '4 min ahead');
	assert.equal(clockDiffers(-40), '40 s behind');
});
