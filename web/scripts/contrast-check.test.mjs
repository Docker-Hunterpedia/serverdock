// Tests for contrast-check.mjs (plan 0016 step 1): the real app.css passes, a deliberately bad pair in a
// fixture fails, and a literal colour in a fixture component fails. Run by `npm run check` (node --test).
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { appCssLiterals, checkTokens, ratio, run, svelteLiterals, tokens } from './contrast-check.mjs';

const fixture = (name) => readFileSync(new URL(`./fixtures/${name}`, import.meta.url), 'utf8');
const webDir = fileURLToPath(new URL('..', import.meta.url));

test('the contrast ratio of black on white is 21:1', () => {
	assert.equal(Math.round(ratio([0, 0, 0], [255, 255, 255])), 21);
});

test('the real app.css and components pass every check', () => {
	assert.deepEqual(run(webDir), []);
});

test('the dark and increased-contrast token sets are read, not just the light one', () => {
	const css = readFileSync(new URL('../src/app.css', import.meta.url), 'utf8');
	assert.equal(tokens(css).bg, '#f4f4f2');
	assert.equal(tokens(css, { dark: true }).bg, '#121212');
	assert.equal(tokens(css, { more: true }).text, '#000000');
	assert.equal(tokens(css, { dark: true, more: true }).text, '#ffffff');
	assert.equal(tokens(css, { dark: true, more: true }).bg, '#121212'); // inherited from the dark block
});

test('a deliberately bad pair in a fixture fails', () => {
	const failures = checkTokens(fixture('bad-pair.css'));
	assert.ok(failures.some((f) => f.includes('faint text on bg')), failures.join('\n'));
	assert.ok(failures.length > 0);
});

test('a literal #fff in a fixture component fails', () => {
	assert.deepEqual(svelteLiterals(fixture('literal-hex.svelte')), ['color: #fff']);
});

test('a named colour and a hard-coded fill in fixture components fail', () => {
	assert.deepEqual(svelteLiterals(fixture('literal-named.svelte')), ['border: red']);
	assert.equal(svelteLiterals(fixture('literal-attr.svelte')).length, 1);
});

test('a component that uses only tokens, transparent and system colours passes', () => {
	assert.deepEqual(svelteLiterals(fixture('clean.svelte')), []);
});

test('a literal colour outside the token blocks of app.css fails, inside them passes', () => {
	assert.equal(appCssLiterals('a { color: var(--text) } :root { --x: #fff }').length, 0);
	assert.equal(appCssLiterals('a { color: #fff }').length, 1);
	assert.equal(appCssLiterals('@media (forced-colors: active) { a { color: CanvasText } }').length, 0);
});
