import assert from 'node:assert/strict';
import test from 'node:test';
import { acceptNames, lastServiceLines } from '../src/lib/sharedvars.ts';

test('the names a refused environment copy lists', () => {
	assert.deepEqual(acceptNames('the new environment would use production’s database through these project variables: DB_URL, PW; name them in accept_shared to go on'), ['DB_URL', 'PW']);
	assert.deepEqual(acceptNames('a project named shop-staging already exists'), []);
});

test('what a delete of the last service says about variables', () => {
	const sets = { scopes: [{ scope: 'project', variables: [{ name: 'A' }] }, { scope: 'environment', variables: [{ name: 'B' }, { name: 'C' }] }] };
	assert.match(lastServiceLines(sets, false)[0], /3 shared variables/);
	assert.match(lastServiceLines(sets, true)[0], /2 shared variables with it/);
	assert.deepEqual(lastServiceLines(undefined, false), []);
});
