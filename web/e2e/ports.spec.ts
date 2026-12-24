import { expect, test } from '@playwright/test';
import { freePort } from './server.ts';

// A worker lives through hundreds of tests, each with two ports of its own: it must never run out of them
// (it did after 221 tests, and looked for the next one until its memory was full).
test('a worker gets free ports for as many tests as it runs, none of them given a moment ago', async ({}, info) => {
	test.skip(info.project.name !== 'desktop', 'no browser in this test: once is enough');
	const got: number[] = [];
	for (let i = 0; i < 1500; i++) got.push(await freePort());
	for (let i = 0; i < got.length; i++) expect(got.slice(Math.max(0, i - 99), i)).not.toContain(got[i]);
	expect(new Set(got.map((p) => (p >> 1) % 16)).size).toBe(1); // all in this worker's lane
});
