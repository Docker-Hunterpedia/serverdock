// Where the focus goes after a dialog (src/lib/opener.ts): never to nowhere, and never away from where somebody put it.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { stripTypeScriptTypes } from 'node:module';
import test from 'node:test';

const source = stripTypeScriptTypes(readFileSync(new URL('../src/lib/opener.ts', import.meta.url), 'utf8'));
const { giveFocus } = await import(`data:text/javascript,${encodeURIComponent(source)}`);

function control() {
	const el = {
		isConnected: true,
		disabled: false,
		matches: () => el.disabled,
		getClientRects: () => [1],
		closest: () => null,
		setAttribute() {},
		focus: () => void (document.activeElement = el)
	};
	return el;
}
let changed;
globalThis.MutationObserver = class {
	constructor(fn) {
		changed = fn;
	}
	observe() {}
	disconnect() {}
};
globalThis.addEventListener = globalThis.removeEventListener = () => {};
globalThis.document = { body: {}, querySelector: () => null };
const tick = () => new Promise((r) => setTimeout(r, 5));

test('an opener that cannot take focus: it goes to the card, unless somebody has put it elsewhere', () => {
	const [opener, home, other] = [control(), control(), control()];
	opener.disabled = true;
	document.activeElement = document.body;
	giveFocus(opener, home);
	assert.equal(document.activeElement, home);
	document.activeElement = other;
	giveFocus(opener, home);
	assert.equal(document.activeElement, other);
});

test('an opener that goes a moment later: the card gets the focus only when it was lost', async () => {
	for (const elsewhere of [false, true]) {
		const [opener, home, other] = [control(), control(), control()];
		giveFocus(opener, home);
		assert.equal(document.activeElement, opener);
		opener.isConnected = false;
		document.activeElement = elsewhere ? other : document.body;
		changed();
		await tick();
		assert.equal(document.activeElement, elsewhere ? other : home);
	}
});
