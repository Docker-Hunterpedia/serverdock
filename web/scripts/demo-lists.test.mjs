// Every action the dashboard calls has a decision in the public demo: a read with a sample, a playing button, or refused.
// A new action without one fails here, in the pull request that adds it.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { test } from 'node:test';
import { createDemo } from '../demo/answer.mjs';
import { PLAYING, REFUSED } from '../demo/lists.mjs';

const web = fileURLToPath(new URL('..', import.meta.url));
const api = JSON.parse(readFileSync(join(web, '../docs/api/openapi.json'), 'utf8'));
const risk = Object.fromEntries(Object.entries(api.paths).filter(([p]) => p.includes('/actions/')).map(([p, v]) => [p.split('/actions/')[1], v.post['x-sd-risk']]));
// Called by the dashboard and not in the API document; both only read.
const UNDOCUMENTED = ['housekeeping.disk', 'settings.summary'];

const source = readdirSync(join(web, 'src'), { recursive: true })
	.filter((f) => /\.(ts|svelte)$/.test(f) && !f.endsWith('api-types.ts'))
	.map((f) => readFileSync(join(web, 'src', f), 'utf8'))
	.join('\n');
const called = [...Object.keys(risk), ...UNDOCUMENTED].filter((name) => ["'", '"', '`'].some((q) => source.includes(q + name + q)));

/** What is wrong with the decisions for these actions, given the samples there are. */
function faults(actions, samples) {
	const out = [];
	for (const name of actions) {
		const read = risk[name] === 'read' || UNDOCUMENTED.includes(name);
		if (PLAYING.has(name) && REFUSED.has(name)) out.push(`${name}: both playing and refused`);
		if (PLAYING.has(name) || REFUSED.has(name)) {
			if (read) out.push(`${name}: a read that is not answered with a sample`);
		} else if (!samples.has(name)) out.push(`${name}: no decision; give it a sample (demo/data-pages.mjs) or list it in demo/lists.mjs`);
		else if (!read) out.push(`${name}: a sample for a change, so list it in demo/lists.mjs`);
	}
	return out;
}

const samples = new Set(Object.keys(createDemo().reads));

test('every action the dashboard calls is a read with a sample, a playing button or refused', () => {
	assert.ok(called.length > 300, `found only ${called.length} actions in web/src`);
	assert.deepEqual(faults(called, samples), []);
});

test('the lists name only actions there are', () => {
	for (const name of [...PLAYING, ...REFUSED]) assert.ok(risk[name] && risk[name] !== 'read', name);
});

test('the check fails for a removed sample and for an unknown action', () => {
	const fewer = new Set(samples);
	fewer.delete('services.list');
	assert.match(faults(called, fewer).join(), /services\.list: no decision/);
	assert.match(faults(['brand.new'], samples).join(), /brand\.new: no decision/);
});
