// Every page of the panel is in e2e/routes.json, which e2e/axe-routes.spec.ts walks with axe (plan 0047 47-F4). A new
// page without an entry fails here, and an entry without a page too.
import assert from 'node:assert/strict';
import { globSync, readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { posix, sep } from 'node:path';

const root = new URL('..', import.meta.url);

test('the list of routes for axe is the list of route files', () => {
	const files = globSync(['**/+page.svelte', '**/+page@*.svelte'], { cwd: fileURLToPath(new URL('src/routes', root)) })
		.map((f) => posix.dirname(f.split(sep).join('/')))
		.sort();
	const listed = Object.keys(JSON.parse(readFileSync(new URL('e2e/routes.json', root), 'utf8'))).sort();
	assert.deepEqual(listed, files, 'e2e/routes.json and src/routes differ: give every page an entry there');
});
