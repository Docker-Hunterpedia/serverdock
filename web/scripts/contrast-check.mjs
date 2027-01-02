// The colour gates (plan 0016 D1, R6). Node built-ins only; run by `npm run check`.
//
// 1. Contrast: it reads the token blocks of src/app.css (light, dark, and both with
//    `prefers-contrast: more`) and checks a fixed list of pairs against their minimum (4.5:1 for text,
//    3:1 for non-text UI such as field borders and the focus ring). Forced colours use system colours
//    and are not computed here.
// 2. Literal colours: no hex, rgb()/hsl()/oklch() or named colour in a <style> block of a .svelte file,
//    nor in app.css outside its token blocks (`:root { ... }` and the forced-colours block, where the
//    system colours live). `transparent`, `currentColor` and the system colours are not literals. The QR
//    colours are declared in a token block, so they pass.
// 3. Status colour usage (plan 0025 D1): `--amber`, `--info` and `--ok` may colour an icon (the `.icon-*` tone
//    rules) or a border, outline or shadow, and nothing else. Light amber on --surface-2 is 4.4:1, so amber must
//    never become text. `--red` is the one status colour that may be text.
//
// Exports the pieces so the tests can run them on fixtures; runs the checks on the real files when
// executed directly.
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';

// ---- the pairs (foreground, background, minimum) -------------------------------------------------
const TEXT = 4.5;
const UI = 3;
const SURFACES = ['ground', 'canvas', 'bg', 'surface', 'surface-2', 'surface-soft'];
export const PAIRS = [
	...['text', 'muted', 'faint'].flatMap((fg) => SURFACES.map((bg) => [fg, bg, TEXT, `${fg} text on ${bg}`])),
	['on-accent', 'accent', TEXT, 'primary button text on accent'],
	['text', 'surface-2', TEXT, 'current navigation item text on surface-2'],
	['muted', 'surface-2', TEXT, 'navigation hover text on surface-2'],
	['muted', 'surface', TEXT, 'disabled button text on surface'],
	['muted', 'bg', TEXT, '.note text on bg'],
	['muted', 'surface-soft', TEXT, '.unknown-note text on surface-soft'],
	['text', 'surface-soft', TEXT, '.banner text on surface-soft'],
	['code-text', 'code-bg', TEXT, '.codeblock text on its dark block'],
	['code-text', 'code-bg', UI, '.codeblock button outline and focus ring on its dark block'],
	...['code-name', 'code-value'].flatMap((fg) => ['surface', 'surface-2'].map((bg) => [fg, bg, TEXT, `${fg} text of the variables editor on ${bg}`])),
	['field', 'surface', UI, 'field border on surface'],
	['field', 'surface-soft', UI, 'field border on surface-soft'],
	['field', 'surface-2', UI, 'field border on surface-2'],
	['field', 'bg', UI, 'field border on bg'],
	// The lime fill is not a boundary the control depends on: its dark label (above, 4.5:1) names it. The marks drawn in the accent are checked.
	...SURFACES.map((bg) => ['accent-mark', bg, UI, `ring arc, Running dot, nav marker and meter on ${bg}`]),
	...SURFACES.map((bg) => ['focus', bg, UI, `focus ring on ${bg}`]),
	// The status tones (plan 0025 D1): red is also text (field errors); all four are icons and borders at 3:1.
	...SURFACES.map((bg) => ['red', bg, TEXT, `red text (field errors) on ${bg}`]),
	...['red', 'amber', 'info', 'ok'].flatMap((fg) => SURFACES.map((bg) => [fg, bg, UI, `${fg} icon and border on ${bg}`]))
];

