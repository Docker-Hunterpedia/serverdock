import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync, readdirSync } from 'node:fs';

const read = (rel) => readFileSync(new URL(rel, import.meta.url), 'utf8');
const tokensCss = read('../src/styles/tokens.css');

// Take the body of the first block that starts with `opener` (brace matching).
function block(css, opener, from = 0) {
	const at = css.indexOf(opener, from);
	assert.ok(at >= 0, `${opener} not found`);
	let depth = 0;
	for (let i = css.indexOf('{', at); i < css.length; i++) {
		if (css[i] === '{') depth++;
		if (css[i] === '}' && --depth === 0) return css.slice(css.indexOf('{', at) + 1, i);
	}
	throw new Error('unbalanced');
}
function vars(body) {
	const out = {};
	for (const m of body.matchAll(/(--[a-z0-9-]+):\s*([^;]+?);/g)) out[m[1]] = m[2].trim();
	return out;
}
const dark = vars(block(tokensCss, ':root {'));
const printRaw = vars(block(block(tokensCss, '@media print'), ':root {'));
const print = { ...dark, ...printRaw };
const more = vars(block(block(tokensCss, '@media (prefers-contrast: more)'), ':root {'));

const resolve = (theme, name) => {
	let v = theme[name];
	while (v && v.startsWith('var(')) v = theme[v.slice(4, -1)];
	assert.match(v ?? '', /^#[0-9a-f]{6}$/i, `${name} must resolve to #rrggbb`);
	return v;
};
function lum(hex) {
	const c = [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16) / 255).map((x) => (x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4));
	return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2];
}
export function ratio(a, b) {
	const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p);
	return (x + 0.05) / (y + 0.05);
}

const SURFACES = ['--bg', '--surface', '--surface-2', '--band'];
const TEXT = ['--text', '--muted', '--faint', '--accent', '--accent-ink', '--amber', '--amber-ink', ...Object.keys(dark).filter((k) => k.startsWith('--prism-'))];

test('the site has no light block: the only light theme is print', () => {
	assert.ok(!/prefers-color-scheme/.test(tokensCss));
	assert.match(dark['color-scheme'] ?? tokensCss.match(/color-scheme:\s*dark/)?.[0] ?? '', /dark/);
	assert.equal(printRaw['--bg'], '#ffffff');
});

for (const [themeName, theme] of [['dark', dark], ['print', print]]) {
	test(`${themeName}: every text token is at least 4.5:1 on every surface`, () => {
		for (const t of TEXT) for (const s of SURFACES) {
			const r = ratio(resolve(theme, t), resolve(theme, s));
			assert.ok(r >= 4.5, `${t} on ${s}: ${r.toFixed(2)}`);
		}
	});
	test(`${themeName}: --on-accent on --accent is at least 4.5:1`, () => {
		const r = ratio(resolve(theme, '--on-accent'), resolve(theme, '--accent'));
		assert.ok(r >= 4.5, r.toFixed(2));
	});
	test(`${themeName}: --border and --focus are at least 3:1 on every surface`, () => {
		for (const t of ['--border', '--focus']) for (const s of SURFACES) {
			const r = ratio(resolve(theme, t), resolve(theme, s));
			assert.ok(r >= 3, `${t} on ${s}: ${r.toFixed(2)}`);
		}
	});
}

test('prefers-contrast: more uses --text as the only text colour, and a stronger border', () => {
	for (const k of ['--muted', '--faint', '--accent-ink', '--amber-ink']) assert.equal(more[k], 'var(--text)', k);
	assert.equal(more['--border'], '#8A9BB0');
	for (const s of SURFACES) assert.ok(ratio(more['--border'], dark[s]) >= 3, s);
	for (const k of ['--line', '--line-frame', '--line-2', '--line-dashed']) assert.equal(more[k], 'var(--border)', k);
	assert.equal(more['--glow'], 'none');
});

test('the dark tokens are pinned to the R4-4 table (2026-12 redesign colours)', () => {
	const pin = {
		'--bg': '#090D12', '--surface': '#101720', '--surface-2': '#141E29', '--line': '#1D2730', '--line-frame': '#25313D', '--line-2': '#35424E',
		'--line-dashed': '#3A4350', '--border': '#5B6B80', '--text': '#E8ECF1', '--muted': '#A6B0BC', '--faint': '#8A94A1', '--accent': '#C8F36A',
		'--on-accent': '#11170B', '--amber': '#F5B83D', '--focus': '#E8ECF1', '--glow': '0 2.2rem 6rem rgb(0 0 0 / 0.55), 0 0 0 7px rgb(255 255 255 / 0.015)',
		'--fs-hero': 'clamp(1.75rem, 0.6rem + 6vw, 4.75rem)', '--fs-h1': 'clamp(1.75rem, 1.2rem + 3vw, 3rem)', '--fs-h2': 'clamp(1.625rem, 1.1rem + 2.4vw, 2.75rem)',
		'--fs-small': '0.875rem', '--container': '75rem', '--prose': '44rem',
	};
	for (const [k, v] of Object.entries(pin)) assert.equal(dark[k], v, k);
	assert.equal(dark['--prism-comment'], 'var(--muted)');
});

