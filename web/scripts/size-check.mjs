// The size gates (plans 0003 and 0016). The gzip size of everything under build/_app/immutable:
//  - JS must stay within the budget in size-limits.mjs (plan 0003, raised since: see size-limits.mjs) and within the baseline plus the per-track allowance;
//  - CSS must stay within its baseline plus 8 KB (plan 0016 R5).
// Prints the first-load JS (the files index.html preloads), the total JS and the total CSS.
// Exits 1 over any limit. The limits are in size-limits.mjs. SIZE_ROOT points the check at another
// build directory (the tests use it).
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs';
import { gzipSync, constants } from 'node:zlib';
import { join, relative } from 'node:path';
import { BUDGET, CSS_ALLOWANCE, CSS_BASELINE, JS_ALLOWANCE, JS_BASELINE, FIRST_LOAD } from './size-limits.mjs';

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
const total = js.reduce((sum, f) => sum + gz(f), 0);
const cssTotal = css.reduce((sum, f) => sum + gz(f), 0);

const index = readFileSync(join(root, 'index.html'), 'utf8');
const preloaded = new Set([...index.matchAll(/href="\/(_app\/immutable\/[^"]+\.js)"/g)].map((m) => m[1]));
const firstLoad = js.filter((f) => preloaded.has(relative(root, f))).reduce((sum, f) => sum + gz(f), 0);

const kb = (n) => (n / 1000).toFixed(1) + ' KB';
console.log(`js size: ${js.length} files, first load ${kb(firstLoad)} gzip, total ${kb(total)} gzip (budget ${kb(BUDGET)}, baseline ${kb(JS_BASELINE)} + ${kb(JS_ALLOWANCE)})`);
console.log(`css size: ${css.length} files, total ${kb(cssTotal)} gzip (baseline ${kb(CSS_BASELINE)} + ${kb(CSS_ALLOWANCE)})`);

let failed = false;
if (firstLoad > FIRST_LOAD) {
	console.error(`js size: the first load is over its limit of ${kb(FIRST_LOAD)} by ${kb(firstLoad - FIRST_LOAD)}`);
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
