// Svelte drops the whitespace at the start and end of a block's or an element's contents, so
// `On{#if next} (next run …){/if}` renders "On(next run …)" and `<span>▲ </span>No target` renders "▲No target" (a
// real-host walk-through found six of these). A space that belongs to the sentence goes in as {' '}, or outside the
// element. This test fails on any {#if}, {:else}, {#each}, {#key} or element (except a visually hidden .sr span, whose
// words a screen reader gets as a separate block) whose contents start with a space before text, or end with a space
// while text follows directly.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join } from 'node:path';
import test from 'node:test';
import { parse } from 'svelte/compiler';

const SRC = new URL('../src', import.meta.url).pathname;
const walk = (d) => readdirSync(d).flatMap((n) => (statSync(join(d, n)).isDirectory() ? walk(join(d, n)) : n.endsWith('.svelte') ? [join(d, n)] : []));

/** The problems in one component's source: "line: what". */
export function blockSpaceProblems(src) {
	const out = [];
	const line = (i) => src.slice(0, i).split('\n').length;
	const check = (fr, after) => {
		const nodes = fr?.nodes ?? [];
		if (!nodes.length) return;
		const first = nodes[0];
		const last = nodes[nodes.length - 1];
		if (first.type === 'Text' && /^[ \t]+\S/.test(first.data)) out.push(`${line(first.start)}: a space at the start of a block is dropped`);
		if (first.type === 'Text' && /^[ \t]+$/.test(first.data) && nodes.length > 1) out.push(`${line(first.start)}: a space at the start of a block is dropped`);
		if (after !== undefined && last.type === 'Text' && /\S[ \t]+$/.test(last.data) && /[^\s<]/.test(after)) out.push(`${line(last.end)}: a space at the end of a block is dropped`);
	};
	const visit = (n) => {
		if (!n || typeof n !== 'object') return;
		if (Array.isArray(n)) return n.forEach(visit);
		const next = src[n.end];
		if (n.type === 'IfBlock') {
			check(n.consequent, n.alternate ? undefined : next);
			if (n.alternate && !(n.alternate.nodes.length === 1 && n.alternate.nodes[0].type === 'IfBlock' && n.alternate.nodes[0].elseif)) check(n.alternate, next);
		} else if (n.type === 'EachBlock') {
			check(n.body, n.fallback ? undefined : next);
			check(n.fallback, next);
		} else if (n.type === 'KeyBlock') check(n.fragment, next);
		else if ((n.type === 'RegularElement' || n.type === 'Component') && !(n.attributes ?? []).some((a) => a.name === 'class' && JSON.stringify(a.value).includes('"sr"'))) check(n.fragment, next);
		for (const [k, v] of Object.entries(n)) if (k !== 'metadata' && k !== 'parent') visit(v);
	};
	visit(parse(src, { modern: true }).fragment);
	return out;
}

test('the checker finds a dropped space and accepts {" "}', () => {
	assert.equal(blockSpaceProblems('<p>On{#if a} (next){/if}</p>').length, 1);
	assert.equal(blockSpaceProblems('<p>Done.{#if a} <b>x</b>{/if}</p>').length, 1);
	assert.equal(blockSpaceProblems('<p>{#if a}x {/if}y</p>').length, 1);
	assert.equal(blockSpaceProblems('<p><span aria-hidden="true">▲ </span>No target.</p>').length, 1);
	assert.equal(blockSpaceProblems('<p>a<b> more</b></p>').length, 1);
	assert.equal(blockSpaceProblems('<button>Roll back<span class="sr"> to #1</span></button>').length, 0);
	assert.equal(blockSpaceProblems("<p>On{#if a}{' '}(next){/if}</p>").length, 0);
	assert.equal(blockSpaceProblems('<p>\n\t{#if a}Signed in. {/if}\n\t{#if b}More.{/if}\n</p>').length, 0);
	assert.equal(blockSpaceProblems('{#if a}\n\t<p>x</p>\n{/if}').length, 0);
});

test('no component drops a space that belongs to its sentence', () => {
	const problems = walk(SRC).flatMap((f) => blockSpaceProblems(readFileSync(f, 'utf8')).map((p) => `${f.slice(SRC.length + 1)}:${p}`));
	assert.deepEqual(problems, []);
});
