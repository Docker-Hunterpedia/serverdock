// The reach rule of the Networks page (src/lib/networks/reach.ts), against the table the Go test reads too.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { reaches, verdict } from '../src/lib/networks/reach.ts';

const table = JSON.parse(readFileSync(new URL('../src/lib/networks/reach-cases.json', import.meta.url), 'utf8'));
const member = (s) => ({ project: s.split('/')[0], service: s.split('/')[1] });
const nets = table.networks.map((n) => ({ ...n, members: n.members.map(member) }));

test('who reaches whom, both ways', () => {
	for (const [a, b, want] of table.cases) {
		assert.equal(reaches(member(a), member(b), nets), want, `${a} to ${b}`);
		assert.equal(reaches(member(b), member(a), nets), want, `${b} to ${a}`);
	}
});

test('a "no" is said only when it is applied and nothing is known that breaks it', () => {
	const web = { name: 'web' };
	const db = { name: 'db' };
	assert.equal(verdict(false, web, db).cell, 'no');
	assert.equal(verdict(true, web, { ...db, pending: true }).cell, 'yes');
	assert.deepEqual(verdict(false, web, { ...db, pending: true }), { cell: 'not_yet', why: 'The change is not applied to db yet.' });
	assert.deepEqual(verdict(false, { ...web, doubt: 'web has an IPv6 address' }, db), { cell: 'not_certain', why: 'web has an IPv6 address.' });
	assert.equal(verdict(false, web, db, 'The server could not be asked.').cell, 'not_certain');
});
