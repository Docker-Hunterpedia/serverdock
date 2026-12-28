// Rewrites relative links and images in the published docs (plan 0014 section 3.3).
// Plain Node built-ins; the Markdown plugin at the bottom is for Astro's Sätteri pipeline.
//
// The six rules, for a link or image written in the doc at <docRepoPath>:
//  1. Resolve the target with realpath. A path outside the repo root fails the build.
//  2. A target that is a published doc becomes its site route, keeping the #anchor.
//  3. Any other repo file becomes <repo>/blob/main/<path> (a folder: /tree/main/), and the
//     link text gets a visually hidden " (on GitHub)".
//  4. An image under docs/ is served from /docs-assets/<path under docs/>, with width,
//     height and loading="lazy".
//  5. A missing target fails the build, naming the file and line.
//  6. An absolute http, https or mailto URL is left as it is; any other scheme fails the build.
import { existsSync, readFileSync, realpathSync, statSync } from 'node:fs';
import { dirname, isAbsolute, relative, resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

export class LinkError extends Error {
	constructor(where, message) {
		super(`${where}: ${message}`);
		this.name = 'LinkError';
	}
}

const ABSOLUTE_SCHEMES = new Set(['http', 'https', 'mailto']);
const SCHEME = /^[a-zA-Z][a-zA-Z0-9+.-]*:/;
export const ASSET_BASE = '/docs-assets/';
// The hidden words for assistive technology, and a visible arrow (drawn by CSS, so it is not read) that marks a link leaving the site.
export const GITHUB_HINT = '<span class="sr-only"> (on GitHub)</span>';
export const GITHUB_ARROW = '<span class="ext" aria-hidden="true"></span>';

const within = (root, p) => p === root || p.startsWith(root + sep);
const encodePath = (p) => p.split('/').map(encodeURIComponent).join('/');

/** Pixel size [width, height] of an SVG (width/height attributes, else viewBox), PNG, GIF or WebP; null if unknown. */
export function imageSize(file) {
	const buf = readFileSync(file);
	if (buf.length > 24 && buf.toString('latin1', 1, 4) === 'PNG') return [buf.readUInt32BE(16), buf.readUInt32BE(20)];
	if (buf.length > 10 && buf.toString('latin1', 0, 3) === 'GIF') return [buf.readUInt16LE(6), buf.readUInt16LE(8)];
	if (buf.length >= 30 && buf.toString('latin1', 0, 4) === 'RIFF' && buf.toString('latin1', 8, 12) === 'WEBP') {
		const id = buf.toString('latin1', 12, 16);
		if (id === 'VP8X') return [1 + buf.readUIntLE(24, 3), 1 + buf.readUIntLE(27, 3)];
		if (id === 'VP8L') return [1 + (buf.readUInt32LE(21) & 0x3fff), 1 + ((buf.readUInt32LE(21) >>> 14) & 0x3fff)];
		if (id === 'VP8 ') return [buf.readUInt16LE(26) & 0x3fff, buf.readUInt16LE(28) & 0x3fff];
		return null;
	}
	const head = buf.toString('utf8', 0, 4096);
	const svg = /<svg\b([^>]*)>/i.exec(head);
	if (svg) {
		const attr = (n) => new RegExp(`\\s${n}\\s*=\\s*"([\\d.]+)(?:px)?"`).exec(svg[1])?.[1];
		let w = Number(attr('width'));
		let h = Number(attr('height'));
		if (!(w > 0 && h > 0)) {
			const vb = /\sviewBox\s*=\s*"\s*[-\d.]+[ ,]+[-\d.]+[ ,]+([\d.]+)[ ,]+([\d.]+)\s*"/.exec(svg[1]);
			if (vb) [w, h] = [Number(vb[1]), Number(vb[2])];
		}
		if (w > 0 && h > 0) return [Math.round(w), Math.round(h)];
	}
	return null;
}

/**
 * Resolve one link or image target.
 *   href    the target as written in the doc
 *   where   "file:line" for error messages
 *   opts    { docFile, repoRoot, published, repo, image }
 *             docFile    absolute path of the doc that holds the link
 *             repoRoot   the repo root
 *             published  Map of published repo path -> site route
 *             repo       the repo URL, with no trailing slash
 *             image      true for ![](...)
 * Returns { href, github } for a link, or { src, width, height } for an image.
 * `href` is unchanged for a fragment-only or absolute URL (`same: true`).
 */
export function resolveTarget(href, where, opts) {
	const { docFile, repoRoot, published, repo, image = false } = opts;
	const raw = href.trim();
	if (raw === '') throw new LinkError(where, 'empty link target');
	if (raw.startsWith('//')) throw new LinkError(where, `"${raw}" is a protocol-relative URL; write https://`);
	if (SCHEME.test(raw)) {
		if (image) throw new LinkError(where, `remote image "${raw}": the site's CSP allows only its own images`);
		const scheme = raw.slice(0, raw.indexOf(':')).toLowerCase();
		if (!ABSOLUTE_SCHEMES.has(scheme)) throw new LinkError(where, `"${raw}": only http, https and mailto links are allowed`);
		return { href: raw, same: true }; // rule 6
	}
	if (raw.startsWith('#')) {
		if (image) throw new LinkError(where, `image "${raw}" has no file`);
		return { href: raw, same: true };
	}
	if (raw.startsWith('/') || isAbsolute(raw)) throw new LinkError(where, `"${raw}" is an absolute path; write it relative to this file`);
	const hash = raw.indexOf('#');
	const withQuery = hash < 0 ? raw : raw.slice(0, hash);
	const fragment = hash < 0 ? '' : raw.slice(hash); // includes "#"
	let pathPart = withQuery.split('?')[0];
	try {
		pathPart = decodeURIComponent(pathPart);
	} catch {
		throw new LinkError(where, `bad percent-escape in "${raw}"`);
	}
	if (pathPart.includes('\0')) throw new LinkError(where, 'NUL byte in a link target');
	const root = realpathSync(repoRoot);
	// 1. Outside the repo, first lexically, then by realpath (a symlink can lead out).
	const lexical = resolve(realpathSync(dirname(docFile)), pathPart);
	if (!within(root, lexical)) throw new LinkError(where, `"${raw}" leaves the repository`);
	// 5. Missing.
	if (!existsSync(lexical)) throw new LinkError(where, `"${raw}" does not exist`);
	let real;
	try {
		real = realpathSync(lexical);
	} catch {
		throw new LinkError(where, `"${raw}" cannot be resolved`);
	}
	if (!within(root, real)) throw new LinkError(where, `"${raw}" resolves outside the repository (a symlink?)`);
	const rel = relative(root, real).split(sep).join('/');
	const isDir = statSync(real).isDirectory();
	if (image) {
		if (isDir) throw new LinkError(where, `image "${raw}" is a folder`);
		if (!rel.startsWith('docs/')) throw new LinkError(where, `image "${raw}" is outside docs/, so it cannot be served`);
		const size = imageSize(real);
		if (!size) throw new LinkError(where, `image "${raw}": cannot read its size (only SVG, PNG, GIF and WebP are supported)`);
		return { src: ASSET_BASE + encodePath(rel.slice('docs/'.length)), width: size[0], height: size[1] };
	}
	// 2. A published doc.
	if (!isDir && published.has(rel)) return { href: published.get(rel) + fragment, github: false };
	// 3. Anything else in the repo goes to GitHub.
	return { href: `${repo}/${isDir ? 'tree' : 'blob'}/main/${encodePath(rel)}${fragment}`, github: true };
}

/**
 * The Sätteri mdast plugin. `settings` is { repoRoot, published, repo }; it is called once per
 * document and reads the document path from ctx.fileURL.
 */
export function rewriteLinksPlugin(settings) {
	return () => {
		let docFile = null;
		const base = (ctx) => {
			if (docFile === null) {
				if (!ctx.fileURL) throw new LinkError('(unknown file)', 'the document path is unknown');
				docFile = fileURLToPath(ctx.fileURL);
			}
			return docFile;
		};
		const whereOf = (node, ctx) => `${relative(settings.repoRoot, base(ctx)).split(sep).join('/')}:${node.position?.start?.line ?? '?'}`;
		return {
			name: 'rewrite-links',
			options: { position: true },
			link(node, ctx) {
				const r = resolveTarget(node.url ?? '', whereOf(node, ctx), { ...settings, docFile: base(ctx) });
				if (r.same) return;
				ctx.setField(node, 'url', r.href);
				if (r.github) {
					ctx.appendChild(node, { type: 'html', value: GITHUB_HINT });
					ctx.appendChild(node, { type: 'html', value: GITHUB_ARROW });
				}
			},
			image(node, ctx) {
				const r = resolveTarget(node.url ?? '', whereOf(node, ctx), { ...settings, docFile: base(ctx), image: true });
				ctx.setField(node, 'url', r.src);
				ctx.setField(node, 'data', { hProperties: { width: r.width, height: r.height, loading: 'lazy', decoding: 'async' } });
			},
			definition(node, ctx) {
				// Reference-style definitions have no link text to carry the hint, so refuse them.
				throw new LinkError(whereOf(node, ctx), 'reference-style link definitions are not supported; use inline links');
			},
		};
	};
}