test('the print block sets the R4-4 print values', () => {
	const pin = { '--bg': '#ffffff', '--surface': '#ffffff', '--surface-2': '#f4f6f8', '--text': '#0b0f14', '--muted': '#3d4a5c', '--faint': '#52627a', '--accent': '#0a6b45', '--amber': '#7a4f00', '--border': '#7a8899' };
	for (const [k, v] of Object.entries(pin)) assert.equal(printRaw[k], v, k);
});

test('the removed tokens are gone from every stylesheet and component', () => {
	const files = ['../src/styles/tokens.css', '../src/styles/global.css', '../src/styles/components.css'];
	for (const f of files) for (const old of ['--bg2', '--card', '--code-bg', '--accent-text', '--accent2', '--warn-text', '--meter-track', '--meter-fill']) {
		assert.ok(!new RegExp(`${old}(?![a-z0-9-])`).test(read(f)), `${old} in ${f}`);
	}
});

test('every Prism token used in components.css has a token in dark and print, and none is unused', () => {
	const used = new Set([...read('../src/styles/components.css').matchAll(/var\((--prism-[a-z-]+)\)/g)].map((m) => m[1]));
	assert.ok(used.size >= 20);
	for (const u of used) {
		assert.ok(dark[u], `${u} missing in dark`);
		assert.ok(printRaw[u], `${u} missing in print`);
	}
	for (const k of Object.keys(dark).filter((k) => k.startsWith('--prism-'))) assert.ok(used.has(k), `${k} is defined but unused`);
});

test('the secondary button, summary, table region and the header GitHub button use --border, never a decorative token', () => {
	const g = read('../src/styles/global.css');
	const c = read('../src/styles/components.css');
	const rule = (css, sel) => {
		const at = css.indexOf(sel + ' {');
		assert.ok(at >= 0, `${sel} rule not found`);
		return css.slice(at, css.indexOf('}', at));
	};
	for (const [css, sel] of [[g, '.btn-secondary'], [g, 'summary'], [c, '.table-region'], [g, '.nav-wide a.btn-github, .nav-narrow nav a.btn-github']]) {
		const r = rule(css, sel);
		assert.match(r, /border[^;]*var\(--border\)/, sel);
		assert.ok(!/var\(--line/.test(r), `${sel} uses a decorative token`);
	}
});

test('no transition or animation outside @media (prefers-reduced-motion: no-preference)', () => {
	for (const f of ['global.css', 'components.css']) {
		let css = read(`../src/styles/${f}`);
		// cut every no-preference block (brace matching), then look for the properties
		for (let at = css.indexOf('@media (prefers-reduced-motion: no-preference)'); at >= 0; at = css.indexOf('@media (prefers-reduced-motion: no-preference)')) {
			const body = block(css, '@media (prefers-reduced-motion: no-preference)');
			css = css.slice(0, at) + css.slice(css.indexOf(body, at) + body.length + 1);
		}
		assert.ok(!/\b(transition|animation)(-[a-z]+)?\s*:/.test(css), `${f} has a transition or animation outside the no-preference query`);
		assert.ok(!/@keyframes/.test(css), `${f} has @keyframes outside the no-preference query`);
	}
	assert.ok(readdirSync(new URL('../src/styles/', import.meta.url)).length >= 3);
});

test('no stylesheet overrides forced colours (text fill colour, forced-color-adjust)', () => {
	for (const f of ['global.css', 'components.css', 'tokens.css']) {
		const css = read(`../src/styles/${f}`);
		assert.ok(!/-webkit-text-fill-color/.test(css), `${f} sets -webkit-text-fill-color`);
		assert.ok(!/forced-color-adjust/.test(css), `${f} sets forced-color-adjust`);
	}
});

test('the focus ring is an outline, never a box-shadow', () => {
	const g = read('../src/styles/global.css');
	assert.match(g, /:focus-visible\s*\{[^}]*outline:\s*2px solid var\(--focus\)[^}]*outline-offset:\s*2px/);
	assert.ok(!/:focus[^{]*\{[^}]*box-shadow/.test(g + read('../src/styles/components.css')));
});

test('ratio() matches known values', () => {
	assert.equal(ratio('#000000', '#ffffff').toFixed(1), '21.0');
	assert.equal(ratio('#777777', '#ffffff').toFixed(2), '4.48');
});
