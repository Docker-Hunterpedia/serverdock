// Tests for contrast-check.mjs (plan 0016 step 1): the real app.css passes, a deliberately bad pair in a
// fixture fails, and a literal colour in a fixture component fails. Run by `npm run check` (node --test).
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { appCssLiterals, checkTokens, parseRules, ratio, run, svelteLiterals, tokens, usageViolations } from './contrast-check.mjs';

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

test('the forced-dark attribute block carries the same tokens as the dark media block, in both contrasts (plan 0020 D4)', () => {
	const css = readFileSync(new URL('../src/app.css', import.meta.url), 'utf8');
	const rules = parseRules(css);
	const plain = rules.filter((r) => r.selector.replace(/\s+/g, '') === ":root[data-theme='dark']" && r.body.includes('--bg'));
	const media = rules.filter((r) => r.selector.replace(/\s+/g, '') === ":root:not([data-theme='light'])" && r.body.includes('--bg'));
	assert.equal(plain[0].body.replace(/\s+/g, ''), media[0].body.replace(/\s+/g, ''));
	const plainMore = rules.filter((r) => r.selector.replace(/\s+/g, '') === ":root[data-theme='dark']" && r.body.includes('--on-accent'));
	const mediaMore = rules.filter((r) => r.selector.replace(/\s+/g, '') === ":root:not([data-theme='light'])" && r.body.includes('--on-accent'));
	assert.equal(plainMore.at(-1).body.replace(/\s+/g, ''), mediaMore.at(-1).body.replace(/\s+/g, ''));
});

test('a bad token in the forced-dark block fails the contrast check', () => {
	const css = readFileSync(new URL('../src/app.css', import.meta.url), 'utf8');
	const bad = css.replace("\t--ok: #4ade80;\n}\n:root[data-theme='light']", "\t--ok: #4ade80;\n\t--faint: #1c1c1c;\n}\n:root[data-theme='light']");
	assert.notEqual(bad, css);
	assert.ok(checkTokens(bad).some((f) => f.startsWith('dark:') && f.includes('faint')), 'a bad forced-dark token was not caught');
});

test('the status tokens are in every theme and pass their pairs (plan 0025 D1)', () => {
	const css = readFileSync(new URL('../src/app.css', import.meta.url), 'utf8');
	assert.equal(tokens(css).red, '#b42318');
	assert.equal(tokens(css, { dark: true }).amber, '#f5b83d');
	assert.equal(tokens(css, { more: true }).info, '#1e3a8a');
	assert.equal(tokens(css, { dark: true, more: true }).ok, '#86efac');
	assert.deepEqual(checkTokens(css), []);
});

test('a status token that is too light for its surface fails', () => {
	const css = readFileSync(new URL('../src/app.css', import.meta.url), 'utf8').replace('--amber: #a15c00', '--amber: #f5b83d');
	assert.ok(checkTokens(css).some((f) => f.includes('amber icon and border on')), 'amber on a light surface');
});

test('amber, info and ok as text colour fail; icon tones, borders and red text pass (plan 0025 usage gate)', () => {
	const fails = (css) => usageViolations(css, 'f.svelte');
	assert.equal(fails('.note { color: var(--amber) }').length, 1);
	assert.match(fails('.note { color: var(--amber) }')[0], /`\.note` uses `--amber` as text colour; amber is icon and border only/);
	assert.equal(fails('.note { color: var(--info) }').length, 1);
	assert.equal(fails('.note { color: var(--ok) }').length, 1);
	assert.equal(fails('.note { background: var(--amber); }').length, 1, 'a fill is not an icon tone');
	assert.equal(fails(':root { --tone: var(--amber) } .note { color: var(--tone) }').length, 1, 'through a custom property');
	assert.deepEqual(fails('.icon-warn { color: var(--amber) }'), []);
	assert.deepEqual(fails('.icon-warn, .icon-high { color: var(--amber) } .icon-info { color: var(--info) } .icon-ok { color: var(--ok) }'), []);
	assert.deepEqual(fails('.alert { border-color: var(--amber) }'), []);
	assert.deepEqual(fails('.cell.cur { box-shadow: 0 0 0 2px var(--accent) }'), []);
	assert.deepEqual(fails('.box { outline: 2px solid var(--info) }'), []);
	assert.deepEqual(fails('.error { color: var(--red) }'), []);
});
