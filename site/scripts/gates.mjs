// Build gates 1-7, 10, 12 and 13 of plan 0014 section 3.5 and Revision 4. Only node: built-ins are imported, so
// this runs with no node_modules (the deploy job runs it before the token step).
//
//   node scripts/gates.mjs [--dist-only] <dist>
//
// --dist-only runs gates 1-5 (what the deploy job re-checks). Without it, gates
// 6 and 7 also run. Exit 0 when every gate passes, 1 otherwise. Output names
// files and gates only, never file contents.
import { existsSync, lstatSync, readdirSync, readFileSync, realpathSync, statSync } from 'node:fs';
import { join, posix, relative, resolve, sep } from 'node:path';
import { createHash } from 'node:crypto';
import { fileURLToPath, pathToFileURL } from 'node:url';

const DAY = 86400000;
const MIN_EXPIRY_DAYS = 30;

function walk(dir) {
	if (!existsSync(dir)) return [];
	return readdirSync(dir, { withFileTypes: true }).flatMap((e) => {
		const p = join(dir, e.name);
		return e.isDirectory() ? walk(p) : [p];
	});
}
const rel = (dist, p) => relative(dist, p).split(sep).join('/');
const read = (p) => readFileSync(p, 'utf8');

// A start tag, allowing ">" inside quoted attribute values.
const TAG = /<([a-zA-Z][^\s/>]*)((?:"[^"]*"|'[^']*'|[^'">])*)>/g;

const attrOf = (attrs, name) => {
	const m = new RegExp(`(?:^|[\\s"'/])${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)'|([^\\s"'>]+))`, 'i').exec(attrs);
	return m ? (m[1] ?? m[2] ?? m[3]) : null;
};

/**
 * Gate 1: no <script>, <style>, on*= , style=, javascript: URLs or meta refresh in
 * any HTML, XHTML, SVG or XML file. Attributes may follow "/", a quote or space.
 */
