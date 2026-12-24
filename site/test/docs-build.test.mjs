// Builds the real site once and checks the docs pipeline against the real docs:
// the routes equal the allowlist, GitHub-style anchors resolve, and the rendering rules hold.
import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, relative, sep } from 'node:path';
import { fileURLToPath } from 'node:url';
import { DOC_PATTERNS, ROOT_ROUTES } from '../src/docs.config.ts';
import { REPO_ROOT, expandPatterns, expectedDocSlugs, routeFor } from '../src/lib/docs.mjs';
import { gateDocsRoutes, gateLinks, gateNoInlineCode, runGates } from '../scripts/gates.mjs';
const status = JSON.parse(readFileSync(new URL('../src/data/status.json', import.meta.url), 'utf8'));

const root = fileURLToPath(new URL('..', import.meta.url));
let out;
before(() => {
	// Astro's content cache is keyed by file content, not by the plugin code: a stale cache would hide a plugin change.
	for (const d of ['.astro', 'node_modules/.astro']) rmSync(join(root, d), { recursive: true, force: true });
	out = mkdtempSync(join(tmpdir(), 'site-docs-build-'));
	const env = { ...process.env, ASTRO_TELEMETRY_DISABLED: '1' };
	delete env.SITE_STYLEGUIDE;
	const r = spawnSync('npx', ['--no-install', 'astro', 'build', '--outDir', out], { cwd: root, env });
	assert.equal(r.status, 0, r.stderr.toString() + r.stdout.toString());
});
after(() => rmSync(out, { recursive: true, force: true }));

const walk = (d) => readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(join(d, e.name)) : [join(d, e.name)]));
const read = (p) => readFileSync(p, 'utf8');
const files = expandPatterns(REPO_ROOT, DOC_PATTERNS);
const pageOf = (f) => join(out, routeFor(f), 'index.html');

test('the dist/docs routes equal the expanded allowlist, and the root files are built at their own routes', () => {
	const built = walk(join(out, 'docs'))
		.map((f) => relative(join(out, 'docs'), f).split(sep).join('/'))
		.filter((f) => f.endsWith('/index.html'))
		.map((f) => f.slice(0, -'/index.html'.length))
		.sort();
	assert.deepEqual(built, expectedDocSlugs());
	assert.deepEqual(gateDocsRoutes(out, expectedDocSlugs(), Object.values(ROOT_ROUTES)), []);
	for (const f of files) assert.ok(existsSync(pageOf(f)), `${f} was not built`);
});

