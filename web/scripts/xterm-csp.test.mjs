// The build step that keeps xterm.js inside the panel's CSP (plan 0047 A1), against the installed package.
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import { test } from 'node:test';
import { STYLE_HELPER, patchXterm, xtermWithoutInlineStyle } from '../vite-xterm-csp.ts';

const web = new URL('..', import.meta.url).pathname;
const lib = readFileSync(join(web, 'node_modules/@xterm/xterm/lib/xterm.mjs'), 'utf8');
const ADD_STYLE = 't.setAttribute("style",`${t.getAttribute("style")||""}${e};`)';

test('the installed xterm.mjs is rewritten and keeps no style element or style attribute', () => {
	const out = patchXterm(lib);
	assert.equal(out.match(/__sdStyleElement\([\w$.]+\.(mainDocument|_document)\)/g)?.length, 3);
	assert.equal(out.match(/_addStyle\(t,e\)\{t\.style\.cssText\+=`\$\{e\};`\}/g)?.length, 1);
	assert.doesNotMatch(out, /["'`]style["'`]/);
});

test('the build fails when an expected text is missing, changed or added', () => {
	assert.ok(lib.includes(ADD_STYLE), 'the test text is in the package');
	assert.throws(() => patchXterm(lib.replace('.createElement("style")', '.createElement("div")')), /expected 3 style elements, found 2/);
	assert.throws(() => patchXterm(lib + ';document.createElement("style")'), /found 4/);
	assert.throws(() => patchXterm(lib.replace(ADD_STYLE, 't.setAttribute("style",e)')), /_addStyle/);
	assert.throws(() => patchXterm(lib + ';x.setAttribute("style","a:b")'), /left/);
	assert.throws(() => patchXterm(lib + ";x.createElement('style')"), /left/);
});

test('the plugin patches lib/xterm.mjs only and refuses any other script of the package', () => {
	const { transform } = xtermWithoutInlineStyle();
	assert.ok(transform(lib, '/a/node_modules/@xterm/xterm/lib/xterm.mjs').code.startsWith(STYLE_HELPER));
	assert.throws(() => transform(lib + ' ', '/a/node_modules/@xterm/xterm/lib/xterm.mjs'), /not the file of version/, 'any other text');
	assert.throws(() => transform(lib, '/a/node_modules/@xterm/xterm/lib/xterm.js'), /only lib\/xterm\.mjs/);
	assert.equal(transform('x', '/a/node_modules/@xterm/xterm/css/xterm.css'), undefined);
	assert.equal(transform('x', '/a/src/lib/api.ts'), undefined);
});

test('under the dev server the file is read as it is on disk, so that the same check holds; a build reads it itself', () => {
	const { load, transform } = xtermWithoutInlineStyle();
	const file = join(web, 'node_modules/@xterm/xterm/lib/xterm.mjs');
	const dev = { environment: { mode: 'dev' } };
	assert.equal(load.call(dev, `${file}?v=abc`), lib);
	assert.ok(transform(load.call(dev, file), file).code.startsWith(STYLE_HELPER));
	assert.equal(load.call({ environment: { mode: 'build' } }, file), undefined);
	assert.equal(load.call(dev, join(web, 'src/lib/api.ts')), undefined);
});

test('the style stand-in adopts one constructed sheet and takes it out on remove()', () => {
	class Sheet {
		replaceSync(text) {
			this.text = text;
		}
	}
	let removed = 0;
	const doc = { adoptedStyleSheets: [], defaultView: { CSSStyleSheet: Sheet }, createElement: () => ({ remove: () => removed++ }) };
	const el = new Function(`${STYLE_HELPER};return __sdStyleElement`)()(doc);
	assert.equal(doc.adoptedStyleSheets.length, 0);
	el.textContent = 'a{}';
	el.textContent = 'b{}';
	assert.deepEqual(doc.adoptedStyleSheets.map((s) => s.text), ['b{}']);
	assert.equal(el.textContent, 'b{}');
	el.remove();
	el.textContent = 'c{}';
	assert.equal(doc.adoptedStyleSheets.length, 0, 'nothing comes back after remove()');
	assert.equal(removed, 1);
});

test('only src/lib/terminal/xterm.ts imports xterm.js, and it is only imported dynamically', () => {
	const src = join(web, 'src');
	const files = readdirSync(src, { recursive: true }).filter((f) => /\.(ts|js|svelte)$/.test(f));
	for (const f of files) {
		const code = readFileSync(join(src, f), 'utf8');
		const name = relative(src, join(src, f));
		if (name !== 'lib/terminal/xterm.ts') assert.doesNotMatch(code, /['"]@xterm\//, name);
		assert.doesNotMatch(code, /^\s*(import|export)\s(?!type\s)[^;]*?from\s+['"][^'"]*terminal\/xterm['"]/m, `${name}: use import()`);
	}
});