export function gateNoInlineCode(dist) {
	const errs = [];
	for (const f of walk(dist)) {
		if (!/\.(html?|xhtml|svg|xml)$/i.test(f)) continue;
		const name = rel(dist, f);
		const src = read(f);
		// Whole-file check: a stray quote can make the tag scanner swallow a real <script>.
		const el = /<\s*\/?\s*(script|style)\b/i.exec(src);
		if (el) errs.push(`${name}: <${el[1].toLowerCase()}> element`);
		for (const m of src.matchAll(TAG)) {
			const tag = m[1].toLowerCase();
			const attrs = m[2];
			if (/(?:^|[\s"'/])on[a-z]+\s*=/i.test(attrs)) errs.push(`${name}: on*= attribute on <${tag}>`);
			if (/(?:^|[\s"'/])style\s*=/i.test(attrs)) errs.push(`${name}: style= attribute on <${tag}>`);
			for (const a of ['href', 'src', 'action', 'formaction', 'data', 'xlink:href']) {
				const v = attrOf(attrs, a);
				if (v !== null && /^[\s\x00-\x20]*javascript:/i.test(decodeUrl(v))) errs.push(`${name}: javascript: URL in ${a} on <${tag}>`);
			}
			if (tag === 'base' && attrOf(attrs, 'href') !== null) errs.push(`${name}: <base href>`);
			if (tag === 'iframe' && attrOf(attrs, 'srcdoc') !== null) errs.push(`${name}: <iframe srcdoc>`);
			if (tag === 'meta' && /^\s*refresh\s*$/i.test(attrOf(attrs, 'http-equiv') ?? '')) errs.push(`${name}: <meta http-equiv="refresh">`);
		}
	}
	return errs;
}

/**
 * Parse a Cloudflare _headers file. Returns [{ pattern, headers: [[name, value]] }].
 * A "! Name" detach line is kept as ['!', name]. "#" lines are comments. Rules whose
 * pattern is a host (https://...) are kept only with { hosts: true }.
 */
export function parseHeaders(text, { hosts = false } = {}) {
	const rules = [];
	let cur = null;
	for (const line of text.split('\n')) {
		if (line.trim() === '' || line.trim().startsWith('#')) continue;
		if (!/^\s/.test(line)) {
			const pat = line.trim();
			cur = pat.startsWith('/') || (hosts && /^https?:\/\//.test(pat)) ? { pattern: pat, headers: [] } : null;
			if (cur) rules.push(cur);
		} else if (cur) {
			const t = line.trim();
			if (t.startsWith('!')) cur.headers.push(['!', t.slice(1).trim()]);
			else {
				const i = t.indexOf(':');
				if (i > 0) cur.headers.push([t.slice(0, i).trim(), t.slice(i + 1).trim()]);
			}
		}
	}
	return rules;
}

const directive = (csp, name) => {
	const parts = csp.split(';').map((d) => d.trim().split(/\s+/)).filter((d) => d[0] !== '');
	return parts.find((d) => d[0].toLowerCase() === name)?.slice(1) ?? null;
};
// Decode numeric and the few named entities that can spell "javascript:", then drop the
// tab, CR and LF that URL parsers ignore.
const NAMED = { tab: '\t', newline: '\n', colon: ':', lpar: '(', rpar: ')' };
const decodeUrl = (v) =>
	v
		.replace(/&#x([0-9a-f]+);?/gi, (_, h) => String.fromCodePoint(Math.min(parseInt(h, 16), 0x10ffff)))
		.replace(/&#(\d+);?/g, (_, d) => String.fromCodePoint(Math.min(Number(d), 0x10ffff)))
		.replace(/&([a-z]+);/gi, (m, n) => NAMED[n.toLowerCase()] ?? m)
		.replace(/[\t\r\n]/g, '');
const isNone = (t) => t !== null && t.length === 1 && t[0].toLowerCase() === "'none'";

// script-src-elem and script-src-attr override script-src (CSP Level 3): absent or exactly 'none'.
const overrides = (csp, where) =>
	['script-src-elem', 'script-src-attr']
		.filter((n) => directive(csp, n) !== null && !isNone(directive(csp, n)))
		.map((n) => `${where}: ${n} must be absent or exactly 'none'`);

/** Gate 2: _headers has one /* rule with one CSP (script-src and default-src exactly 'none'). */
export function gateHeaders(dist) {
	const p = join(dist, '_headers');
	if (!existsSync(p)) return ['_headers is missing'];
	const rules = parseHeaders(read(p), { hosts: true });
	const errs = [];
	for (const r of rules) {
		for (const [k, v] of r.headers) {
			if (k === '!') errs.push(`_headers: "! ${v}" detaches a header under ${r.pattern}`);
			else if (/^content-security-policy-report-only$/i.test(k)) errs.push(`_headers: Content-Security-Policy-Report-Only under ${r.pattern}`);
		}
	}
	const csps = (r) => r.headers.filter(([k]) => /^content-security-policy$/i.test(k)).map(([, v]) => v);
	const roots = rules.filter((r) => r.pattern === '/*');
	if (roots.length !== 1) errs.push('_headers must have exactly one /* rule');
	else {
		const c = csps(roots[0]);
		if (c.length !== 1) errs.push('_headers /* rule must set exactly one Content-Security-Policy');
		else {
			if (!isNone(directive(c[0], 'script-src'))) errs.push("_headers CSP: script-src must be exactly 'none'");
			if (!isNone(directive(c[0], 'default-src'))) errs.push("_headers CSP: default-src must be exactly 'none'");
			errs.push(...overrides(c[0], '_headers CSP'));
			if (!c[0].split(';').some((d) => d.trim().toLowerCase() === 'upgrade-insecure-requests')) errs.push('_headers CSP: upgrade-insecure-requests is missing');
		}
	}
	for (const r of rules) {
		if (r.pattern === '/*') continue;
		for (const c of csps(r)) {
			if (!isNone(directive(c, 'script-src'))) errs.push(`_headers: CSP under ${r.pattern} lacks script-src 'none'`);
			errs.push(...overrides(c, `_headers CSP under ${r.pattern}`));
		}
	}
	return errs;
}

const RFC3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/i;

/** Gate 3: security.txt has Contact and one Expires, 30 days to 11 months away. */
export function gateSecurityTxt(dist, now = Date.now()) {
	const p = join(dist, '.well-known', 'security.txt');
	if (!existsSync(p)) return ['.well-known/security.txt is missing'];
	const text = read(p);
	const errs = [];
	if (!/^Contact:[ \t]*\S/im.test(text)) errs.push('security.txt has no Contact field');
	const ex = [...text.matchAll(/^Expires:[ \t]*(.*?)[ \t]*$/gim)];
	if (ex.length === 0) return [...errs, 'security.txt has no Expires field'];
	if (ex.length > 1) return [...errs, 'security.txt has more than one Expires field'];
	if (!RFC3339.test(ex[0][1]) || Number.isNaN(Date.parse(ex[0][1]))) return [...errs, 'security.txt Expires is not an RFC 3339 date-time with a timezone'];
	const t = Date.parse(ex[0][1]);
	const max = new Date(now);
	max.setUTCMonth(max.getUTCMonth() + 11);
	if (t - now < MIN_EXPIRY_DAYS * DAY) errs.push(`security.txt Expires is less than ${MIN_EXPIRY_DAYS} days away`);
	if (t > max.getTime()) errs.push('security.txt Expires is more than 11 months away');
	return errs;
}

/** Gate 4: no Pages Functions or worker output. */
export function gateNoFunctions(dist) {
	return ['_worker.js', 'functions', '_routes.json'].filter((n) => existsSync(join(dist, n))).map((n) => `${n} must not exist`);
}

/** Gate 5: no /styleguide/ in a production build. */
export function gateNoStyleguide(dist) {
	return existsSync(join(dist, 'styleguide')) ? ['styleguide/ must not exist in a production build'] : [];
}

/**
 * Expand docs.config.ts patterns to repo files. This is a second, independent implementation
 * (the build uses src/lib/docs.mjs), so a bug in one cannot hide a published file from gate 6.
 * Only an exact path or a "*" in the last segment is allowed; a pattern that matches nothing is an error.
 */
export function expandAllowlist(repoRoot, patterns) {
	const files = new Set();
	const errs = [];
	for (const p of patterns) {
		if (typeof p !== 'string' || p.startsWith('/') || p.split('/').includes('..') || /[?[\]{}!]/.test(p) || p.slice(0, p.lastIndexOf('/') + 1).includes('*')) {
			errs.push(`docs.config.ts: unsupported pattern ${JSON.stringify(p)}`);
			continue;
		}
		const at = p.lastIndexOf('/');
		const dir = at < 0 ? '' : p.slice(0, at);
		const last = p.slice(at + 1);
		const before = files.size;
		const errsBefore = errs.length;
		const abs = join(repoRoot, dir);
		// Symlinks are refused: neither the file nor any folder above it may be one.
		const link = (rel) => { try { return lstatSync(join(repoRoot, rel)).isSymbolicLink(); } catch { return false; } };
		const parts = dir ? dir.split('/') : [];
		const badDir = parts.map((_, i) => parts.slice(0, i + 1).join('/')).find(link);
		if (badDir) {
			errs.push(`docs.config.ts: "${badDir}" is a symlink; symlinks are refused`);
			continue;
		}
		const take = (rel) => {
			if (link(rel)) errs.push(`docs.config.ts: "${rel}" is a symlink; symlinks are refused`);
			else if (lstatSync(join(repoRoot, rel)).isFile()) files.add(rel);
			else errs.push(`docs.config.ts: "${rel}" is not a regular file`);
		};
		if (!last.includes('*')) {
			if (existsSync(join(abs, last)) || link(p)) take(p);
		} else if (existsSync(abs)) {
			const re = new RegExp('^' + last.split('*').map((x) => x.replace(/[.+^$()|\\]/g, '\\$&')).join('[^/]*') + '$');
			for (const e of readdirSync(abs, { withFileTypes: true })) if (re.test(e.name)) take(dir ? `${dir}/${e.name}` : e.name);
		}
		if (errs.length > errsBefore) continue;
		if (files.size === before) errs.push(`docs.config.ts: pattern "${p}" matches no file`);
	}
	return { files: [...files].sort(), errs };
}

/** The /docs/<slug> slugs and the root routes the allowlisted files must produce. */
export function expectedRoutes(files, rootRoutes) {
	const slugs = [];
	const roots = [];
	const errs = [];
	for (const f of files) {
		if (rootRoutes[f]) roots.push(rootRoutes[f]);
		else if (/^docs\/.+\.md$/.test(f)) slugs.push(f.slice('docs/'.length, -'.md'.length));
		else errs.push(`${f} is allowlisted but has no route (not docs/*.md and not in ROOT_ROUTES)`);
	}
	return { slugs: slugs.sort(), roots: roots.sort(), errs };
}

/** Gate 6: every HTML file under dist/docs is <slug>/index.html, and the slugs equal the allowlist. */
export function gateDocsRoutes(dist, expected, roots = []) {
	const base = join(dist, 'docs');
	const errs = roots.filter((r) => !existsSync(join(dist, r, 'index.html'))).map((r) => `${r} is in the allowlist but not built`);
	const got = [];
	for (const f of walk(base)) {
		if (!/\.html?$/i.test(f)) continue;
		const r = relative(base, f).split(sep).join('/');
		if (r === 'index.html') continue;
		if (!r.endsWith('/index.html')) errs.push(`docs/${r} is not a directory route`);
		else got.push(r.slice(0, -'/index.html'.length));
	}
	const want = new Set(expected);
	const have = new Set(got);
	return [
		...errs,
		...got.filter((s) => !want.has(s)).map((s) => `docs/${s}/ is published but not in the allowlist`),
		...expected.filter((s) => !have.has(s)).map((s) => `docs/${s}/ is in the allowlist but not built`),
	];
}

const ATTR = /\s(href|src)\s*=\s*(?:"([^"]*)"|'([^']*)')/gi;

/** Gate 7: every same-site href/src resolves to a file, and every #id exists. */
export function gateLinks(dist) {
	const errs = [];
	const root = resolve(dist);
	const pages = walk(dist).filter((f) => f.endsWith('.html'));
	const ids = new Map();
	const idsOf = (file) => {
		if (!ids.has(file)) {
			const set = new Set();
			for (const m of read(file).matchAll(TAG)) {
				const id = attrOf(m[2], 'id');
				if (id !== null) set.add(id);
				if (m[1].toLowerCase() === 'a') {
					const nm = attrOf(m[2], 'name');
					if (nm !== null) set.add(nm);
				}
			}
			ids.set(file, set);
		}
		return ids.get(file);
	};
	for (const page of pages) {
		const pageUrl = '/' + rel(dist, page);
		const src = read(page);
		for (const tag of src.matchAll(TAG)) {
			for (const m of tag[2].matchAll(ATTR)) {
				const raw = (m[2] ?? m[3]).trim();
				if (raw === '' || /^[a-zA-Z][a-zA-Z0-9+.-]*:/.test(raw) || raw.startsWith('//')) continue; // other scheme or host
				const hashAt = raw.indexOf('#');
				const pathPart = (hashAt < 0 ? raw : raw.slice(0, hashAt)).split('?')[0];
				let frag = hashAt < 0 ? '' : raw.slice(hashAt + 1);
				let target;
				try {
					target = pathPart === '' ? pageUrl : posix.resolve(posix.dirname(pageUrl), decodeURIComponent(pathPart));
					frag = decodeURIComponent(frag);
				} catch {
					errs.push(`${rel(dist, page)}: bad URL escape in ${m[1]}`);
					continue;
				}
				let file = join(root, target);
				if (!resolve(file).startsWith(root + sep) && resolve(file) !== root) {
					errs.push(`${rel(dist, page)}: ${m[1]}="${raw}" leaves the site`);
					continue;
				}
				if (pathPart.endsWith('/') || (existsSync(file) && statSync(file).isDirectory())) file = join(file, 'index.html');
				if (!existsSync(file) || !statSync(file).isFile()) {
					errs.push(`${rel(dist, page)}: ${m[1]}="${raw}" does not resolve`);
					continue;
				}
				if (frag !== '' && file.endsWith('.html') && !idsOf(file).has(frag)) {
					errs.push(`${rel(dist, page)}: ${m[1]}="${raw}" has no #${frag}`);
				}
			}
		}
	}
	return errs;
}

// ---- Gate 10: screenshots (plan 0014, Revision 3) -------------------------------------------------

/** The code-owned allowlist of captured route ids. Under (auth)/ only the sign-in page (plan 0025); never setup or two-factor. Nothing under settings/ may ever be added. */
export const SCREEN_ROUTES = [
	'(shell)',
	'(shell)/services/[project]/[name]/deploys/[number]',
	'(shell)/services',
	'(shell)/services/[project]/[name]/(service)/deploys',
	'(shell)/services/new',
	'(shell)/docker/containers',
	'(shell)/shield',
	'(auth)/login',
];
/** The last sentence of every screenshot caption. */
export const DEMO_SENTENCE = 'Demo data: the states are staged with seeded rows and mocked API responses.';
const MANIFEST_KEYS = ['inputs_hash', 'captured_at', 'run_id', 'runner_image', 'chromium', 'growth', 'entries'];
const ENTRY_KEYS = ['id', 'route', 'viewport', 'theme', 'files'];
const FILE_KEYS = ['name', 'width', 'height', 'bytes'];
const WEBP_CHUNKS = new Set(['VP8 ', 'VP8L', 'VP8X', 'ALPH']);
const exactKeys = (o, keys) => o !== null && typeof o === 'object' && !Array.isArray(o) && Object.keys(o).length === keys.length && keys.every((k) => k in o);

/** The chunk ids of a WebP file, or an error string. Only RIFF/WEBP files made of VP8/VP8L/VP8X/ALPH chunks pass. */
export function webpProblem(buf) {
	if (buf.length < 20 || buf.toString('latin1', 0, 4) !== 'RIFF' || buf.toString('latin1', 8, 12) !== 'WEBP') return 'not a RIFF/WEBP file';
	if (buf.readUInt32LE(4) + 8 !== buf.length) return 'the RIFF size does not match the file size';
	let at = 12;
	while (at < buf.length) {
		if (at + 8 > buf.length) return 'truncated chunk header';
		const id = buf.toString('latin1', at, at + 4);
		const size = buf.readUInt32LE(at + 4);
		if (!WEBP_CHUNKS.has(id)) return `chunk "${id.trim()}" is not allowed (only VP8, VP8L, VP8X, ALPH)`;
		at += 8 + size + (size % 2);
		if (at > buf.length + 1) return 'a chunk runs past the end of the file';
	}
	return null;
}

/** The pixel size [width, height] a WebP declares in its first VP8, VP8L or VP8X chunk, or null. */
export function webpSize(buf) {
	if (buf.length < 25) return null;
	const id = buf.toString('latin1', 12, 16);
	const d = 20; // the first chunk's data
	if (id === 'VP8X' && buf.length >= d + 10) return [1 + buf.readUIntLE(d + 4, 3), 1 + buf.readUIntLE(d + 7, 3)];
	if (id === 'VP8L' && buf[d] === 0x2f) {
		const bits = buf.readUInt32LE(d + 1);
		return [1 + (bits & 0x3fff), 1 + ((bits >>> 14) & 0x3fff)];
	}
	if (id === 'VP8 ' && buf.length >= d + 10 && buf[d + 3] === 0x9d && buf[d + 4] === 0x01 && buf[d + 5] === 0x2a) return [buf.readUInt16LE(d + 6) & 0x3fff, buf.readUInt16LE(d + 8) & 0x3fff];
	return null;
}

/** Alt text problems for one text; `others` are the alt texts of the other figures on the page, `caption` its caption. */
export function altProblems(alt, caption, others = []) {
	const errs = [];
	const t = (alt ?? '').trim();
	if (t === '' || /^(…|\.{2,})$/.test(t) || /^[\w./-]+\.(webp|png|jpe?g|gif|svg)$/i.test(t)) errs.push('alt text is empty, "...", or a file name');
	if (/\b(screenshot|image of|picture of)\b/i.test(t)) errs.push('alt text says "screenshot", "image of" or "picture of"');
	if (t.length > 250) errs.push(`alt text is ${t.length} characters, over 250`);
	if (others.includes(alt)) errs.push('alt text is the same as another figure on the page');
	if (caption !== undefined && t === caption.trim()) errs.push('alt text is the same as its caption');
	return errs;
}

function readJson(path, errs, what) {
	try {
		return JSON.parse(read(path));
	} catch (e) {
		errs.push(`${what}: ${e.message}`);
		return null;
	}
}

/**
 * Gate 10. `siteDir` is the site/ directory (public/screens, src/data). `dist` is checked too when given.
 * Without a committed set (no manifest and no image files) only the text data is checked.
 */
export function gateScreens(siteDir, dist) {
	const errs = [];
	const screensDir = join(siteDir, 'public', 'screens');
	const repoRoot = resolve(siteDir, '..');
	const present = existsSync(screensDir) ? readdirSync(screensDir) : [];
	const images = present.filter((n) => n !== 'manifest.json');
	const manifestPath = join(screensDir, 'manifest.json');
	let ids = null;

	if (images.length > 0 && !present.includes('manifest.json')) errs.push('public/screens has image files but no manifest.json');
	if (present.includes('manifest.json')) {
		const m = readJson(manifestPath, errs, 'manifest.json');
		if (m) {
			if (!exactKeys(m, MANIFEST_KEYS)) errs.push(`manifest.json: keys must be exactly ${MANIFEST_KEYS.join(', ')}`);
			else {
				if (!/^[0-9a-f]{40}$/.test(m.inputs_hash)) errs.push('manifest.json: inputs_hash must be 40 hex characters');
				if (!RFC3339.test(m.captured_at ?? '')) errs.push('manifest.json: captured_at must be an RFC 3339 date-time');
				if (!/^\d+$/.test(m.run_id)) errs.push('manifest.json: run_id must be digits');
				for (const k of ['runner_image', 'chromium']) if (!/^[A-Za-z0-9._ -]{1,64}$/.test(m[k] ?? '')) errs.push(`manifest.json: ${k} must match ^[A-Za-z0-9._ -]{1,64}$`);
				if (!Array.isArray(m.growth) || !m.growth.every((g) => exactKeys(g, ['captured_at', 'bytes_added']) && RFC3339.test(g.captured_at) && Number.isInteger(g.bytes_added) && g.bytes_added >= 0)) errs.push('manifest.json: growth must be a list of { captured_at, bytes_added }');
				if (!Array.isArray(m.entries)) errs.push('manifest.json: entries must be a list');
				else {
					const listed = new Set();
					const dims = new Map(); // id + width -> [theme heights]
					ids = new Set();
					for (const e of m.entries) {
						if (!exactKeys(e, ENTRY_KEYS)) {
							errs.push(`manifest.json: an entry has keys other than ${ENTRY_KEYS.join(', ')}`);
							continue;
						}
						if (!/^[a-z0-9-]+$/.test(e.id)) errs.push(`manifest.json: bad id "${e.id}"`);
						ids.add(e.id);
						if (typeof e.route !== 'string' || e.route.includes('..') || (e.route.startsWith('(auth)/') && e.route !== '(auth)/login') || e.route.includes('settings/') || !SCREEN_ROUTES.includes(e.route)) errs.push(`manifest.json: route "${e.route}" is not in the allowlist`);
						else if (!existsSync(join(repoRoot, 'web', 'src', 'routes', e.route, '+page.svelte'))) errs.push(`manifest.json: web/src/routes/${e.route}/+page.svelte does not exist`);
						if (!['desktop', 'phone'].includes(e.viewport)) errs.push(`manifest.json: viewport of ${e.id} must be desktop or phone`);
						if (!['dark', 'light'].includes(e.theme)) errs.push(`manifest.json: theme of ${e.id} must be dark or light`);
						if (!Array.isArray(e.files) || e.files.length === 0) errs.push(`manifest.json: ${e.id} has no files`);
						for (const f of Array.isArray(e.files) ? e.files : []) {
							if (!exactKeys(f, FILE_KEYS)) {
								errs.push(`manifest.json: a file of ${e.id} has keys other than ${FILE_KEYS.join(', ')}`);
								continue;
							}
							if (!new RegExp(`^${e.id}-(dark|light)-\\d+\\.webp$`).test(f.name) || !f.name.includes(`-${e.theme}-`)) errs.push(`manifest.json: file name "${f.name}" does not match its entry`);
							listed.add(f.name);
							const file = join(screensDir, f.name);
							if (!existsSync(file)) errs.push(`manifest.json: ${f.name} is listed but missing`);
							else {
								const buf = readFileSync(file);
								if (buf.length !== f.bytes) errs.push(`${f.name}: ${buf.length} bytes on disk, manifest says ${f.bytes}`);
								const p = webpProblem(buf);
								if (p) errs.push(`${f.name}: ${p}`);
								else {
									const size = webpSize(buf);
									if (!size) errs.push(`${f.name}: cannot read the image size from its header`);
									else if (size[0] !== f.width || size[1] !== f.height) errs.push(`${f.name}: the file is ${size[0]}x${size[1]}, the manifest says ${f.width}x${f.height}`);
								}
							}
							const key = `${e.id}/${f.width}`;
							dims.set(key, [...(dims.get(key) ?? []), `${f.width}x${f.height}`]);
						}
					}
					for (const n of images) if (!listed.has(n)) errs.push(`public/screens/${n} is not listed in the manifest`);
					for (const [key, d] of dims) if (new Set(d).size > 1) errs.push(`${key}: both themes must have the same width and height (${d.join(', ')})`);
					for (const [key, d] of dims) if (d.length !== 2) errs.push(`${key}: each width needs exactly one file per theme`);
				}
			}
		}
	}

	// the text data: alt text and the first sentence of each caption
	const dataPath = join(siteDir, 'src', 'data', 'screens.json');
	if (existsSync(dataPath)) {
		const data = readJson(dataPath, errs, 'screens.json');
		if (data) {
			const alts = Object.entries(data).map(([id, v]) => [id, v?.alt]);
			for (const [id, v] of Object.entries(data)) {
				if (!exactKeys(v, ['alt', 'shows'])) {
					errs.push(`screens.json: ${id} must have exactly alt and shows`);
					continue;
				}
				if (typeof v.shows !== 'string' || !v.shows.trim().endsWith('.') || v.shows.includes('Demo data:')) errs.push(`screens.json: ${id}.shows must be one sentence ending in a period, without the Demo data sentence`);
				const others = alts.filter(([i]) => i !== id).map(([, a]) => a);
				for (const e of altProblems(v.alt, v.shows, others)) errs.push(`screens.json: ${id}: ${e}`);
			}
			if (ids) {
				for (const id of ids) if (!(id in data)) errs.push(`screens.json has no entry for manifest id ${id}`);
				for (const id of Object.keys(data)) if (!ids.has(id)) errs.push(`screens.json has ${id}, which is not in the manifest`);
			}
		}
	}

	// the built pages
	if (dist) {
		for (const f of walk(dist).filter((p) => p.endsWith('.html'))) {
			const html = read(f);
			const name = rel(dist, f);
			const alts = [];
			for (const m of html.matchAll(TAG)) {
				if (m[1].toLowerCase() !== 'img') continue;
				for (const a of ['width', 'height', 'alt']) if (attrOf(m[2], a) === null) errs.push(`${name}: <img> has no ${a}`);
				if (attrOf(m[2], 'decoding') !== 'async') errs.push(`${name}: <img> must have decoding="async"`);
				if (/^\/screens\//.test(attrOf(m[2], 'src') ?? '')) alts.push(attrOf(m[2], 'alt') ?? '');
			}
			for (const fig of html.matchAll(/<figure\b[^>]*\bclass="[^"]*\bscreen\b[^"]*"[^>]*>[\s\S]*?<\/figure>/g)) {
				const cap = /<figcaption[^>]*>([\s\S]*?)<\/figcaption>/.exec(fig[0]);
				const text = cap ? cap[1].replace(/<[^>]+>/g, '').replace(/\s+/g, ' ').trim() : '';
				if (!text.endsWith(DEMO_SENTENCE)) errs.push(`${name}: a screenshot caption must end with "${DEMO_SENTENCE}"`);
				const img = /<img\b[^>]*>/.exec(fig[0]);
				const alt = img ? attrOf(img[0], 'alt') : null;
				if (alt !== null && alt.trim() === text) errs.push(`${name}: a screenshot's alt text equals its caption`);
			}
			if (new Set(alts).size !== alts.length) errs.push(`${name}: two screenshots have the same alt text`);
		}
	}
	return errs;
}

/**
 * Image files in a built site (also run on the deploy artifact): in screens/ and wireframes/ only valid WebP
 * files and manifest.json (gate 5 for wireframes, plan 0014 R4-10).
 */
export function gateScreenFiles(dist) {
	const errs = [];
	for (const dir of ['screens', 'wireframes']) {
		const base = join(dist, dir);
		if (!existsSync(base)) continue;
		for (const f of walk(base)) {
			const name = rel(dist, f);
			if (name === `${dir}/manifest.json`) continue;
			if (!new RegExp(`^${dir}/[^/]+\\.webp$`).test(name)) errs.push(`${name}: only .webp files and manifest.json belong in ${dir}/`);
			else {
				const p = webpProblem(readFileSync(f));
				if (p) errs.push(`${name}: ${p}`);
			}
		}
	}
	return errs;
}

// ---- Gate 10b: the Home stage list against the product's labels ----------------------------------------

/** The blue-green stage order, as the product runs it (web/e2e/seed.ts stageRows, internal/deploy). */
export const BLUE_GREEN_ORDER = ['pull', 'check', 'start', 'health', 'switch', 'commit', 'drain', 'stop_old'];

/** site/src/data/stages.json must use the exact on-screen labels of STAGE_LABELS (web/src/lib/services.ts, read as text). */
export function gateStages(siteDir) {
	const errs = [];
	const path = join(siteDir, 'src', 'data', 'stages.json');
	if (!existsSync(path)) return ['src/data/stages.json is missing'];
	const stages = readJson(path, errs, 'stages.json');
	if (!stages) return errs;
	const ts = join(siteDir, '..', 'web', 'src', 'lib', 'services.ts');
	if (!existsSync(ts)) return ['web/src/lib/services.ts is missing'];
	const body = /const STAGE_LABELS[^{]*\{([\s\S]*?)\n\};/.exec(read(ts));
	if (!body) return ['STAGE_LABELS was not found in web/src/lib/services.ts'];
	const labels = new Map([...body[1].matchAll(/(\w+):\s*'((?:[^'\\]|\\.)*)'/g)].map((m) => [m[1], m[2].replace(/\\'/g, "'")]));
	if (!Array.isArray(stages) || !stages.every((s) => exactKeys(s, ['key', 'label']))) return ['stages.json must be a list of { key, label }'];
	if (stages.map((s) => s.key).join() !== BLUE_GREEN_ORDER.join()) errs.push(`stages.json: the order must be ${BLUE_GREEN_ORDER.join(', ')}`);
	for (const s of stages) {
		if (!labels.has(s.key)) errs.push(`stages.json: "${s.key}" is not a key of STAGE_LABELS`);
		else if (labels.get(s.key) !== s.label) errs.push(`stages.json: label of ${s.key} is "${s.label}", STAGE_LABELS says "${labels.get(s.key)}"`);
	}
	return errs;
}

// ---- Gate 12: the benchmark numbers against their source lines (plan 0014 section 3.2) -----------

/** GitHub's heading slug: links and emphasis reduced to their text, lowercase, punctuation dropped, spaces to "-". */
export function headingSlug(heading) {
	return heading
		.replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
		.replace(/[*`]/g, '')
		.trim()
		.toLowerCase()
		.replace(/[^\p{L}\p{N}\p{M}\s_-]/gu, '')
		.replace(/\s/g, '-');
}

/** The anchors a Markdown file's headings produce (a repeated heading gets -1, -2, ...). Code fences are skipped. */
export function headingAnchors(text) {
	const seen = new Map();
	const out = new Set();
	let fence = false;
	for (const line of text.split('\n')) {
		if (/^\s{0,3}(```|~~~)/.test(line)) fence = !fence;
		if (fence) continue;
		const m = /^ {0,3}#{1,6}[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$/.exec(line);
		if (!m) continue;
		const base = headingSlug(m[1]);
		const n = seen.get(base) ?? 0;
		seen.set(base, n + 1);
		out.add(n === 0 ? base : `${base}-${n}`);
	}
	return out;
}

/** True when `value` occurs in `line` on token boundaries: no digit, "." or "," directly before or after it. */
export function hasValue(line, value) {
	if (value === '') return false;
	for (let i = line.indexOf(value); i >= 0; i = line.indexOf(value, i + 1)) {
		const before = line[i - 1] ?? '';
		const after = line[i + value.length] ?? '';
		if (!/[0-9.,]/.test(before) && !/[0-9.,]/.test(after)) return true;
	}
	return false;
}

/** "800–850" and "800 to 850" are the same figure. */
const norm = (v) => v.replace(/\s*–\s*/g, ' to ');

const BENCH_KEYS = ['id', 'label', 'value', 'match_label', 'match_value', 'source_path', 'source_anchor', 'primary_url', 'environment', 'commit', 'date'];

/**
 * site/src/data/benchmarks.json: every row with a value needs its source file, the label and the value on one
 * line of it (value on token boundaries), and a heading anchor. `source_path` is read from the repository
 * only; `primary_url` is displayed, never checked.
 */
export function gateBenchmarks(siteDir) {
	const errs = [];
	const path = join(siteDir, 'src', 'data', 'benchmarks.json');
	if (!existsSync(path)) return ['src/data/benchmarks.json is missing'];
	const data = readJson(path, errs, 'benchmarks.json');
	if (data === null || typeof data !== 'object' || Array.isArray(data)) {
		if (errs.length === 0) errs.push('benchmarks.json must be a JSON object');
		return errs;
	}
	const root = realpathSync(resolve(siteDir, '..'));
	const cache = new Map();
	const ids = new Set();
	const str = (v) => typeof v === 'string' && v.trim() !== '';
	for (const t of ['tableA', 'tableB']) {
		if (!Array.isArray(data[t]) || data[t].length === 0) {
			errs.push(`benchmarks.json: ${t} must be a non-empty list`);
			continue;
		}
		for (const row of data[t]) {
			const who = `benchmarks.json ${t} ${row?.id ?? '?'}`;
			if (!exactKeys(row, BENCH_KEYS)) {
				errs.push(`${who}: the keys must be exactly ${BENCH_KEYS.join(', ')}`);
				continue;
			}
			if (ids.has(row.id)) errs.push(`${who}: duplicate id`);
			ids.add(row.id);
			for (const k of ['id', 'label', 'value', 'match_label', 'match_value', 'source_path', 'source_anchor', 'primary_url', 'environment']) {
				if (!str(row[k])) errs.push(`${who}: ${k} must be a non-empty string`);
			}
			for (const k of ['commit', 'date']) if (row[k] !== null && !str(row[k])) errs.push(`${who}: ${k} must be a string or null`);
			if (str(row.date) && !/^\d{4}-\d{2}-\d{2}$/.test(row.date)) errs.push(`${who}: date must be YYYY-MM-DD`);
			if (str(row.primary_url) && !/^https:\/\//.test(row.primary_url)) errs.push(`${who}: primary_url must be https`);
			if (!str(row.source_path) || !str(row.match_label) || !str(row.match_value) || !str(row.source_anchor)) continue;
			let file = resolve(root, row.source_path);
			try {
				file = realpathSync(file); // a symlink inside the repo cannot lead out of it
			} catch {
				errs.push(`${who}: source_path ${row.source_path} does not exist in the repository`);
				continue;
			}
			if (!file.startsWith(root + sep) || !statSync(file).isFile()) {
				errs.push(`${who}: source_path ${row.source_path} does not exist in the repository`);
				continue;
			}
			if (!cache.has(file)) cache.set(file, read(file));
			const text = cache.get(file);
			const lines = text.split('\n').filter((l) => l.includes(row.match_label));
			if (lines.length === 0) errs.push(`${who}: match_label is not in ${row.source_path}`);
			else if (lines.length > 1) errs.push(`${who}: match_label is on ${lines.length} lines of ${row.source_path}; it must name exactly one`);
			else if (!hasValue(lines[0], row.match_value)) errs.push(`${who}: match_value is not on the line with match_label in ${row.source_path}`);
			if (str(row.value) && !hasValue(norm(row.value), norm(row.match_value))) errs.push(`${who}: the displayed value does not contain match_value`);
			if (!headingAnchors(text).has(row.source_anchor)) errs.push(`${who}: no heading in ${row.source_path} gives the anchor #${row.source_anchor}`);
		}
	}
	if (!Array.isArray(data.notMeasured) || !data.notMeasured.every((r) => exactKeys(r, ['id', 'label', 'why']) && str(r.label) && str(r.why))) {
		errs.push('benchmarks.json: notMeasured must be a list of { id, label, why }');
	}
	return errs;
}

// ---- Gate 13: the wireframes (plan 0014, Revision 4, R4-10) ---------------------------------------------

/** The code-owned allowlist of wireframe sources: id -> path. Nothing else under docs/wireframes/ is ever shown. */
export const WIREFRAME_SOURCES = {
	overview: 'docs/wireframes/Main.png',
	'deploy-failed': 'docs/wireframes/DeployFailed.png',
	servers: 'docs/wireframes/Servers.png',
};
/** Allowed wireframe file widths and their raw-byte caps (1 KB = 1000 bytes, like gate 11). */
export const WIREFRAME_CAPS = { 1440: 55000, 1080: 40000, 720: 30000, 540: 20000 };
/** Per-file overrides (footprint, 2026-11-29): servers is 1440 x 1261, the tallest source, and does not fit 40 KB at quality 0.5. */
export const WIREFRAME_CAP_OVERRIDES = { 'servers-1080': 48000 };
export const WIREFRAME_TOTAL = 250000;
export const wireframeCap = (id, width) => WIREFRAME_CAP_OVERRIDES[`${id}-${width}`] ?? WIREFRAME_CAPS[width];
export const WIREFRAME_BADGE = 'Design preview · the target product, not built yet';
const WF_ENTRY_KEYS = ['id', 'source', 'source_blob', 'files'];
const WF_DATA_KEYS = ['title', 'text', 'alt', 'phase_label', 'phase_refs'];
const WF_BANNED = /\b(available|works|today|now)\b/i;
const WF_TICKS = /[✓✔☑]/;
/** The only built page that may show a wireframe. (The styleguide shows them in test builds, which this gate does not read.) */
const WF_PAGES = ['index.html'];

/** The git blob id of some bytes: sha1("blob <len>\0" + bytes). It needs no git binary. */
export const blobHash = (buf) => createHash('sha1').update(`blob ${buf.length}\0`).update(buf).digest('hex');

/** Problems with one phase reference: a milestone id must be in status.json and not done; "Phase N" must start a roadmap heading. */
export function phaseRefProblem(ref, milestones, roadmap) {
	if (typeof ref !== 'string') return 'is not a string';
	if (/^M\d+[a-z]?$/.test(ref)) {
		const m = milestones.find((x) => x.id === ref);
		if (!m) return 'is not a milestone in status.json';
		return m.state === 'done' ? 'is a milestone that is already done' : null;
	}
	const p = /^Phase (\d+)$/.exec(ref);
	if (!p) return 'is neither a milestone id nor "Phase N"';
	return new RegExp(`^## Phase ${p[1]}\\b`, 'm').test(roadmap) ? null : 'does not start a "## Phase N" heading in docs/roadmap.md';
}

const plainText = (html) =>
	html.replace(/<[^>]+>/g, ' ').replace(/&amp;/g, '&').replace(/&quot;/g, '"').replace(/&#(?:39|x27);/g, "'").replace(/\s+/g, ' ').trim();

/**
 * Gate 13. `siteDir` is the site/ directory (public/wireframes, src/data, status.json); the sources and
 * docs/roadmap.md are read from the repository above it. `dist` is checked too when given.
 */
export function gateWireframes(siteDir, dist) {
	const errs = [];
	const dir = join(siteDir, 'public', 'wireframes');
	const repoRoot = resolve(siteDir, '..');
	const present = existsSync(dir) ? readdirSync(dir) : [];
	if (!present.includes('manifest.json')) return ['public/wireframes/manifest.json is missing'];
	const m = readJson(join(dir, 'manifest.json'), errs, 'wireframes manifest.json');
	if (!m) return errs;
	if (!exactKeys(m, ['entries']) || !Array.isArray(m.entries)) return [...errs, 'wireframes manifest.json: the only key must be entries, a list'];
	const ids = new Set();
	const listed = new Set();
	let total = 0;
	for (const e of m.entries) {
		if (!exactKeys(e, WF_ENTRY_KEYS)) {
			errs.push(`wireframes manifest.json: an entry has keys other than ${WF_ENTRY_KEYS.join(', ')}`);
			continue;
		}
		if (typeof e.id !== 'string' || !/^[a-z0-9-]+$/.test(e.id)) {
			errs.push(`wireframes manifest.json: bad id ${JSON.stringify(e.id)}`);
			continue;
		}
		ids.add(e.id);
		if (!Object.values(WIREFRAME_SOURCES).includes(e.source)) errs.push(`wireframes manifest.json: source "${e.source}" is not in the allowlist`);
		else {
			const src = join(repoRoot, e.source);
			if (!existsSync(src) || !statSync(src).isFile()) errs.push(`wireframes ${e.id}: ${e.source} does not exist`);
			else if (typeof e.source_blob !== 'string' || blobHash(readFileSync(src)) !== e.source_blob) errs.push(`wireframes ${e.id}: wireframes are stale: run npm run wireframes (${e.source} changed)`);
		}
		if (typeof e.source_blob !== 'string' || !/^[0-9a-f]{40}$/.test(e.source_blob)) errs.push(`wireframes ${e.id}: source_blob must be 40 hex characters`);
		if (!Array.isArray(e.files) || e.files.length === 0) errs.push(`wireframes ${e.id}: no files`);
		for (const f of Array.isArray(e.files) ? e.files : []) {
			if (!exactKeys(f, FILE_KEYS)) {
				errs.push(`wireframes manifest.json: a file of ${e.id} has keys other than ${FILE_KEYS.join(', ')}`);
				continue;
			}
			if (typeof f.name !== 'string' || !new RegExp(`^${e.id}-\\d+\\.webp$`).test(f.name) || f.name !== `${e.id}-${f.width}.webp`) errs.push(`wireframes manifest.json: file name "${f.name}" does not match ${e.id} and its width`);
			if (!(f.width in WIREFRAME_CAPS)) errs.push(`wireframes ${f.name}: width ${f.width} is not one of ${Object.keys(WIREFRAME_CAPS).join(', ')}`);
			listed.add(f.name);
			const file = join(dir, String(f.name));
			if (!existsSync(file)) {
				errs.push(`wireframes manifest.json: ${f.name} is listed but missing`);
				continue;
			}
			const buf = readFileSync(file);
			total += buf.length;
			if (buf.length !== f.bytes) errs.push(`${f.name}: ${buf.length} bytes on disk, manifest says ${f.bytes}`);
			if (f.width in WIREFRAME_CAPS && buf.length > wireframeCap(e.id, f.width)) errs.push(`${f.name}: ${buf.length} bytes, over the ${wireframeCap(e.id, f.width)} cap for ${f.width} w`);
			const p = webpProblem(buf);
			if (p) errs.push(`${f.name}: ${p}`);
			else {
				const size = webpSize(buf);
				if (!size) errs.push(`${f.name}: cannot read the image size from its header`);
				else if (size[0] !== f.width || size[1] !== f.height) errs.push(`${f.name}: the file is ${size[0]}x${size[1]}, the manifest says ${f.width}x${f.height}`);
			}
		}
	}
	for (const n of present) if (n !== 'manifest.json' && !listed.has(n)) errs.push(`public/wireframes/${n} is not listed in the manifest`);
	if (total > WIREFRAME_TOTAL) errs.push(`wireframe files total ${total} bytes, over ${WIREFRAME_TOTAL}`);

	// the text data: alt, caption pieces, phase label and references
	const dataPath = join(siteDir, 'src', 'data', 'wireframes.json');
	let data = null;
	if (!existsSync(dataPath)) errs.push('src/data/wireframes.json is missing');
	else data = readJson(dataPath, errs, 'wireframes.json');
	if (data !== null && (typeof data !== 'object' || Array.isArray(data))) {
		errs.push('wireframes.json must be a JSON object');
		data = null;
	}
	if (data) {
		for (const id of ids) if (!(id in data)) errs.push(`wireframes.json has no entry for manifest id ${id}`);
		for (const id of Object.keys(data)) if (!ids.has(id)) errs.push(`wireframes.json has ${id}, which is not in the manifest`);
		let milestones = [];
		let roadmap = '';
		try {
			milestones = JSON.parse(read(join(siteDir, 'src', 'data', 'status.json'))).milestones ?? [];
			roadmap = read(join(repoRoot, 'docs', 'roadmap.md'));
		} catch (e) {
			errs.push(`wireframes.json: cannot read status.json or docs/roadmap.md: ${e.message}`);
		}
		const alts = Object.entries(data).map(([id, v]) => [id, v?.alt]);
		for (const [id, v] of Object.entries(data)) {
			if (!exactKeys(v, WF_DATA_KEYS)) {
				errs.push(`wireframes.json: ${id} must have exactly ${WF_DATA_KEYS.join(', ')}`);
				continue;
			}
			const who = `wireframes.json: ${id}`;
			for (const k of ['title', 'text', 'alt', 'phase_label']) if (typeof v[k] !== 'string' || v[k].trim() === '') errs.push(`${who}: ${k} must be a non-empty string`);
			if (!Array.isArray(v.phase_refs) || v.phase_refs.length === 0) errs.push(`${who}: phase_refs must be a non-empty list`);
			if (typeof v.alt === 'string') {
				if (!v.alt.startsWith('Design preview of')) errs.push(`${who}: alt must start with "Design preview of" (the caption and the badge say "Not built yet")`);
				if (!/\bplaceholder\b/i.test(v.alt)) errs.push(`${who}: alt must say the data shown is placeholder data`);
				for (const e of altProblems(v.alt, v.text, alts.filter(([i]) => i !== id).map(([, a]) => a))) errs.push(`${who}: ${e}`);
			}
			if (typeof v.phase_label === 'string' && !v.phase_label.startsWith('Not built yet · ')) errs.push(`${who}: phase_label must start with "Not built yet · "`);
			for (const r of Array.isArray(v.phase_refs) ? v.phase_refs : []) {
				const p = phaseRefProblem(r, milestones, roadmap);
				if (p) errs.push(`${who}: phase_refs "${r}" ${p}`);
			}
			for (const [k, val] of Object.entries(v)) {
				for (const t of [].concat(val).filter((x) => typeof x === 'string')) {
					if (WF_BANNED.test(t)) errs.push(`${who}: ${k} says "${WF_BANNED.exec(t)[0]}"; a design must not read as built`);
					if (WF_TICKS.test(t)) errs.push(`${who}: ${k} has a tick character`);
				}
			}
		}
	}

	// the built pages
	if (dist) {
		for (const f of walk(dist).filter((p) => p.endsWith('.html'))) {
			const html = read(f);
			const name = rel(dist, f);
			const naming = (attrs) => `${attrOf(attrs, 'src') ?? ''} ${attrOf(attrs, 'srcset') ?? ''}`.includes('/wireframes/');
			const figs = [...html.matchAll(/<figure\b([^>]*)>([\s\S]*?)<\/figure>/gi)].filter((x) => (attrOf(x[1], 'class') ?? '').split(/\s+/).includes('wireframe'));
			let outside = html;
			for (const x of figs) outside = outside.replace(x[0], '');
			for (const t of outside.matchAll(TAG)) {
				if (['img', 'source'].includes(t[1].toLowerCase()) && naming(t[2])) errs.push(`${name}: a wireframe image is outside figure.wireframe`);
			}
			if (figs.length > 0 && !WF_PAGES.includes(name)) errs.push(`${name}: wireframes belong on Home only`);
			for (const x of figs) {
				const inner = x[2];
				const imgs = [...inner.matchAll(TAG)].filter((t) => ['img', 'source'].includes(t[1].toLowerCase()));
				if (!imgs.some((t) => naming(t[2]))) errs.push(`${name}: a figure.wireframe holds no wireframe image`);
				if (imgs.some((t) => `${attrOf(t[2], 'src') ?? ''} ${attrOf(t[2], 'srcset') ?? ''}`.includes('/screens/'))) errs.push(`${name}: a figure.wireframe holds a screenshot`);
				const cap = /<figcaption[^>]*>([\s\S]*?)<\/figcaption>/.exec(inner);
				const text = cap ? plainText(cap[1]) : '';
				if (!cap) errs.push(`${name}: a figure.wireframe has no figcaption`);
				if (!/Not built yet/.test(text)) errs.push(`${name}: a wireframe caption must say "Not built yet"`);
				if (/Demo data/i.test(text)) errs.push(`${name}: a wireframe caption must not say "Demo data"`);
				if (WF_BANNED.test(text) || WF_TICKS.test(text)) errs.push(`${name}: a wireframe caption says "${WF_BANNED.exec(text)?.[0] ?? 'a tick'}"`);
				for (const t of imgs.filter((y) => y[1].toLowerCase() === 'img')) {
					if (!(attrOf(t[2], 'alt') ?? '').startsWith('Design preview of')) errs.push(`${name}: a wireframe <img> alt must start with "Design preview of"`);
					if ((attrOf(t[2], 'loading') ?? '').toLowerCase() !== 'lazy') errs.push(`${name}: a wireframe <img> must have loading="lazy"`);
					const id = /\/wireframes\/([a-z0-9-]+)-\d+\.webp/.exec(attrOf(t[2], 'src') ?? '')?.[1];
					const label = data?.[id]?.phase_label;
					if (!id || !label) errs.push(`${name}: a wireframe <img> names a file with no wireframes.json entry`);
					else if (!text.includes(label)) errs.push(`${name}: the caption of ${id} lacks its phase label "${label}"`);
				}
				const before = html.slice(0, x.index);
				const at = before.lastIndexOf('<section');
				const seg = at < 0 ? '' : before.slice(at);
				if (at < 0 || seg.includes('</section>') || !plainText(seg).includes(WIREFRAME_BADGE)) errs.push(`${name}: a wireframe must follow the badge "${WIREFRAME_BADGE}" in the same section`);
			}
		}
	}
	return errs;
}

/** Run gates; returns { name, errs }[] . `expectedDocs` is the allowlist of doc slugs. */
// ---- Gate 14: the release switch (plan 0024 D7) ----
// One flag, status.json "release". While it is null every marked file keeps its pre-release
// notice; once it is set no notice may be left anywhere. Both directions fail the build.
export const RELEASE_MARKED = ['README.md', 'SECURITY.md', 'CONTRIBUTING.md', 'docs/install.md', 'docs/guides/first-deploy.md'];
const SWITCH_OPEN = '<!-- release-switch:pre -->';
const SWITCH_CLOSE = '<!-- /release-switch:pre -->';

function htmlFiles(dir, out = []) {
	for (const e of readdirSync(dir, { withFileTypes: true })) {
		const p = join(dir, e.name);
		if (e.isDirectory()) htmlFiles(p, out);
		else if (e.name.endsWith('.html')) out.push(p);
	}
	return out;
}

export function gateReleaseSwitch(siteDir, dist) {
	const errs = [];
	const repo = resolve(siteDir, '..');
	let status;
	try {
		status = JSON.parse(readFileSync(join(siteDir, 'src', 'data', 'status.json'), 'utf8'));
	} catch (e) {
		return [`cannot read status.json: ${e.message}`];
	}
	if (!('release' in status)) return ['status.json has no "release" field (null before the first release)'];
	const read = (f) => { try { return readFileSync(join(repo, f), 'utf8'); } catch { return null; } };
	const rel = status.release;
	const changelog = read('CHANGELOG.md') ?? '';
	const finals = [...changelog.matchAll(/^## v(\d+\.\d+\.\d+)(?=\s|$)/gm)].map((m) => m[1]);
	for (const f of RELEASE_MARKED) {
		const text = read(f);
		if (text === null) { errs.push(`${f}: cannot be read`); continue; }
		const opens = text.split(SWITCH_OPEN).length - 1;
		const closes = text.split(SWITCH_CLOSE).length - 1;
		if (opens !== closes) errs.push(`${f}: ${opens} release-switch markers open but ${closes} close`);
		if (rel === null && opens === 0) errs.push(`${f}: no release is published, but the file has no release-switch:pre notice`);
		if (rel !== null && (opens > 0 || closes > 0)) errs.push(`${f}: a release is published, but a release-switch:pre notice is still there`);
	}
	if (rel === null) {
		if (status.stage !== 'Pre-release') errs.push(`status.json: stage is "${status.stage}" but no release is published (it must be "Pre-release")`);
		// The commit you tag for the first release carries its `## vX.Y.Z` section (release.yml
		// takes the notes from it), and the flip comes only after the release is published
		// (RELEASING.md step 7). So one final section may wait for the flip; two cannot.
		if (finals.length > 1) errs.push(`CHANGELOG.md claims a release (## v${finals[1]}) but status.json has release: null`);
		return errs;
	}
	if (status.stage === 'Pre-release') errs.push('status.json: a release is published, so stage must not be "Pre-release"');
	if (typeof rel.version !== 'string' || !/^\d+\.\d+\.\d+$/.test(rel.version)) errs.push('status.json: release.version must look like 0.1.0');
	if (typeof rel.date !== 'string' || !/^\d{4}-\d{2}-\d{2}$/.test(rel.date)) errs.push('status.json: release.date must be a date (YYYY-MM-DD)');
	const ids = Array.isArray(rel.key_ids) ? rel.key_ids : [];
	if (ids.length !== 2 || ids.some((k) => !/^[0-9a-f]{16}$/.test(k))) errs.push('status.json: release.key_ids must be two key ids of 16 hex digits');
	const sec = read('SECURITY.md') ?? '';
	for (const k of ids) if (!sec.includes(k)) errs.push(`SECURITY.md does not contain the release key id ${k}`);
	if (!(read('README.md') ?? '').includes(String(rel.version))) errs.push(`README.md does not mention the released version ${rel.version}`);
	const n = finals.filter((v) => v === rel.version).length;
	if (n !== 1) errs.push(`CHANGELOG.md has ${n} "## v${rel.version}" sections (it needs exactly one)`);
	if (dist && existsSync(dist)) {
		for (const f of htmlFiles(dist)) {
			if (f.includes(`${sep}styleguide${sep}`)) continue;
			if (readFileSync(f, 'utf8').includes('data-release="pre"')) errs.push(`${relative(dist, f)}: a pre-release notice is still in the built page`);
		}
	}
	return errs;
}

export function runGates(dist, { distOnly = false, now = Date.now(), expectedDocs = [], expectedRoots = [], allowErrs = [], siteDir } = {}) {
	const out = [
		['1 no inline code', gateNoInlineCode(dist)],
		['2 _headers', gateHeaders(dist)],
		['3 security.txt', gateSecurityTxt(dist, now)],
		['4 no functions', gateNoFunctions(dist)],
		['5 no styleguide', gateNoStyleguide(dist)],
		['5 screenshot files', gateScreenFiles(dist)],
	];
	if (!distOnly) {
		out.push(['6 docs routes', [...allowErrs, ...gateDocsRoutes(dist, expectedDocs, expectedRoots)]]);
		out.push(['7 links', gateLinks(dist)]);
		if (siteDir) {
			out.push(['10 screens', gateScreens(siteDir, dist)]);
			out.push(['10 stages', gateStages(siteDir)]);
			out.push(['12 benchmarks', gateBenchmarks(siteDir)]);
			out.push(['13 wireframes', gateWireframes(siteDir, dist)]);
			out.push(['14 release switch', gateReleaseSwitch(siteDir, dist)]);
		}
	}
	return out.map(([name, errs]) => ({ name, errs }));
}

if (process.argv[1] && fileURLToPath(import.meta.url) === resolve(process.argv[1])) {
	const args = process.argv.slice(2);
	const distOnly = args.includes('--dist-only');
	const paths = args.filter((a) => !a.startsWith('--'));
	if (paths.length !== 1) {
		console.error('usage: gates.mjs [--dist-only] <dist>');
		process.exit(2);
	}
	const dist = resolve(paths[0]);
	if (!existsSync(dist) || !statSync(dist).isDirectory()) {
		console.error(`gates: ${paths[0]} is not a directory`);
		process.exit(2);
	}
	const siteDir = fileURLToPath(new URL('..', import.meta.url));
	// Gate 6 reads the allowlist (src/docs.config.ts, plain data) and expands it itself.
	let expectedDocs = [];
	let expectedRoots = [];
	let allowErrs = [];
	if (!distOnly) {
		try {
			const cfg = await import(pathToFileURL(join(siteDir, 'src', 'docs.config.ts')).href);
			const ex = expandAllowlist(resolve(siteDir, '..'), cfg.DOC_PATTERNS);
			const r = expectedRoutes(ex.files, cfg.ROOT_ROUTES ?? {});
			expectedDocs = r.slugs;
			expectedRoots = r.roots;
			allowErrs = [...ex.errs, ...r.errs];
		} catch (e) {
			allowErrs = [`cannot read src/docs.config.ts: ${e.message}`];
		}
	}
	let failed = 0;
	for (const g of runGates(dist, { distOnly, siteDir, expectedDocs, expectedRoots, allowErrs })) {
		if (g.errs.length === 0) console.log(`ok   gate ${g.name}`);
		else {
			failed++;
			console.log(`FAIL gate ${g.name}`);
			for (const e of g.errs) console.log(`       ${e}`);
		}
	}
	process.exit(failed ? 1 : 0);
}
