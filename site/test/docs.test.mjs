import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DOC_PATTERNS, ROOT_ROUTES } from '../src/docs.config.ts';
import { REPO_ROOT, addScrollCue, docDescription, docTitle, expandPatterns, expectedDocSlugs, focusablePre, lastChanged, publishedMap, routeFor } from '../src/lib/docs.mjs';
import { expandAllowlist, expectedRoutes } from '../scripts/gates.mjs';
import { cleanup, fixture } from './helpers.mjs';

test('title: the first "# " heading outside code fences, with inline Markdown stripped', () => {
	assert.equal(docTitle('# Hello\n\ntext'), 'Hello');
	assert.equal(docTitle('intro\n\n# **ServerDock** — `Roadmap` [x](y.md)\n'), 'ServerDock — Roadmap x');
	assert.equal(docTitle('```\n# not a title\n```\n# Real\n'), 'Real');
	assert.equal(docTitle('## Only h2\n'), null);
	assert.equal(docTitle(''), null);
});

test('description: the first paragraph after the title, flattened to one line', () => {
	assert.equal(docDescription('# T\n\nFirst line\nsecond line.\n\nNext paragraph.'), 'First line second line.');
	assert.equal(docDescription('# T\n\n*Draft 1.* See [features](features.md).'), 'Draft 1. See features.');
});

test('description: skips images, lists, tables, quotes and HTML, and is empty when there is no paragraph', () => {
	assert.equal(docDescription('# T\n\n![img](a.svg)\n\n- item\n\n| a |\n|---|\n\n> quote\n\n<p>html</p>\n\nThe real one.'), 'The real one.');
	assert.equal(docDescription('# T\n\n## Next\n'), '');
});

test('description: cut to 160 characters at a word boundary, with an ellipsis', () => {
	const long = Array.from({ length: 60 }, (_, i) => `word${i}`).join(' ');
	const d = docDescription(`# T\n\n${long}`);
	assert.ok(d.length <= 160, String(d.length));
	assert.ok(d.endsWith('…'));
	assert.ok(long.startsWith(d.slice(0, -1)));
	assert.equal(docDescription('# T\n\n' + 'x'.repeat(200)).length, 160);
	assert.equal(docDescription('# T\n\nshort.'), 'short.');
});

// The docs hub takes the number and the title of a decision from its heading (src/pages/docs/index.astro).
test('every decision is headed "# NNNN — Title", with the number of its file', () => {
	const paths = [...publishedMap()].map(([path]) => path).filter((p) => p.startsWith('docs/decisions/'));
	assert.ok(paths.length > 40, `${paths.length} decisions`);
	for (const path of paths) {
		const m = /^(\d{4}) \u2014 .+$/.exec(docTitle(readFileSync(join(REPO_ROOT, path), 'utf8')) ?? '');
		assert.equal(m?.[1], path.slice('docs/decisions/'.length).slice(0, 4), `${path} is not headed "# NNNN — Title"`);
	}
});

test('every published doc has a title and a description of at most 160 characters', () => {
	for (const [path] of publishedMap()) {
		const md = readFileSync(join(REPO_ROOT, path), 'utf8');
		assert.ok(docTitle(md), `${path} has no "# " title`);
		const d = docDescription(md);
		assert.ok(d.length > 0 && d.length <= 160, `${path}: description is ${d.length} characters`);
	}
});

test('routes: docs/*.md go under /docs/, the root files to their own routes', () => {
	assert.equal(routeFor('docs/vision.md'), '/docs/vision/');
	assert.equal(routeFor('docs/decisions/0001-license.md'), '/docs/decisions/0001-license/');
	assert.equal(routeFor('SECURITY.md'), '/security/');
	assert.equal(routeFor('CONTRIBUTING.md'), '/contributing/');
	assert.throws(() => routeFor('README.md'));
});

test('expandPatterns: exact paths and a "*" in the last segment; anything else throws', () => {
	const d = fixture({ 'docs/a.md': '#', 'docs/sub/b.md': '#', 'docs/sub/c.txt': '', 'docs/sub/d.md': '#', 'ROOT.md': '#' });
	try {
		assert.deepEqual(expandPatterns(d, ['docs/a.md', 'docs/sub/*.md', 'ROOT.md', 'docs/missing.md']), ['ROOT.md', 'docs/a.md', 'docs/sub/b.md', 'docs/sub/d.md']);
		for (const bad of ['/etc/passwd', '../x.md', 'docs/*/b.md', 'docs/**/b.md', 'docs/{a,b}.md', 'docs/[ab].md']) assert.throws(() => expandPatterns(d, [bad]), /pattern|allowed/, bad);
	} finally {
		cleanup(d);
	}
});

test('the allowlist: the build and the gate expand it to the same files (two independent implementations)', () => {
	const a = expandPatterns(REPO_ROOT, DOC_PATTERNS);
	const g = expandAllowlist(REPO_ROOT, DOC_PATTERNS);
	assert.deepEqual(g.errs, []);
	assert.deepEqual(g.files, a);
	const r = expectedRoutes(g.files, ROOT_ROUTES);
	assert.deepEqual(r.errs, []);
	assert.deepEqual(r.slugs, expectedDocSlugs());
	assert.deepEqual(r.roots, ['/contributing/', '/security/']);
});