// ---- parsing -------------------------------------------------------------------------------------
/** Splits CSS into rules with the at-rule conditions around them: [{ conditions: [..], selector, body }]. */
export function parseRules(css) {
	const text = css.replace(/\/\*[\s\S]*?\*\//g, '');
	const out = [];
	let i = 0;
	function block(conditions) {
		while (i < text.length) {
			const open = text.indexOf('{', i);
			const close = text.indexOf('}', i);
			if (close !== -1 && (open === -1 || close < open)) {
				i = close + 1; // end of the enclosing block
				return;
			}
			if (open === -1) return;
			const prelude = text.slice(i, open).trim();
			const sel = prelude.split(';').pop().trim();
			i = open + 1;
			if (sel.startsWith('@media') || sel.startsWith('@supports')) {
				block([...conditions, sel.replace(/\s+/g, ' ')]);
			} else if (sel.startsWith('@')) {
				// @keyframes, @font-face: skip the whole block
				let depth = 1;
				while (i < text.length && depth > 0) {
					if (text[i] === '{') depth++;
					else if (text[i] === '}') depth--;
					i++;
				}
			} else {
				const end = text.indexOf('}', i);
				out.push({ conditions, selector: sel, body: text.slice(i, end) });
				i = end + 1;
			}
		}
	}
	block([]);
	return out;
}

const decls = (body) => [...body.matchAll(/([a-z0-9-]+)\s*:\s*([^;]+?)\s*(?:;|$)/gi)].map((m) => [m[1], m[2]]);

/** The token values of one theme. dark/more say which media conditions apply. */
export function tokens(css, { dark = false, more = false } = {}) {
	const t = {};
	// Document order is cascade order: later rules win, like the browser.
	for (const r of parseRules(css)) {
		// :root:not([data-theme='light']) sits inside the dark media query; :root[data-theme='dark'] is
		// the same dark tokens for a forced dark theme (plan 0020 D4). Other :root rules are not tokens.
		const sel = r.selector.replace(/\s+/g, '');
		const forcedDark = sel === ":root[data-theme='dark']";
		if (sel !== ':root' && sel !== ":root:not([data-theme='light'])" && !forcedDark) continue;
		if (forcedDark && !dark) continue;
		const ok = r.conditions.every((c) => {
			if (c.includes('prefers-color-scheme: dark')) return dark;
			if (c.includes('prefers-contrast: more')) return more;
			return false; // forced-colors and anything else: not this theme
		});
		if (!ok) continue;
		for (const [k, v] of decls(r.body)) if (k.startsWith('--')) t[k.slice(2)] = v;
	}
	return t;
}

// ---- colours -------------------------------------------------------------------------------------
function resolve(t, name, depth = 0) {
	let v = t[name];
	if (v === undefined || depth > 5) return undefined;
	const ref = v.match(/^var\(--([a-z0-9-]+)\)$/i);
	return ref ? resolve(t, ref[1], depth + 1) : v;
}
function rgb(hex) {
	const m = /^#([0-9a-f]{6})$/i.exec(hex ?? '');
	if (!m) return undefined;
	const n = parseInt(m[1], 16);
	return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}
const lin = (c) => ((c /= 255) <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
const lum = ([r, g, b]) => 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
export function ratio(a, b) {
	const [x, y] = [lum(a), lum(b)].sort((p, q) => q - p);
	return (x + 0.05) / (y + 0.05);
}

/** Checks every pair in every theme of `css`; returns the failures as strings. */
export function checkTokens(css) {
	const failures = [];
	const themes = [
		['light', {}],
		['dark', { dark: true }],
		['light, increased contrast', { more: true }],
		['dark, increased contrast', { dark: true, more: true }]
	];
	for (const [name, opts] of themes) {
		const t = tokens(css, opts);
		for (const [fg, bg, min, what] of PAIRS) {
			const a = rgb(resolve(t, fg));
			const b = rgb(resolve(t, bg));
			if (!a || !b) {
				failures.push(`${name}: ${what}: --${fg} or --${bg} is missing or not a #rrggbb value`);
				continue;
			}
			const r = ratio(a, b);
			if (r < min) failures.push(`${name}: ${what}: ${r.toFixed(2)}:1, needs ${min}:1`);
		}
	}
	return failures;
}

// ---- literal colours -----------------------------------------------------------------------------
const NAMED = new Set(
	`aliceblue antiquewhite aqua aquamarine azure beige bisque black blanchedalmond blue blueviolet brown burlywood cadetblue chartreuse chocolate coral cornflowerblue cornsilk crimson cyan darkblue darkcyan darkgoldenrod darkgray darkgreen darkgrey darkkhaki darkmagenta darkolivegreen darkorange darkorchid darkred darksalmon darkseagreen darkslateblue darkslategray darkslategrey darkturquoise darkviolet deeppink deepskyblue dimgray dimgrey dodgerblue firebrick floralwhite forestgreen fuchsia gainsboro ghostwhite gold goldenrod gray green greenyellow grey honeydew hotpink indianred indigo ivory khaki lavender lavenderblush lawngreen lemonchiffon lightblue lightcoral lightcyan lightgoldenrodyellow lightgray lightgreen lightgrey lightpink lightsalmon lightseagreen lightskyblue lightslategray lightslategrey lightsteelblue lightyellow lime limegreen linen magenta maroon mediumaquamarine mediumblue mediumorchid mediumpurple mediumseagreen mediumslateblue mediumspringgreen mediumturquoise mediumvioletred midnightblue mintcream mistyrose moccasin navajowhite navy oldlace olive olivedrab orange orangered orchid palegoldenrod palegreen paleturquoise palevioletred papayawhip peachpuff peru pink plum powderblue purple rebeccapurple red rosybrown royalblue saddlebrown salmon sandybrown seagreen seashell sienna silver skyblue slateblue slategray slategrey snow springgreen steelblue tan teal thistle tomato turquoise violet wheat white whitesmoke yellow yellowgreen`.split(/\s+/)
);

/** The literal colours in the declarations of a piece of CSS (not in `var(...)`, strings or `url(...)`). */
export function literalColours(css) {
	const found = [];
	for (const [prop, raw] of decls(css.replace(/\/\*[\s\S]*?\*\//g, ''))) {
		if (prop.startsWith('--') && /^(qr-)/.test(prop.slice(2))) continue;
		const v = raw.replace(/var\([^)]*\)/gi, '').replace(/url\([^)]*\)/gi, '').replace(/(['"]).*?\1/g, '');
		for (const m of v.matchAll(/#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(/gi)) found.push(`${prop}: ${m[0]}`);
		for (const m of v.matchAll(/(?<![\w-])([a-z]+)(?![\w(-])/gi)) if (NAMED.has(m[1].toLowerCase())) found.push(`${prop}: ${m[1]}`);
	}
	return found;
}

/** Literal colours in the <style> blocks of a .svelte file, and in fill/stroke/stop-color attributes. */
export function svelteLiterals(source) {
	const found = [];
	for (const m of source.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)) found.push(...literalColours(m[1]));
	const markup = source.replace(/<style[^>]*>[\s\S]*?<\/style>/g, '').replace(/<script[^>]*>[\s\S]*?<\/script>/g, '');
	for (const m of markup.matchAll(/\b(?:fill|stroke|stop-color|color)=["']([^"'{}]+)["']/g)) {
		if (/^(none|currentColor|inherit|transparent)$/i.test(m[1])) continue;
		found.push(`attribute: ${m[0]}`);
	}
	return found;
}

/** Literal colours in app.css outside its token blocks (`:root` rules and the forced-colours block). */
export function appCssLiterals(css) {
	const found = [];
	for (const r of parseRules(css)) {
		if (r.selector.startsWith(':root')) continue;
		if (r.conditions.some((c) => c.includes('forced-colors'))) continue; // system colours
		found.push(...literalColours(r.body).map((f) => `${r.selector}: ${f}`));
	}
	return found;
}

// ---- status colour usage -------------------------------------------------------------------------
const ICON_ONLY = ['amber', 'info', 'ok'];
const TONE_RULE = /^\.icon-(warn|high|info|ok)$/;
const BORDER_LIKE = /^(border|outline|box-shadow)/;

/**
 * Where --amber, --info and --ok are used as something other than an icon colour or a border. `css` is app.css or one
 * <style> block. A custom property that holds one of them counts as the token itself. Returns messages with the file
 * and the rule, for example "src/x.svelte: `.note` uses `--amber` as text colour; amber is icon and border only".
 */
export function usageViolations(css, file = 'css') {
	const rules = parseRules(css);
	const alias = new Map(); // custom property -> the status token it holds
	for (const r of rules) {
		for (const [prop, value] of decls(r.body)) {
			if (!prop.startsWith('--')) continue;
			const direct = ICON_ONLY.find((t) => new RegExp(`var\\(--${t}\\)`).test(value));
			if (direct) alias.set(prop.slice(2), direct);
		}
	}
	const out = [];
	for (const r of rules) {
		const iconTone = r.selector.split(',').every((part) => TONE_RULE.test(part.trim()));
		for (const [prop, value] of decls(r.body)) {
			if (prop.startsWith('--') || BORDER_LIKE.test(prop) || iconTone) continue;
			for (const m of value.matchAll(/var\(--([a-z0-9-]+)/gi)) {
				const token = ICON_ONLY.includes(m[1]) ? m[1] : alias.get(m[1]);
				if (token) out.push(`${file}: \`${r.selector}\` uses \`--${token}\` as text colour; ${token} is icon and border only (\`${prop}\`)`);
			}
		}
	}
	return out;
}

// ---- running -------------------------------------------------------------------------------------
function walk(dir) {
	return readdirSync(dir).flatMap((name) => {
		const p = join(dir, name);
		return statSync(p).isDirectory() ? walk(p) : [p];
	});
}

export function run(webDir) {
	const failures = [];
	const css = readFileSync(join(webDir, 'src', 'app.css'), 'utf8');
	failures.push(...checkTokens(css).map((f) => `contrast: ${f}`));
	failures.push(...appCssLiterals(css).map((f) => `src/app.css: literal colour outside the token blocks: ${f}`));
	failures.push(...usageViolations(css, 'src/app.css'));
	for (const file of walk(join(webDir, 'src')).filter((f) => f.endsWith('.svelte'))) {
		const source = readFileSync(file, 'utf8');
		for (const f of svelteLiterals(source)) failures.push(`${relative(webDir, file)}: literal colour: ${f}`);
		for (const m of source.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)) failures.push(...usageViolations(m[1], relative(webDir, file)));
	}
	return failures;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
	const webDir = fileURLToPath(new URL('..', import.meta.url));
	const failures = run(webDir);
	if (failures.length) {
		console.error(failures.join('\n'));
		console.error(`contrast-check: ${failures.length} problem(s)`);
		process.exit(1);
	}
	console.log(`contrast-check: ${PAIRS.length} pairs in 4 themes, no literal colours, status colours only on icons and borders`);
}