test('nothing outside the allowlist is published: plans, research, wireframes and the other docs have no page', () => {
	for (const p of ['plans', 'research', 'wireframes', 'accessibility', 'diagrams', 'assets', 'api', 'decisions']) assert.ok(!existsSync(join(out, 'docs', p, 'index.html')), p);
	const html = walk(out).filter((f) => f.endsWith('.html')).map(read).join('\n');
	assert.ok(!/\/docs\/(plans|research|wireframes)\//.test(html.replace(/https:\/\/github\.com[^"]*/g, '')), 'a link points at an unpublished doc on this site');
});

test('every gate that runs on dist passes for the docs pages', () => {
	assert.deepEqual(gateNoInlineCode(out), []);
	assert.deepEqual(gateLinks(out), []);
	const g = runGates(out, { expectedDocs: expectedDocSlugs(), expectedRoots: Object.values(ROOT_ROUTES) });
	for (const x of g) assert.deepEqual(x.errs, [], x.name);
});

// GitHub's heading slug rules, written out here a second time so a bug in the build's slugger
// (github-slugger, inside Astro) cannot hide a broken anchor: lower-case, drop everything except
// letters, marks, numbers, "_", "-" and spaces, spaces become "-", a repeat gets "-1", "-2", ...
function githubSlugs(md) {
	const seen = new Map();
	const slugs = [];
	let fence = null;
	for (const line of md.split('\n')) {
		const f = /^\s{0,3}(`{3,}|~{3,})/.exec(line);
		if (f) {
			fence = fence === null ? f[1][0] : fence === f[1][0] ? null : fence;
			continue;
		}
		if (fence !== null) continue;
		const h = /^#{1,6}\s+(.+?)\s*#*\s*$/.exec(line);
		if (!h) continue;
		const text = h[1].replace(/`([^`]*)`/g, '$1').replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1').replace(/[*_]{1,3}([^*_]+)[*_]{1,3}/g, '$1').replace(/<[^>]+>/g, '');
		const base = text.toLowerCase().replace(/[^\p{L}\p{M}\p{N}\p{Pc}\- ]/gu, '').replace(/ /g, '-');
		const n = seen.get(base) ?? 0;
		seen.set(base, n + 1);
		slugs.push(n === 0 ? base : `${base}-${n}`);
	}
	return slugs;
}
const idsOf = (html) => new Set([...html.matchAll(/<h[1-6]\b[^>]*\sid="([^"]+)"/g)].map((m) => m[1]));

test('every heading of every published doc has the id GitHub would give it', () => {
	let total = 0;
	for (const f of files) {
		const ids = idsOf(read(pageOf(f)));
		for (const slug of githubSlugs(read(join(REPO_ROOT, f)))) {
			total++;
			assert.ok(ids.has(slug), `${f}: GitHub's anchor #${slug} is not an id on ${routeFor(f)}`);
		}
	}
	assert.ok(total > 100, `only ${total} headings were checked`);
});

test('every #anchor written in a published doc exists on its target, by GitHub rules and in the built page', () => {
	const published = new Map(files.map((f) => [f, null]));
	let checked = 0;
	for (const f of files) {
		let fence = false;
		const lines = read(join(REPO_ROOT, f)).split('\n');
		lines.forEach((line, i) => {
			if (/^\s{0,3}(```|~~~)/.test(line)) fence = !fence;
			if (fence) return;
			for (const m of line.matchAll(/\]\(([^)\s]*?)#([^)\s]+)\)/g)) {
				if (/^[a-z]+:/i.test(m[1])) continue;
				const target = m[1] === '' ? f : relative(REPO_ROOT, join(REPO_ROOT, f, '..', decodeURIComponent(m[1]))).split(sep).join('/');
				if (!published.has(target)) continue; // an unpublished doc: the link goes to GitHub
				checked++;
				const md = read(join(REPO_ROOT, target));
				assert.ok(githubSlugs(md).includes(m[2]), `${f}:${i + 1}: #${m[2]} is not a heading of ${target} by GitHub's rules`);
				assert.ok(idsOf(read(pageOf(target))).has(m[2]), `${f}:${i + 1}: #${m[2]} is not an id on ${routeFor(target)}`);
			}
		});
	}
	assert.ok(checked >= 8, `only ${checked} anchors to published docs were checked`);
});

test('rendering rules: one h1 first, source and edit links, tables in labelled regions, code focusable, task marks instead of checkboxes', () => {
	for (const f of files) {
		const html = read(pageOf(f));
		assert.equal((html.match(/<h1\b/g) ?? []).length, 1, `${f}: exactly one h1`);
		assert.ok(html.indexOf('<h1') < html.indexOf('class="doc-meta"'), `${f}: the h1 comes first`);
		assert.match(html, new RegExp(`class="source" href="https://github\\.com/[^"]+/blob/main/${f.replace(/[.]/g, '\\.')}"`), `${f}: source link`);
		assert.match(html, new RegExp(`class="edit" href="https://github\\.com/[^"]+/edit/main/${f.replace(/[.]/g, '\\.')}"`), `${f}: edit link`);
		// Scoped to <main>: the footer has h2s ("Product", "Project") on every page, and they are not the doc's headings.
		const main = /<main\b[\s\S]*<\/main>/.exec(html)?.[0];
		assert.ok(main, `${f}: has a <main>`);
		if (/<h[23]\b/.test(main)) assert.match(main, /<nav class="toc" aria-label="On this page">/, `${f}: On this page`);
		else assert.ok(!main.includes('class="toc"'), `${f}: an empty On this page`);
		assert.ok(!/<input\b/.test(html), `${f}: no form controls in a doc`);
		assert.ok(!/<pre(?![^>]*tabindex="0")/.test(html), `${f}: every code block is focusable`);
		for (const m of html.matchAll(/<div class="table-region" role="region" tabindex="0" aria-labelledby="([^"]+)"/g)) {
			assert.ok(html.includes(`<caption id="${m[1]}"`), `${f}: region ${m[1]} has no caption`);
		}
		assert.equal((html.match(/<table\b/g) ?? []).length, (html.match(/<div class="table-region"/g) ?? []).length, `${f}: every table is in a region`);
		assert.equal((html.match(/class="scroll-cue"/g) ?? []).length, (html.match(/<table\b/g) ?? []).length, `${f}: every table has the cue`);
		for (const m of html.matchAll(/<img\b[^>]*>/g)) for (const a of ['width=', 'height=', 'alt=', 'loading="lazy"', 'decoding="async"']) assert.ok(m[0].includes(a), `${f}: <img> lacks ${a}`);
	}
	assert.match(read(pageOf('docs/security.md')), /<div class="table-region"/);
});

// Plan 0009 step 14: /docs/security/ was split into a model page and an evidence page. These are
// the heading ids of docs/security.md as it was on main before the split (frozen: do not edit this
// list to make the test pass). Every old link must still land somewhere useful.
const OLD_SECURITY_ANCHORS = [
	'serverdock--threat-model',
	'what-we-protect',
	'deployed-shape-and-trust-boundaries-as-built-on-phase-1-m3a',
	'attackers',
	'threats-and-mitigations-by-attacker',
	'a1--internet-unauthenticated',
	'a2--on-path-network-attacker',
	'a3--shared-token-holder--compromised-remote-agent',
	'a4--compromised-app-container--malicious-image',
	'a5--local-unprivileged-user-on-the-host',
	'a6--stolen-session-or-api-token-m2',
	'a7--hostile-web-page-in-the-admins-browser',
	'a8--malicious-repo-or-pr-author-m5-m6',
	'a9--prompt-injection-m9-and-later',
	'a10--supply-chain-and-ci',
	'a11--console-operator-recovery-paths',
	'm2-surface-as-built-with-the-tests-that-pin-it',
	'm3a-surface-as-built-with-the-tests-that-pin-it',
	'm3b-surface-as-built-with-the-tests-that-pin-it',
	'm4a-surface-as-built-with-the-tests-that-pin-it',
	'rules-non-negotiable',
	'gaps',
	'accepted-risks-phase-1',
	'lessons-from-competitors-see-research',
	'disclosure',
	'open-items-from-the-phase-0-review',
	'unattended-destructive-actions',
	'm1-close-out-status',
	'm2-close-out-status',
	'm3a-close-out-status',
	'm3b-close-out-status',
	'm4a-close-out-status',
	'debug-access',
];
// The sections that moved to docs/security-evidence.md. The model page keeps a stub heading with
// the old id and a link to the new location.
const MOVED_TO_EVIDENCE = OLD_SECURITY_ANCHORS.filter((id) => /^m\d[ab]?-(surface|close-out)/.test(id));
// The four sections that moved to docs/security-risks.md (same stub rule).
const MOVED_TO_RISKS = ['gaps', 'accepted-risks-phase-1', 'open-items-from-the-phase-0-review', 'lessons-from-competitors-see-research'];
// The list that moved to docs/security-unattended.md (same stub rule).
const MOVED_TO_UNATTENDED = ['unattended-destructive-actions'];

test('every old /docs/security/ anchor resolves: on the model page, or as a stub that links to a real id on the evidence page', () => {
	const model = read(pageOf('docs/security.md'));
	const evidence = read(pageOf('docs/security-evidence.md'));
	const ids = (html) => new Set([...html.matchAll(/<h[1-6] id="([^"]+)"/g)].map((m) => m[1]));
	const modelIds = ids(model);
	const evidenceIds = ids(evidence);
	assert.equal(MOVED_TO_EVIDENCE.length, 9, 'four surface sections and five close-out statuses moved');
	for (const id of OLD_SECURITY_ANCHORS) {
		assert.ok(modelIds.has(id), `the old anchor #${id} is missing from /docs/security/`);
		if (MOVED_TO_RISKS.includes(id)) {
			const risks = read(pageOf('docs/security-risks.md'));
			assert.ok(ids(risks).has(id), `#${id} moved, but the risks page has no such id`);
			assert.ok(model.includes(`href="/docs/security-risks/#${id}"`), `the stub for #${id} does not link to the risks page`);
			continue;
		}
		if (MOVED_TO_UNATTENDED.includes(id)) {
			assert.ok(ids(read(pageOf('docs/security-unattended.md'))).has(id), `#${id} moved, but the unattended page has no such id`);
			assert.ok(model.includes(`href="/docs/security-unattended/#${id}"`), `the stub for #${id} does not link to the unattended page`);
			continue;
		}
		if (!MOVED_TO_EVIDENCE.includes(id)) {
			assert.ok(!evidenceIds.has(id), `#${id} did not move, but the evidence page has it too`);
			continue;
		}
		assert.ok(evidenceIds.has(id), `#${id} moved, but the evidence page has no such id`);
		assert.ok(model.includes(`href="/docs/security-evidence/#${id}"`), `the stub for #${id} does not link to the evidence page`);
	}
	// The stub is short: a heading and a one-line pointer, not a copy of the section.
	const stub = /<h2 id="m2-surface-as-built-with-the-tests-that-pin-it">[\s\S]*?<\/p>/.exec(model)?.[0] ?? '';
	assert.ok(stub.length < 600, 'the stub for the M2 surface is a short pointer');
	// One h1 each, headings in order, and the pages point at each other.
	for (const html of [model, evidence]) assert.equal((html.match(/<h1\b/g) ?? []).length, 1);
	assert.ok(evidence.includes('href="/docs/security/"'), 'the evidence page links to the threat model');
	assert.ok(!/<h[1-6]\b[^>]*>\s*<\/h/.test(evidence), 'no empty heading');
	// The in-page link the moved text carried (to the unattended list) now points at the model page.
	assert.ok(!evidence.includes('href="#unattended-destructive-actions"'));
});

test('links: no relative file link survives, GitHub links carry the hidden text, and there is no target=_blank', () => {
	for (const f of files) {
		const html = read(pageOf(f));
		for (const m of html.matchAll(/<a\b[^>]*\shref="([^"]*)"[^>]*>([\s\S]*?)<\/a>/g)) {
			const href = m[1];
			assert.ok(!/\.md(#|$)/.test(href) || href.startsWith('http'), `${f}: a link still points at a .md file: ${href}`);
			if (href.includes('/blob/main/') || href.includes('/tree/main/')) {
				if (href.includes('/blob/main/' + f) && m[0].includes('class="source"')) continue;
				if (m[0].includes('class="edit"')) continue;
				assert.ok(m[2].includes('<span class="sr-only"> (on GitHub)</span>'), `${f}: GitHub link without the hidden text: ${href}`);
			}
		}
		assert.ok(!/target="_blank"/.test(html), `${f}: target=_blank`);
	}
});

test('the roadmap chart is a served image with a figure, and the doc images exist in dist', () => {
	const html = read(pageOf('docs/roadmap.md'));
	assert.match(html, /<figure class="chart">\s*<img src="\/docs-assets\/diagrams\/roadmap-phases\.svg" alt="[^"]+" width="640" height="1770" loading="lazy" decoding="async">/);
	assert.ok(statSync(join(out, 'docs-assets/diagrams/roadmap-phases.svg')).size > 1000);
	assert.deepEqual(gateNoInlineCode(out), []);
});

test('/roadmap/ carries the status block, #status, the full roadmap and the same milestone order as status.json', () => {
	const html = read(join(out, 'roadmap/index.html'));
	assert.match(html, /<h2 id="status">/);
	const order = [...html.matchAll(/<li><b>(M\d[ab]?)<\/b>/g)].map((m) => m[1]);
	const status = JSON.parse(read(join(root, 'src/data/status.json')));
	assert.deepEqual(order, status.milestones.map((m) => m.id));
	assert.match(html, status.release ? /Release<\/dt><dd>v\d/ : /Release<\/dt><dd data-release="pre">Not published yet\./);
	assert.match(html, /<h2 id="phase-1--mvp-solo-on-one-server">/);
	assert.equal((html.match(/<h1\b/g) ?? []).length, 1);
});

test('Prism: every token class in the built code blocks has a colour rule in components.css', () => {
	const css = read(join(root, 'src/styles/components.css'));
	const defined = new Set([...css.matchAll(/\.token\.([a-z-]+)/g)].map((m) => m[1]));
	for (const f of files) {
		for (const m of read(pageOf(f)).matchAll(/class="token ([a-z -]+)"/g)) {
			assert.ok(m[1].split(' ').some((c) => defined.has(c)), `${f}: token "${m[1]}" has no colour rule`);
		}
	}
	for (const f of files) assert.ok(!/style="/.test(read(pageOf(f))), `${f}: style attribute`);
});

test('/security/ and /contributing/ are the root files, with the threat model one link away', () => {
	const sec = read(join(out, 'security/index.html'));
	assert.match(sec, /<h1[^>]*>Security Policy<\/h1>/);
	assert.match(sec, /href="\/docs\/security\/"/);
	assert.match(sec, /security\/advisories\/new/);
	// The release key ids are published on the site through SECURITY.md (plan 0009, ADR 0017).
	assert.match(sec, /0c1792caeeda08e1/);
	assert.match(sec, /abaefd7f0b492a7c/);
	assert.match(read(join(out, 'contributing/index.html')), /<h1[^>]*>Contributing to ServerDock<\/h1>/);
	assert.ok(!read(join(out, 'sitemap.xml')).includes('/docs/roadmap/'), 'the duplicate of /roadmap/ is not in the sitemap');
	assert.match(read(join(out, 'sitemap.xml')), /<loc>https:\/\/serverdock\.oday-bakkour\.com\/docs\/decisions\/0001-license\/<\/loc>/);
});

test('budgets.json: no page needs an exception (the threat model was split into a risks page), and every page passes', async () => {
	const { measure, validateExceptions } = await import('../scripts/page-weight.mjs');
	const ex = JSON.parse(read(join(root, 'budgets.json'))).exceptions;
	assert.deepEqual(validateExceptions(ex), []);
	// An exception is allowed only for a page over 60 KB, with footprint sign-off (plan 0014
	// section 4). /docs/security/ needed one until the gaps, accepted risks and open items moved
	// to /docs/security-risks/; a new exception needs the same sign-off.
	assert.deepEqual(ex, []);
	assert.deepEqual(measure(out, ex).errs, []);
});

test('review fixes: roadmap duplicate is canonical to /roadmap/, GitHub links show an arrow, lists keep their role, copy', () => {
	assert.match(read(pageOf('docs/roadmap.md')), /<link rel="canonical" href="https:\/\/serverdock\.oday-bakkour\.com\/roadmap\/">/);
	assert.match(read(join(out, 'roadmap/index.html')), /<link rel="canonical" href="https:\/\/serverdock\.oday-bakkour\.com\/roadmap\/">/);
	assert.match(read(pageOf('docs/vision.md')), /<link rel="canonical" href="https:\/\/serverdock\.oday-bakkour\.com\/docs\/vision\/">/);
	const rm = read(pageOf('docs/roadmap.md'));
	assert.match(rm, /\(on GitHub\)<\/span><span class="ext" aria-hidden="true"><\/span><\/a>/);
	assert.match(rm, /<ul role="list">\s*<li><span class="sr-only">(Done|Not done yet): /);
	assert.ok(!/<ul>\s*<li><span class="sr-only">(Done|Not done)/.test(rm), 'a task list without role="list"');
	assert.match(rm, /or pinch to zoom\./);
	assert.match(read(join(out, 'security/index.html')), /The contact details are also in <a href="\/\.well-known\/security\.txt">security\.txt<\/a>\./);
	const road = read(join(out, 'roadmap/index.html'));
	assert.match(road, status.release ? /name="description" content="[^"]*v\d+\.\d+\.\d+ is published/ : /name="description" content="[^"]*no release is published yet, so there is no install script to run/);
	assert.match(road, /<ol class="milestones" role="list">/);
	assert.deepEqual(readdirSync(join(out, 'docs-assets/diagrams')), ['roadmap-phases.svg']);
});
