import type { Plugin } from 'vite';

// xterm.js 6.0.0 styles itself in two ways that the panel's CSP (style-src 'self', internal/api/spa.go) blocks
// (plan 0047 A1): it makes three <style> elements, and DomRendererRowFactory writes the style attribute of a cell
// (24-bit colours and every minimumContrastRatio correction). This plugin rewrites both in the package's
// lib/xterm.mjs: the elements become constructed style sheets, the attribute becomes element.style.cssText, which
// the policy does not cover. It fails the build when the package's text is not what is expected here, so an upgrade
// cannot silently bring a blocked style back. e2e/xterm-proof.spec.ts shows the result in the browsers.

const STYLE_ELEMENTS = 3;
const STYLE_ELEMENT = /(?<![\w$.])([\w$]+(?:\.[\w$]+)*)\.createElement\("style"\)/g;
const ADD_STYLE = /_addStyle\(([\w$]+),([\w$]+)\)\{\1\.setAttribute\("style",`\$\{\1\.getAttribute\("style"\)\|\|""\}\$\{\2\};`\)\}/g;
// After the rewrite the word must not be left as a string at all: no element or attribute of that name can be made.
const LEFT_OVER = /["'`]style["'`]/;

// Stands in for a <style> element as far as xterm.js uses one: it can be appended, its textContent can be set and
// it can be removed. A <template> is never shown. The sheet belongs to the element's document and is applied from
// the first textContent until remove().
export const STYLE_HELPER = `function __sdStyleElement(doc) {
	const el = doc.createElement("template");
	const remove = el.remove;
	let sheet = null, text = "", removed = false;
	Object.defineProperty(el, "textContent", {
		get: () => text,
		set: (value) => {
			text = String(value);
			if (removed) return;
			if (!sheet) {
				sheet = new doc.defaultView.CSSStyleSheet();
				doc.adoptedStyleSheets = [...doc.adoptedStyleSheets, sheet];
			}
			sheet.replaceSync(text);
		}
	});
	el.remove = () => {
		removed = true;
		if (sheet) doc.adoptedStyleSheets = doc.adoptedStyleSheets.filter((s) => s !== sheet);
		sheet = null;
		remove.call(el);
	};
	return el;
}
`;

const fail = (what: string): never => {
	throw new Error(`xterm.js changed: ${what}. Check vite-xterm-csp.ts against the new package; do not loosen the CSP.`);
};

export function patchXterm(code: string): string {
	const elements = code.match(STYLE_ELEMENT)?.length ?? 0;
	if (elements !== STYLE_ELEMENTS) fail(`expected ${STYLE_ELEMENTS} style elements, found ${elements}`);
	const writers = code.match(ADD_STYLE)?.length ?? 0;
	if (writers !== 1) fail(`expected one _addStyle writing the style attribute, found ${writers}`);
	const out = code.replace(STYLE_ELEMENT, '__sdStyleElement($1)').replace(ADD_STYLE, '_addStyle($1,$2){$1.style.cssText+=`$${$2};`}');
	if (LEFT_OVER.test(out)) fail('a style element or style attribute is left after the rewrite');
	return STYLE_HELPER + out;
}

export function xtermWithoutInlineStyle() {
	return {
		name: 'serverdock-xterm-csp',
		enforce: 'pre',
		transform(code: string, id: string) {
			const path = id.replaceAll('\\', '/').split('?')[0];
			if (!/\/@xterm\/xterm\/.*\.[cm]?js$/.test(path)) return;
			if (!path.endsWith('/@xterm/xterm/lib/xterm.mjs')) fail(`the build loads ${path}, only lib/xterm.mjs is rewritten`);
			return { code: patchXterm(code), map: null };
		}
	} satisfies Plugin;
}
