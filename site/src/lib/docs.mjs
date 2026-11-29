// Helpers for the published docs (plan 0014 section 3.3). Plain .mjs on Node built-ins
// only, so the Astro config, the pages and the unit tests can all import it.
import { execFileSync } from 'node:child_process';
import { existsSync, lstatSync, readdirSync } from 'node:fs';
import { join, posix, resolve } from 'node:path';
import { DOC_PATTERNS, ROOT_ROUTES } from '../docs.config.ts';

/**
 * The repo root: the parent of site/. Every script (npm scripts, tests, the Astro build) runs
 * with site/ as the working directory, like src/pages/og.png.ts. (import.meta.url is not
 * usable here: the page code is bundled, so its location moves.)
 */
export const REPO_ROOT = resolve(process.cwd(), '..');
if (!existsSync(join(REPO_ROOT, 'site', 'src', 'docs.config.ts'))) throw new Error('docs.mjs: run from the site/ directory (the repo root was expected one level up)');

/**
 * Symlinks are refused by design: a doc, or a folder on its path, that is a symlink could
 * publish a file from anywhere. Throws when `rel` (a repo path) or any folder above it is a
 * symlink, or when `rel` is not a regular file (`dirOnly`: not a directory).
 */
export function assertNoSymlinks(root, rel, dirOnly = false) {
	const parts = rel.split('/');
	for (let i = 1; i <= parts.length; i++) {
		const sub = parts.slice(0, i).join('/');
		const st = lstatSync(join(root, sub));
		if (st.isSymbolicLink()) throw new Error(`docs.config.ts: "${sub}" is a symlink; symlinks are refused (they could publish a file from outside the allowlist)`);
		const last = i === parts.length;
		if (last ? (dirOnly ? !st.isDirectory() : !st.isFile()) : !st.isDirectory()) throw new Error(`docs.config.ts: "${sub}" is not a ${last && !dirOnly ? 'regular file' : 'folder'}`);
	}
}

/**
 * Expand allowlist patterns to the repo files they match, sorted. Only an exact path or a
 * "*" in the last segment is supported; anything else throws, so a pattern can never match
 * more than its author expected.
 */
const isLink = (p) => { try { return lstatSync(p).isSymbolicLink(); } catch { return false; } };

export function expandPatterns(root, patterns) {
	const out = new Set();
	for (const p of patterns) {
		if (p.startsWith('/') || p.split('/').includes('..') || /[?[\]{}!]/.test(p)) throw new Error(`docs.config.ts: unsupported pattern "${p}"`);
		const dir = posix.dirname(p);
		const base = posix.basename(p);
		if (dir.includes('*')) throw new Error(`docs.config.ts: "*" is allowed in the last path segment only ("${p}")`);
		if (!base.includes('*')) {
			if (!existsSync(join(root, p)) && !isLink(join(root, p))) continue;
			assertNoSymlinks(root, p);
			out.add(p);
			continue;
		}
		const re = new RegExp('^' + base.split('*').map((s) => s.replace(/[.+^$()|\\]/g, '\\$&')).join('[^/]*') + '$');
		const abs = join(root, dir === '.' ? '' : dir);
		if (!existsSync(abs) && !isLink(abs)) continue;
		if (dir !== '.') assertNoSymlinks(root, dir, true);
		for (const e of readdirSync(abs, { withFileTypes: true })) {
			if (!re.test(e.name)) continue;
			const rel = dir === '.' ? e.name : `${dir}/${e.name}`;
			assertNoSymlinks(root, rel);
			out.add(rel);
		}
	}
	return [...out].sort();
}

/** The route of a published repo file, e.g. docs/vision.md -> /docs/vision/ and SECURITY.md -> /security/. */
export function routeFor(repoPath, rootRoutes = ROOT_ROUTES) {
	if (rootRoutes[repoPath]) return rootRoutes[repoPath];
	const m = /^docs\/(.+)\.md$/.exec(repoPath);
	if (!m) throw new Error(`${repoPath} has no route`);
	return `/docs/${m[1]}/`;
}

/** A Map of published repo path -> route. */
export function publishedMap(root = REPO_ROOT, patterns = DOC_PATTERNS) {
	return new Map(expandPatterns(root, patterns).map((p) => [p, routeFor(p)]));
}

