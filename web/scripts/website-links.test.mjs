// The panel links to guides on the public website. This fails when such a link names a page the site
// does not publish from docs/, or a #heading that page does not have. It reads docs/*.md, not a site
// build; a heading's id is GitHub's, which the site keeps.
import assert from 'node:assert/strict';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join, matchesGlob } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { DOC_PATTERNS } from '../../site/src/docs.config.ts';
import { SITE_URL } from '../src/lib/site.ts';

const ROOT = fileURLToPath(new URL('../..', import.meta.url));
const read = (p) => readFileSync(join(ROOT, p), 'utf8');

/** The heading ids of a doc: lower case, no punctuation, "-" for a space, "-1" for a repeat. */
function anchors(md) {
	const seen = new Map();
	const out = new Set();
	for (const line of md.replace(/^\s*(```|~~~)[\s\S]*?^\s*\1/gm, '').split('\n')) {
		const m = /^#{1,6}\s+(.+?)\s*$/.exec(line);
		if (!m) continue;
		const id = m[1].replace(/\[([^\]]*)\]\([^)]*\)/g, '$1').toLowerCase().replace(/[^\p{L}\p{N} _-]/gu, '').replaceAll(' ', '-');
		const n = seen.get(id) ?? 0;
		seen.set(id, n + 1);
		out.add(n ? `${id}-${n}` : id);
	}
	return out;
}

/** Why a path under /docs/ is not a published page or heading; '' when it is one. */
export function linkProblem(path) {
	const m = /^([\w./-]+)\/(?:#([^#]+))?$/.exec(path);
	if (!m) return 'not "<page>/" or "<page>/#<heading>"';
	const file = `docs/${m[1]}.md`;
	if (!DOC_PATTERNS.some((p) => matchesGlob(file, p)) || !existsSync(join(ROOT, file))) return `the site does not publish ${file}`;
	if (m[2] && !anchors(read(file)).has(m[2])) return `${file} has no heading #${m[2]}`;
	return '';
}

const files = (dir, keep) => readdirSync(join(ROOT, dir), { recursive: true }).filter(keep).map((f) => join(dir, f));

/** Every website docs link of the panel, as [file, path under /docs/]. */
function panelLinks() {
	const out = [];
	for (const f of files('web/src', (f) => /\.(ts|svelte)$/.test(f) && f !== 'lib/site.ts')) {
		const s = read(f);
		assert.ok(!s.includes(new URL(SITE_URL).host), `${f}: write website links with docUrl() from lib/site.ts`);
		for (const m of s.matchAll(/\bdocUrl\(([^)]*)\)/g)) {
			const lit = /^'([^']+)'$/.exec(m[1]);
			assert.ok(lit, `${f}: docUrl() takes a string literal, so that this test can read it`);
			out.push([f, lit[1]]);
		}
	}
	// The server's own links: the two constants the panel is sent.
	for (const [f, name] of [['internal/shield/hostchecks.go', 'GuideURL'], ['internal/deploy/syschecks.go', 'ServerChecksDocsURL']]) {
		const url = new RegExp(`\\b${name} = "([^"]+)"`).exec(read(f))?.[1];
		assert.ok(url?.startsWith(`${SITE_URL}/docs/`), `${f}: ${name} is not a page under ${SITE_URL}/docs/`);
		out.push([f, url.slice(`${SITE_URL}/docs/`.length)]);
	}
	return out;
}

test('every website link of the panel is a published page and heading', () => {
	const links = panelLinks();
	assert.ok(links.length > 10, `only ${links.length} links found`);
	assert.deepEqual(links.map(([f, p]) => [f, p, linkProblem(p)]).filter((x) => x[2]), []);
});

test('a wrong page, an unpublished one and a wrong heading are reported', () => {
	assert.equal(linkProblem('install/#server-checks'), '');
	assert.match(linkProblem('guides/no-such-guide/'), /does not publish/);
	assert.match(linkProblem('shielddock/'), /does not publish/);
	assert.match(linkProblem('install/#no-such-heading'), /no heading/);
});
