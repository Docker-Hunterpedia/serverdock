// The size gates (plans 0003 and 0016). The gzip size of everything under build/_app/immutable:
//  - JS must stay within the budget in size-limits.mjs (plan 0003, raised since: see size-limits.mjs) and within the baseline plus the per-track allowance;
//  - CSS must stay within its baseline plus the allowance in size-limits.mjs.
// The terminal chunk (ADR 0042) is left out of the JS budget and has its own limit. It is the one file under chunks/ that carries
// xterm.js's code, is not preloaded and is not imported statically; xterm.js's code anywhere else fails the check.
// Prints the first-load JS (the files index.html preloads), the JS of normal use, the terminal chunk, their sum and the total CSS.
// Exits 1 over any limit. The limits are in size-limits.mjs. SIZE_ROOT points the check at another
// build directory (the tests use it).
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { gzipSync, constants } from 'node:zlib';
import { join, relative } from 'node:path';
import { BUDGET, CSS_ALLOWANCE, CSS_BASELINE, JS_ALLOWANCE, JS_BASELINE, TERMINAL_LIMIT, FIRST_LOAD } from './size-limits.mjs';

const root = process.env.SIZE_ROOT ?? new URL('../build', import.meta.url).pathname;

function walk(dir) {
	return readdirSync(dir).flatMap((name) => {
		const p = join(dir, name);
		return statSync(p).isDirectory() ? walk(p) : [p];
	});
}
const gz = (file) => gzipSync(readFileSync(file), { level: constants.Z_BEST_COMPRESSION }).length;
if (walk(root).some((f) => /\.(js|css)\.gz$/.test(f) && !existsSync(f.slice(0, -3)))) {
	console.error('size check: the plain files are gone (the build removes them last); it measures only as part of "npm run build"');
	process.exit(1);
}

const files = walk(join(root, '_app', 'immutable'));
const js = files.filter((f) => f.endsWith('.js'));
const css = files.filter((f) => f.endsWith('.css'));
const cssTotal = css.reduce((sum, f) => sum + gz(f), 0);

const index = readFileSync(join(root, 'index.html'), 'utf8');
const preloaded = new Set([...index.matchAll(/href="\/(_app\/immutable\/[^"]+\.js)"/g)].map((m) => m[1]));
const firstLoad = js.filter((f) => preloaded.has(relative(root, f))).reduce((sum, f) => sum + gz(f), 0);

// Class names xterm.js sets on its own elements; they survive minification. Our code must not spell them out.
const XTERM = /xterm-helper-textarea|xterm-accessibility/;
const source = new Map(js.map((f) => [relative(root, f), readFileSync(f, 'utf8')]));
const xterm = [...source.keys()].filter((name) => XTERM.test(source.get(name)));
const misplaced = [];
if (xterm.length > 1) misplaced.push(`it is in ${xterm.length} files: ${xterm.join(', ')}`);
for (const name of xterm) {
	if (!name.startsWith('_app/immutable/chunks/')) misplaced.push(`${name} is not a chunk loaded on demand`);
	if (preloaded.has(name)) misplaced.push(`${name} is preloaded by index.html`);
	// A static import is `from"./x.js"` or `import"./x.js"`; a dynamic one has a bracket before the string.
	const file = name.split('/').pop().replaceAll('.', '\\.');
	const statically = new RegExp(`(?:from|import)\\s*["'][^"']*/${file}["']`);
	for (const [other, code] of source) if (other !== name && statically.test(code)) misplaced.push(`${other} imports ${name} statically`);
}
const terminal = misplaced.length === 0 && xterm.length === 1 ? gz(join(root, xterm[0])) : 0;
// The service worker is a plain file outside _app/immutable; it is script a browser downloads all the same.
const worker = existsSync(join(root, 'sw.js')) ? gz(join(root, 'sw.js')) : 0;
const total = js.reduce((sum, f) => sum + gz(f), 0) - terminal + worker;

const kb = (n) => (n / 1000).toFixed(1) + ' KB';
console.log(`js size: ${js.length} files, first load ${kb(firstLoad)} gzip, normal use ${kb(total)} gzip (budget ${kb(BUDGET)}, baseline ${kb(JS_BASELINE)} + ${kb(JS_ALLOWANCE)})`);
console.log(`terminal chunk: ${kb(terminal)} gzip (limit ${kb(TERMINAL_LIMIT)}); normal use and terminal ${kb(total + terminal)}`);
console.log(`css size: ${css.length} files, total ${kb(cssTotal)} gzip (baseline ${kb(CSS_BASELINE)} + ${kb(CSS_ALLOWANCE)})`);

let failed = false;
if (firstLoad > FIRST_LOAD) {
	console.error(`js size: the first load is over its limit of ${kb(FIRST_LOAD)} by ${kb(firstLoad - FIRST_LOAD)}`);
	failed = true;
}
for (const why of misplaced) {
	console.error(`js size: xterm.js outside the terminal chunk: ${why}`);
	failed = true;
}
if (terminal > TERMINAL_LIMIT) {
	console.error(`js size: the terminal chunk is over its limit by ${kb(terminal - TERMINAL_LIMIT)}`);
	failed = true;
}
if (total > BUDGET) {
	console.error(`js size: over the budget by ${kb(total - BUDGET)}`);
	failed = true;
}
if (total > JS_BASELINE + JS_ALLOWANCE) {
	console.error(`js size: over the baseline allowance by ${kb(total - JS_BASELINE - JS_ALLOWANCE)}`);
	failed = true;
}
if (cssTotal > CSS_BASELINE + CSS_ALLOWANCE) {
	console.error(`css size: over the baseline allowance by ${kb(cssTotal - CSS_BASELINE - CSS_ALLOWANCE)}`);
	failed = true;
}
if (failed) process.exit(1);