/** The doc slugs (the part after /docs/) a build must produce, sorted. */
export function expectedDocSlugs(root = REPO_ROOT, patterns = DOC_PATTERNS) {
	return [...publishedMap(root, patterns).values()]
		.filter((r) => r.startsWith('/docs/'))
		.map((r) => r.slice('/docs/'.length, -1))
		.sort();
}

const strip = (s) => s.replace(/`([^`]*)`/g, '$1').replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1').replace(/[*_]{1,3}([^*_]+)[*_]{1,3}/g, '$1').replace(/<[^>]+>/g, '').replace(/\s+/g, ' ').trim();

/** Lines outside fenced code blocks, with their 1-based line numbers. */
function proseLines(md) {
	const out = [];
	let fence = null;
	md.split('\n').forEach((line, i) => {
		const f = /^\s{0,3}(`{3,}|~{3,})/.exec(line);
		if (f) {
			if (fence === null) fence = f[1][0];
			else if (f[1][0] === fence) fence = null;
			return;
		}
		if (fence === null) out.push([i + 1, line]);
	});
	return out;
}

/** The text of the first "# " heading, or null. */
export function docTitle(md) {
	for (const [, l] of proseLines(md)) {
		const m = /^#\s+(.+?)\s*#*\s*$/.exec(l);
		if (m) return strip(m[1]);
	}
	return null;
}

/**
 * The first real paragraph after the title (plain text, not a heading, list, table, quote,
 * rule, image-only line or HTML), cut to 160 characters at a word boundary with an ellipsis.
 */
export function docDescription(md, max = 160) {
	let seenTitle = false;
	let para = [];
	const lines = proseLines(md);
	const flush = () => strip(para.join(' '));
	for (const [, l] of lines) {
		if (!seenTitle) {
			if (/^#\s+/.test(l)) seenTitle = true;
			continue;
		}
		const t = l.trim();
		const skip = t === '' || /^(#{1,6}\s|[-*+]\s|\d+[.)]\s|>|\||<|!\[|---+$|===+$|\*\*\*+$|\[[^\]]+\]:)/.test(t);
		if (skip) {
			if (para.length) break;
			continue;
		}
		para.push(t);
	}
	let text = flush();
	if (text.length <= max) return text;
	text = text.slice(0, max - 1);
	const cut = text.lastIndexOf(' ');
	return (cut > max * 0.6 ? text.slice(0, cut) : text).replace(/[\s,;:.-]+$/, '') + '…';
}

/**
 * The date (YYYY-MM-DD) of the last commit that changed a file, from `git log -1 --format=%cs`
 * (the date only: no names or emails are read). Returns null when git is missing, the repo
 * is shallow (every file would then show the same, wrong date) or the file has no history.
 */
export function lastChanged(root, repoPath, git = execFileSync) {
	const run = (args) => git('git', ['-C', root, ...args], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] }).trim();
	try {
		if (run(['rev-parse', '--is-shallow-repository']) !== 'false') return null;
		const d = run(['log', '-1', '--format=%cs', '--', repoPath]);
		return /^\d{4}-\d{2}-\d{2}$/.test(d) ? d : null;
	} catch {
		return null;
	}
}

/**
 * Make every <pre> focusable, so a code block that scrolls sideways works with a keyboard
 * (axe: scrollable-region-focusable). Done on the rendered HTML because the highlighter
 * replaces the <pre> after the Markdown plugins have run.
 */
export const focusablePre = (html) => html.replace(/<pre(?=[\s>])(?![^>]*\btabindex=)/g, '<pre tabindex="0"');

/** role="list" on task lists, whose items lose their bullets (Safari drops list semantics from unstyled lists). */
export const taskListRole = (html) => html.replace(/<ul>(\s*<li><span class="sr-only">(?:Done|Not done yet): )/g, '<ul role="list">$1');

/** The "Scroll sideways" cue before every table region (shown below 37.5rem by CSS). */
export const addScrollCue = (html) =>
	html.replace(/<div class="table-region"/g, '<p class="scroll-cue">Scroll sideways for more columns</p>\n<div class="table-region"');