test('the allowlist covers exactly the planned set: six docs, every ADR, SECURITY and CONTRIBUTING', () => {
	const files = expandPatterns(REPO_ROOT, DOC_PATTERNS);
	for (const f of ['docs/vision.md', 'docs/features.md', 'docs/architecture.md', 'docs/roadmap.md', 'docs/security.md', 'docs/ui.md', 'SECURITY.md', 'CONTRIBUTING.md']) assert.ok(files.includes(f), f);
	assert.ok(files.filter((f) => f.startsWith('docs/decisions/')).length >= 12);
	for (const f of files) assert.ok(!/^docs\/(plans|research|wireframes|accessibility|diagrams|assets|api)\//.test(f), `${f} must stay unpublished`);
});

test('the gate expansion rejects patterns that match nothing, "*" in a directory, and files without a route', () => {
	const d = fixture({ 'docs/a.md': '#', 'other/x.md': '#' });
	try {
		assert.match(expandAllowlist(d, ['docs/gone.md']).errs[0], /matches no file/);
		assert.match(expandAllowlist(d, ['docs/*/a.md']).errs[0], /unsupported/);
		assert.match(expandAllowlist(d, ['../a.md']).errs[0], /unsupported/);
		assert.match(expectedRoutes(['other/x.md'], {}).errs[0], /no route/);
	} finally {
		cleanup(d);
	}
});

test('lastChanged: the %cs date from git, and null for a shallow clone, a failure or odd output', () => {
	const fake = (answers) => (cmd, args) => {
		const key = args.slice(2).join(' ');
		for (const [re, v] of answers) if (re.test(key)) {
			if (v instanceof Error) throw v;
			return v + '\n';
		}
		throw new Error('unexpected ' + key);
	};
	const ok = fake([[/is-shallow/, 'false'], [/^log -1 --format=%cs -- docs\/vision\.md$/, '2026-11-21']]);
	assert.equal(lastChanged('/r', 'docs/vision.md', ok), '2026-11-21');
	assert.equal(lastChanged('/r', 'docs/vision.md', fake([[/is-shallow/, 'true']])), null);
	assert.equal(lastChanged('/r', 'docs/vision.md', fake([[/is-shallow/, new Error('no git')]])), null);
	assert.equal(lastChanged('/r', 'x.md', fake([[/is-shallow/, 'false'], [/log/, '']])), null);
	assert.equal(lastChanged('/r', 'x.md', fake([[/is-shallow/, 'false'], [/log/, 'Mon Nov 21 by Someone']])), null);
});

test('lastChanged reads only the date format (no names or emails)', () => {
	const seen = [];
	lastChanged('/r', 'a.md', (cmd, args) => {
		seen.push(args.join(' '));
		return args.includes('--is-shallow-repository') ? 'false' : '2026-01-02';
	});
	assert.ok(seen.some((s) => s.includes('--format=%cs')));
	assert.ok(!seen.some((s) => /%an|%ae|%cn|%ce|%aN|%aE/.test(s)));
});

test('real git: a published doc has a last-changed date (null only in a shallow clone)', () => {
	const d = lastChanged(REPO_ROOT, 'docs/vision.md');
	if (d !== null) assert.match(d, /^\d{4}-\d{2}-\d{2}$/);
});

test('focusablePre and addScrollCue', () => {
	assert.equal(focusablePre('<pre class="x"><code>a</code></pre>'), '<pre tabindex="0" class="x"><code>a</code></pre>');
	assert.equal(focusablePre('<pre tabindex="0"><code>a</code></pre>'), '<pre tabindex="0"><code>a</code></pre>');
	assert.equal(focusablePre('<p>pre</p><prefix>'), '<p>pre</p><prefix>');
	assert.match(addScrollCue('<div class="table-region" role="region"><table></table></div>'), /^<p class="scroll-cue">Scroll sideways for more columns<\/p>\n<div class="table-region"/);
});

// ---- status.json against docs/roadmap.md ---------------------------------------------------------

const status = JSON.parse(readFileSync(new URL('../src/data/status.json', import.meta.url), 'utf8'));
const roadmap = readFileSync(join(REPO_ROOT, 'docs/roadmap.md'), 'utf8');

test('status.json: the milestone order is the order roadmap.md gives', () => {
	const m = /Milestone order[^:]*:\s*(M1[^—]*)—[^.]*?then ((?:M\d[ab]?(?:, )?)+)/.exec(roadmap);
	assert.ok(m, 'the "Milestone order" sentence in docs/roadmap.md was not found; update this test with it');
	const order = [...m[1].matchAll(/M\d[ab]?/g), ...m[2].matchAll(/M\d[ab]?/g)].map((x) => x[0]);
	assert.deepEqual(status.milestones.map((x) => x.id), order);
	assert.equal(status.early_usable, order[order.length - 1 - m[2].match(/M\d[ab]?/g).length]);
});

test('status.json: "done" is a prefix of the order, and roadmap.md says each done milestone is built and no open one is', () => {
	const states = status.milestones.map((x) => x.state);
	const rank = { done: 0, built: 1, next: 2 };
	assert.deepEqual(states, [...states].sort((a, b) => rank[a] - rank[b]), 'states must run done, built, next');
	for (const m of status.milestones) {
		const built = new RegExp(`\\bbuilt in ${m.id}\\b`, 'i').test(roadmap);
		if (m.state === 'done') assert.ok(built, `roadmap.md never says "built in ${m.id}", but status.json lists it as done`);
		else assert.ok(!built, `roadmap.md says "built in ${m.id}", but status.json lists it as ${m.state}`);
	}
});

test('status.json: the stage matches the README and the install script is not claimed', () => {
	assert.ok(!('install_script' in status), 'install_script is replaced by release');
	if (status.release === null) {
		assert.equal(status.stage, 'Pre-release');
		assert.match(roadmap, /- \[ \] Install script/);
	} else {
		assert.equal(status.stage, 'Early');
		assert.match(status.release.version, /^\d+\.\d+\.\d+$/);
		assert.match(status.release.date, /^\d{4}-\d{2}-\d{2}$/);
		assert.equal(status.release.key_ids.length, 2);
	}
	assert.match(roadmap, /Install script with pre-flight checks \(M7a\)/);
	assert.match(status.as_of, /^\d{4}-\d{2}-\d{2}$/);
	assert.equal(status.source, 'docs/roadmap.md');
	for (const m of status.milestones) assert.ok(m.title.length > 0 && ['done', 'built', 'next'].includes(m.state));
});

// ---- symlinks are refused (security review of step 3) ---------------------------------------------

// <tmp>/outside/x.md, <tmp>/outside/dir/a.md ; <tmp>/repo/docs/real.md, docs/unlisted.md
function repoWith(make) {
	const tmp = mkdtempSync(join(tmpdir(), 'site-symlink-'));
	mkdirSync(join(tmp, 'outside/dir'), { recursive: true });
	writeFileSync(join(tmp, 'outside/x.md'), '# secret');
	writeFileSync(join(tmp, 'outside/dir/a.md'), '# secret');
	mkdirSync(join(tmp, 'repo/docs'), { recursive: true });
	writeFileSync(join(tmp, 'repo/docs/real.md'), '# real');
	writeFileSync(join(tmp, 'repo/docs/unlisted.md'), '# unlisted');
	make(join(tmp, 'repo'), tmp);
	return tmp;
}
const CASES = {
	'an allowlisted doc that is a symlink to a file outside the repo': [(r, t) => symlinkSync(join(t, 'outside/x.md'), join(r, 'docs/ui.md')), ['docs/ui.md']],
	'an allowlisted doc that is a symlink to an in-repo file that is not allowlisted': [(r) => symlinkSync(join(r, 'docs/unlisted.md'), join(r, 'docs/ui.md')), ['docs/ui.md']],
	'a symlinked folder on the path of an exact pattern': [(r, t) => symlinkSync(join(t, 'outside/dir'), join(r, 'docs/decisions')), ['docs/decisions/a.md']],
	'a symlinked folder under a "*" pattern': [(r, t) => symlinkSync(join(t, 'outside/dir'), join(r, 'docs/decisions')), ['docs/decisions/*.md']],
	'a symlink matched by a "*" pattern': [(r, t) => { mkdirSync(join(r, 'docs/decisions')); symlinkSync(join(t, 'outside/x.md'), join(r, 'docs/decisions/0001.md')); }, ['docs/decisions/*.md']],
	'a root file that is a symlink': [(r, t) => symlinkSync(join(t, 'outside/x.md'), join(r, 'SECURITY.md')), ['SECURITY.md']],
};
for (const [name, [make, patterns]] of Object.entries(CASES)) {
	test(`symlinks are refused by the build and by gate 6: ${name}`, () => {
		const tmp = repoWith(make);
		try {
			assert.throws(() => expandPatterns(join(tmp, 'repo'), patterns), /symlink/);
			const g = expandAllowlist(join(tmp, 'repo'), patterns);
			assert.ok(g.errs.some((e) => /symlink/.test(e)), JSON.stringify(g));
			assert.deepEqual(g.files.filter((f) => /ui\.md|decisions|SECURITY/.test(f)), []);
		} finally {
			rmSync(tmp, { recursive: true, force: true });
		}
	});
}

test('regular files and real folders still pass', () => {
	const tmp = repoWith((r) => { mkdirSync(join(r, 'docs/decisions')); writeFileSync(join(r, 'docs/decisions/0001.md'), '# a'); });
	try {
		assert.deepEqual(expandPatterns(join(tmp, 'repo'), ['docs/real.md', 'docs/decisions/*.md']), ['docs/decisions/0001.md', 'docs/real.md']);
		assert.deepEqual(expandAllowlist(join(tmp, 'repo'), ['docs/real.md', 'docs/decisions/*.md']), { files: ['docs/decisions/0001.md', 'docs/real.md'], errs: [] });
	} finally {
		rmSync(tmp, { recursive: true, force: true });
	}
});
