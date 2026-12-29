// The reach rule of the Networks page (src/lib/networks/reach.ts), against the table the Go test reads too.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { reaches } from '../src/lib/networks/reach.ts';

const table = JSON.parse(readFileSync(new URL('../src/lib/networks/reach-cases.json', import.meta.url), 'utf8'));
const member = (s) => ({ project: s.split('/')[0], service: s.split('/')[1] });
const nets = table.networks.map((n) => ({ ...n, members: n.members.map(member) }));

test('who reaches whom, both ways', () => {
	for (const [a, b, want] of table.cases) {
		assert.equal(reaches(member(a), member(b), nets), want, `${a} to ${b}`);
		assert.equal(reaches(member(b), member(a), nets), want, `${b} to ${a}`);
	}
});
