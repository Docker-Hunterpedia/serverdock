import assert from 'node:assert/strict';
import { test } from 'node:test';
import { liftLines, lockResult, lockedSentence } from '../src/lib/lock.ts';

test('the banner says since when, who and why, and what still works', () => {
	const l = { at: '2026-12-23T23:30:00Z', by: 'anna', reason: 'No deploys before the fair' };
	assert.equal(lockedSentence(l), " since 23 December by anna: 'No deploys before the fair'. New versions are refused. Restart, Stop and Start work.");
	assert.equal(lockedSentence({ at: l.at, reason: 'x' }).startsWith(" since 23 December: 'x'."), true);
});

test('the result says what was cancelled and what still runs', () => {
	assert.equal(lockResult('shop/web', {}), 'shop/web is locked.');
	assert.equal(
		lockResult('shop/web', { cancelled_deploys: [7], cancelled_builds: [3], running_deploy: 6, running_build: 2 }),
		'shop/web is locked. Cancelled: deploy #7, build #3. Deploy #6 still runs and finishes. Build #2 still runs, and is not deployed.'
	);
});

test('lifting deploys nothing, and says what was missed', () => {
	assert.deepEqual(liftLines({}), ['Nothing is deployed now. New versions can go live again.']);
	assert.equal(liftLines({ refused_push: { at: '', commit: 'a1b2c3d4e5', reason: 'locked' } })[1], 'The push of a1b2c3d was not deployed; use Deploy for the newest commit.');
	assert.equal(liftLines({ refused_push: { at: '', reason: 'stopped' } }).length, 1);
	assert.equal(liftLines({ auto_update: { enabled: true, paused: false } })[1], 'Automatic updates go on in their next window.');
	assert.equal(liftLines({ auto_update: { enabled: true, paused: true } }).length, 1);
});
