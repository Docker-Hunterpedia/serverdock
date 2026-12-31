// Build gates. They protect what people install through this site and what it claims. Only node:
// built-ins are imported, so this runs with no node_modules (the deploy job runs it before the token step).
//
//   node scripts/gates.mjs [--dist-only] <dist>
//
// --dist-only runs gates 1-5 (what the deploy job re-checks). Without it, the rest run too: they read
// the repository around site/. Exit 0 when every gate passes, 1 otherwise. Output names files and gates
// only, never file contents.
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

/** The one script a page may load: the same-origin file, deferred, written exactly like this. */
export const SITE_SCRIPT = '<script src="/site.js" defer></script>';

/**
 * Gate 1: no <script> but SITE_SCRIPT, no <style>, on*= , style=, javascript: URLs or meta refresh in
 * any HTML, XHTML, SVG or XML file. Attributes may follow "/", a quote or space.
 */
export function gateNoInlineCode(dist) {
	const errs = [];
	for (const f of walk(dist)) {
		if (!/\.(html?|xhtml|svg|xml)$/i.test(f)) continue;
		const name = rel(dist, f);
		const src = read(f).split(SITE_SCRIPT).join('');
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

const isSelf = (t) => t !== null && t.length === 1 && t[0].toLowerCase() === "'self'";

/** Gate 2: _headers has one /* rule with one CSP (script-src exactly 'self', default-src exactly 'none'). */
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
			if (!isSelf(directive(c[0], 'script-src'))) errs.push("_headers CSP: script-src must be exactly 'self'");
			if (!isNone(directive(c[0], 'default-src'))) errs.push("_headers CSP: default-src must be exactly 'none'");
			errs.push(...overrides(c[0], '_headers CSP'));
			if (!c[0].split(';').some((d) => d.trim().toLowerCase() === 'upgrade-insecure-requests')) errs.push('_headers CSP: upgrade-insecure-requests is missing');
		}
	}
	for (const r of rules) {
		if (r.pattern === '/*') continue;
		for (const c of csps(r)) {
			if (!isSelf(directive(c, 'script-src')) && !isNone(directive(c, 'script-src'))) errs.push(`_headers: CSP under ${r.pattern} must set script-src 'self' or 'none'`);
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

const WEBP_CHUNKS = new Set(['VP8 ', 'VP8L', 'VP8X', 'ALPH']);
export const MAX_SCRIPT_BYTES = 2048;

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

/**
 * Gate 5: what the site serves besides text. Pictures under screens/ and template-logos/ are WebP files
 * with no metadata chunks, and the only JavaScript is site.js, at most 2 KB.
 */
export function gateFiles(dist) {
	const errs = [];
	for (const f of walk(dist)) {
		const name = rel(dist, f);
		if (/\.(m?js|cjs|wasm)$/i.test(name) && name !== 'site.js') errs.push(`${name}: the only script is site.js`);
		if (!/^(screens|template-logos)\//.test(name) || name === 'screens/manifest.json') continue;
		if (!name.endsWith('.webp')) errs.push(`${name}: only .webp files belong here`);
		else {
			const p = webpProblem(readFileSync(f));
			if (p) errs.push(`${name}: ${p}`);
		}
	}
	const js = join(dist, 'site.js');
	if (existsSync(js) && statSync(js).size > MAX_SCRIPT_BYTES) errs.push(`site.js is over ${MAX_SCRIPT_BYTES} bytes`);
	return errs;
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

const exactKeys = (o, keys) => o !== null && typeof o === 'object' && !Array.isArray(o) && Object.keys(o).length === keys.length && keys.every((k) => k in o);

function readJson(path, errs, what) {
	try {
		return JSON.parse(read(path));
	} catch (e) {
		errs.push(`${what}: ${e.message}`);
		return null;
	}
}

// ---- Gate 8: pictures and the screenshot manifest ---------------------------------------------------

/** Every <img> has alt, width, height and decoding="async"; screens/ holds exactly what its manifest lists. */
export function gateImages(dist) {
	const errs = [];
	for (const f of walk(dist).filter((p) => p.endsWith('.html'))) {
		for (const m of read(f).matchAll(TAG)) {
			if (m[1].toLowerCase() !== 'img') continue;
			for (const a of ['width', 'height']) if (attrOf(m[2], a) === null) errs.push(`${rel(dist, f)}: <img> has no ${a}`);
			// A bare `alt` is an empty alt: a picture that says nothing the text does not.
			if (!/(?:^|\s)alt(?:[\s=]|$)/i.test(m[2])) errs.push(`${rel(dist, f)}: <img> has no alt`);
			if (attrOf(m[2], 'decoding') !== 'async') errs.push(`${rel(dist, f)}: <img> must have decoding="async"`);
		}
	}
	const dir = join(dist, 'screens');
	let manifest;
	try {
		manifest = JSON.parse(read(join(dir, 'manifest.json')));
	} catch (e) {
		return [...errs, `screens/manifest.json: ${e.code ?? 'not JSON'}`];
	}
	const listed = new Set(['manifest.json']);
	for (const s of manifest.shots ?? []) {
		for (const f of s.files ?? []) {
			listed.add(f.name);
			const file = join(dir, f.name);
			if (!existsSync(file)) errs.push(`screens/${f.name} is listed but missing`);
			else if (statSync(file).size !== f.bytes) errs.push(`screens/${f.name}: its size differs from the manifest`);
		}
	}
	for (const n of readdirSync(dir)) if (!listed.has(n)) errs.push(`screens/${n} is not in the manifest`);
	return errs;
}

// ---- Gate 9: the install command --------------------------------------------------------------------

export const INSTALL_URL = 'https://serverdock.oday-bakkour.com/install.sh';
export const INSTALL_DIRECT_URL = 'https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh';
export const INSTALL_CMD = `curl -fsSL --proto '=https' ${INSTALL_URL} | sudo sh`;
export const INSTALL_COPIES = ['README.md', 'docs/install.md', 'docs/guides/first-deploy.md', 'build/install.sh'];
const RELEASES = 'https://github.com/Docker-Hunterpedia/serverdock/releases/';

/** The one command is the same in the docs and on the built pages, and no page or doc fetches install.sh from anywhere else. */
export function gateInstallCommand(siteDir, dist) {
	const errs = [];
	const repo = resolve(siteDir, '..');
	const text = (p) => { try { return read(p); } catch { return null; } };
	const check = (name, src) => {
		for (const [url] of src.matchAll(/https?:\/\/[^\s"'`<>()]*install\.sh\b/g)) {
			if (url !== INSTALL_URL && !url.startsWith(RELEASES)) errs.push(`${name}: fetches install.sh from an address that is not the site or the releases`);
		}
	};
	for (const f of INSTALL_COPIES) {
		const src = text(join(repo, f));
		if (src === null) errs.push(`${f}: cannot be read`);
		else {
			if (!src.includes(INSTALL_CMD)) errs.push(`${f}: the install command differs from the site's`);
			check(f, src);
		}
	}
	for (const f of walk(dist).filter((p) => p.endsWith('.html'))) check(rel(dist, f), read(f));
	const home = text(join(dist, 'install', 'index.html'));
	const plain = (h) => h.replace(/&#39;|&#x27;/g, "'").replace(/&amp;/g, '&');
	if (home === null || !plain(home).includes(INSTALL_CMD)) errs.push('install/index.html does not show the install command');
	return errs;
}

// ---- Gate 10: redirects -----------------------------------------------------------------------------

/** _redirects holds one rule: the short install address. */
export function gateRedirects(dist) {
	const p = join(dist, '_redirects');
	if (!existsSync(p)) return ['_redirects is missing'];
	const rules = read(p).split('\n').map((l) => l.trim()).filter((l) => l !== '' && !l.startsWith('#'));
	return rules.length === 1 && rules[0].split(/\s+/).join(' ') === `/install.sh ${INSTALL_DIRECT_URL} 302` ? [] : ['_redirects must hold exactly the /install.sh rule'];
}

// ---- Gate 11: the deploy workflow -------------------------------------------------------------------

/** The Cloudflare token is read once, by the step that runs wrangler. */
export function gateDeployWorkflow(siteDir) {
	const p = join(siteDir, '..', '.github', 'workflows', 'site.yml');
	if (!existsSync(p)) return ['.github/workflows/site.yml is missing'];
	const src = read(p).split('\n').filter((l) => !l.trim().startsWith('#')).join('\n');
	const errs = [];
	if ((src.match(/secrets\./g) ?? []).length !== 1) errs.push('site.yml must read exactly one secret');
	const steps = src.split(/\n {6}- /).filter((s) => s.includes('secrets.CLOUDFLARE_API_TOKEN'));
	if (steps.length !== 1 || !/wrangler(@[\d.]+)? pages deploy/.test(steps[0])) errs.push('site.yml: the token belongs to the wrangler step only');
	if (/^\s*pull_request/m.test(src)) errs.push('site.yml must not run on pull requests');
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
			if (readFileSync(f, 'utf8').includes('data-release="pre"')) errs.push(`${relative(dist, f)}: a pre-release notice is still in the built page`);
		}
	}
	return errs;
}

// ---- Gate 15: the Guides page ----

/** /guides/ links every docs/guides/*.md exactly once (counting its cards only). */
export function gateGuidesPage(siteDir, dist) {
	const page = join(dist, 'guides', 'index.html');
	if (!existsSync(page)) return ['guides/index.html is not built'];
	const main = /<main\b[\s\S]*?<\/main>/.exec(read(page))?.[0] ?? '';
	const got = [...main.matchAll(/href="\/docs\/guides\/([^"/]+)\/"/g)].map((m) => m[1]);
	const want = readdirSync(join(siteDir, '..', 'docs', 'guides')).filter((n) => n.endsWith('.md')).map((n) => n.slice(0, -3));
	return [
		...want.filter((s) => got.filter((g) => g === s).length !== 1).map((s) => `guides/index.html does not link docs/guides/${s}.md exactly once`),
		...got.filter((s) => !want.includes(s)).map((s) => `guides/index.html links ${s}, which has no file`),
	];
}

// ---- Gate 16: the changelog pages (plan 0076) ----

/** Letters and digits only, so that Markdown and the HTML made from it can be compared. */
const bare = (s) => s.replace(/[^\p{L}\p{N}]+/gu, '').toLowerCase();
const bareMd = (s) => bare(s.replace(/\]\([^)]*\)/g, ''));
const bareHtml = (s) => bare(s.replace(/<span class="sr-only">[^<]*<\/span>/g, '').replace(/<\/?[a-z][^>]*>/gi, '').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&'));

/** The lines of a version that name a breaking change: in a section, or after "**Breaking changes.**" (":" in a list). "None" is not one, and in a paragraph it speaks for the list items too. */
function breakingStatements(lines) {
	const label = /^(- )?\*\*Breaking changes[.:]\*\*\s*/i;
	const isNone = (l) => /^(- )?none\b/i.test(l);
	const none = lines.some((l) => /^\*\*Breaking changes[.:]\*\*\s*none\b/i.test(l));
	let inside = false;
	return lines.flatMap((l) => {
		if (/^###\s/.test(l)) inside = /^### Breaking change/i.test(l);
		else if (inside && /^- /.test(l)) return [l.replace(label, '- ')];
		else if (label.test(l) && !(none && l.startsWith('- '))) return [l.replace(label, '')];
		return [];
	}).filter((l) => !isNone(l));
}

/**
 * /changelog/ has a page for each final version of CHANGELOG.md up to status.json's release, with its whole
 * text, and nothing else: no "Unreleased", no release candidate, no newer version. It reads the file by itself,
 * so a mistake in src/lib/changelog.ts cannot hide here.
 */
export function gateChangelog(siteDir, dist) {
	const base = join(dist, 'changelog');
	const index = join(base, 'index.html');
	if (!existsSync(index)) return ['changelog/index.html is not built'];
	const errs = [];
	const { release } = JSON.parse(read(join(siteDir, 'src', 'data', 'status.json')));
	const latest = release?.version;
	const num = (v) => v.split('.').reduce((n, x) => n * 10000 + Number(x), 0);
	const sections = read(join(siteDir, '..', 'CHANGELOG.md')).split(/^(?=## )/m).slice(1).map((s) => ({ name: s.slice(3).split(/\s/)[0], date: /\d{4}-\d{2}-\d{2}/.exec(s.split('\n')[0])?.[0], lines: s.split('\n').slice(1) }));
	const want = sections.filter((s) => latest && /^v\d+\.\d+\.\d+$/.test(s.name) && num(s.name.slice(1)) <= num(latest));
	const pages = walk(base).filter((f) => f.endsWith('.html'));
	const names = new Set(want.map((s) => s.name));
	for (const f of pages) {
		const name = rel(base, f);
		if (f !== index && !(name.endsWith('/index.html') && names.has(name.slice(0, -'/index.html'.length)))) errs.push(`changelog/${name}: not a published version`);
		if ((read(f).match(/<h1[\s>]/g) ?? []).length !== 1) errs.push(`changelog/${name}: must have one h1`);
	}
	const overview = read(index);
	for (const { name, date, lines } of want) {
		if (name === `v${latest}` && date !== release.date) errs.push(`CHANGELOG.md and status.json give ${name} two dates`);
		const f = join(base, name, 'index.html');
		if (!existsSync(f)) {
			errs.push(`changelog/${name}/ is not built`);
			continue;
		}
		if (!overview.includes(`href="/changelog/${name}/"`) || !overview.includes(`/releases/tag/${name}"`)) errs.push(`changelog/index.html does not link ${name} and its GitHub release`);
		const text = bareHtml(read(f));
		const lost = lines.filter((l) => !text.includes(bareMd(l))).length;
		if (lost > 0) errs.push(`changelog/${name}/: ${lost} lines of its section are not on the page`);
		// Every breaking change it names is in its box on the overview, at least with its first sentence.
		const article = overview.split('<article').find((a) => a.includes(`aria-labelledby="${name}"`)) ?? '';
		const box = bareHtml(/<section[^>]*rel-break[\s\S]*?<\/section>/.exec(article)?.[0] ?? '');
		const missing = breakingStatements(lines).filter((l) => !box.includes(bareMd(l.split(/[.!?](?:\*\*)?\s/)[0]))).length;
		if (missing > 0) errs.push(`changelog/index.html: ${missing} breaking changes of ${name} are not shown`);
	}
	// What is not out yet: neither the heading nor a line of it, on a page or in the feed. A line that a published
	// version has too, or one as short as "None.", says nothing about what is coming.
	const out = bareMd(want.flatMap((s) => s.lines).join('\n'));
	const hidden = sections.filter((s) => s.name === 'Unreleased').flatMap((s) => s.lines).filter((l) => !l.startsWith('#')).map(bareMd).filter((l) => l.length >= 20 && !out.includes(l));
	for (const f of [...pages, join(base, 'atom.xml')]) {
		if (!existsSync(f)) errs.push('changelog/atom.xml is not built');
		else if (/>\s*(?:ServerDock )?\[?unreleased\]?\s*</i.test(read(f)) || hidden.some((l) => bareHtml(read(f)).includes(l))) errs.push(`changelog/${rel(base, f)}: shows what is not released yet`);
	}
	return errs;
}

/** Run gates; returns { name, errs }[] . `expectedDocs` is the allowlist of doc slugs. */
export function runGates(dist, { distOnly = false, now = Date.now(), expectedDocs = [], expectedRoots = [], allowErrs = [], siteDir } = {}) {
	const out = [
		['1 no inline code', gateNoInlineCode(dist)],
		['2 _headers', gateHeaders(dist)],
		['3 security.txt', gateSecurityTxt(dist, now)],
		['4 no functions', gateNoFunctions(dist)],
		['5 files', gateFiles(dist)],
	];
	if (!distOnly) {
		out.push(['6 docs routes', [...allowErrs, ...gateDocsRoutes(dist, expectedDocs, expectedRoots)]]);
		out.push(['7 links', gateLinks(dist)]);
		out.push(['8 images', gateImages(dist)]);
		out.push(['10 redirects', gateRedirects(dist)]);
		if (siteDir) {
			out.push(['9 install command', gateInstallCommand(siteDir, dist)]);
			out.push(['11 deploy workflow', gateDeployWorkflow(siteDir)]);
			out.push(['12 benchmarks', gateBenchmarks(siteDir)]);
			out.push(['14 release switch', gateReleaseSwitch(siteDir, dist)]);
			out.push(['15 guides page', gateGuidesPage(siteDir, dist)]);
			out.push(['16 changelog', gateChangelog(siteDir, dist)]);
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
