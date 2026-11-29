import { test, before, after } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { GITHUB_ARROW, GITHUB_HINT, LinkError, imageSize, resolveTarget, rewriteLinksPlugin } from '../src/lib/rewrite-links.mjs';

// A small repo on disk:
//   <tmp>/outside.txt                     (outside the repo)
//   <tmp>/repo/README.md, LICENSE
//   <tmp>/repo/docs/vision.md             (published)   docs/plans/p.md, docs/decisions/ (not published)
//   <tmp>/repo/docs/img/a.svg, b.png      (images)
//   <tmp>/repo/docs/via-link.md           symlink -> vision.md          (in-repo symlink)
//   <tmp>/repo/docs/escape.md             symlink -> ../../outside.txt  (symlink out of the repo)
let tmp, repoRoot, docFile;
const REPO = 'https://github.com/example/repo';
const PNG = Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13]), Buffer.from('IHDR'), Buffer.from([0, 0, 1, 0x2c, 0, 0, 0, 0x64]), Buffer.alloc(10)]);

before(() => {
	tmp = realpathSync(mkdtempSync(join(tmpdir(), 'site-links-')));
	repoRoot = join(tmp, 'repo');
	for (const d of ['docs/plans', 'docs/decisions', 'docs/img']) mkdirSync(join(repoRoot, d), { recursive: true });
	writeFileSync(join(tmp, 'outside.txt'), 'secret');
	writeFileSync(join(repoRoot, 'README.md'), '# r');
	writeFileSync(join(repoRoot, 'LICENSE'), 'l');
	writeFileSync(join(repoRoot, 'docs/vision.md'), '# Vision\n');
	writeFileSync(join(repoRoot, 'docs/plans/p.md'), '# p');
	writeFileSync(join(repoRoot, 'docs/img/a.svg'), '<svg xmlns="http://www.w3.org/2000/svg" viewBox="-30 -30 640 480" width="640" height="480"></svg>');
	writeFileSync(join(repoRoot, 'docs/img/viewbox.svg'), '<svg viewBox="0 0 100 50"></svg>');
	writeFileSync(join(repoRoot, 'docs/img/b.png'), PNG);
	writeFileSync(join(repoRoot, 'docs/img/c.txt'), 'not an image');
	symlinkSync('vision.md', join(repoRoot, 'docs/via-link.md'));
	symlinkSync('../../outside.txt', join(repoRoot, 'docs/escape.md'));
	docFile = join(repoRoot, 'docs/vision.md');
});
after(() => rmSync(tmp, { recursive: true, force: true }));

const published = () => new Map([['docs/vision.md', '/docs/vision/'], ['README.md', '/readme/']]);
const link = (href, extra = {}) => resolveTarget(href, 'docs/vision.md:3', { docFile, repoRoot, published: published(), repo: REPO, ...extra });
const fails = (href, re, extra = {}) =>
	assert.throws(() => link(href, extra), (e) => e instanceof LinkError && /^docs\/vision\.md:3: /.test(e.message) && re.test(e.message), href);

test('rule 2: a published doc becomes its site route', () => {
	assert.deepEqual(link('vision.md'), { href: '/docs/vision/', github: false });
	assert.deepEqual(link('../README.md'), { href: '/readme/', github: false });
});

test('rule 2: the #anchor is kept', () => {
	assert.deepEqual(link('vision.md#why-it-matters'), { href: '/docs/vision/#why-it-matters', github: false });
	assert.equal(link('../README.md#top').href, '/readme/#top');
});

test('a fragment-only link is left alone', () => {
	assert.deepEqual(link('#section'), { href: '#section', same: true });
});

test('rule 3: an unpublished doc goes to GitHub blob/main, flagged for the hidden "(on GitHub)" text', () => {
	assert.deepEqual(link('plans/p.md'), { href: `${REPO}/blob/main/docs/plans/p.md`, github: true });
	assert.deepEqual(link('../LICENSE'), { href: `${REPO}/blob/main/LICENSE`, github: true });
	assert.equal(link('plans/p.md#step-1').href, `${REPO}/blob/main/docs/plans/p.md#step-1`);
	assert.match(GITHUB_HINT, /class="sr-only"> \(on GitHub\)</);
	assert.match(GITHUB_ARROW, /class="ext" aria-hidden="true"/);
});

test('rule 3: a folder goes to GitHub tree/main', () => {
	assert.deepEqual(link('decisions/'), { href: `${REPO}/tree/main/docs/decisions`, github: true });
	assert.deepEqual(link('plans'), { href: `${REPO}/tree/main/docs/plans`, github: true });
});

test('rule 5: a missing file fails with the file and line', () => {
	fails('nope.md', /"nope\.md" does not exist/);
	fails('plans/gone.md#x', /does not exist/);
});

test('rule 1: a path outside the repo fails, lexically', () => {
	fails('../../outside.txt', /leaves the repository/);
	fails('../../../etc/passwd', /leaves the repository/);
});

test('rule 1: a symlink that leads out of the repo fails (realpath)', () => {
	fails('escape.md', /resolves outside the repository/);
});

test('rule 1: a symlink inside the repo resolves to its real target', () => {
	assert.deepEqual(link('via-link.md#a'), { href: '/docs/vision/#a', github: false });
});

test('an absolute path is refused, an absolute URL is left alone (rule 6)', () => {
	fails('/etc/passwd', /absolute path/);
	for (const u of ['https://example.com/x#y', 'http://example.com', 'mailto:a@example.com']) assert.deepEqual(link(u), { href: u, same: true });
});

test('only http, https and mailto may be absolute; any other scheme and protocol-relative URLs fail at the line', () => {
	for (const u of ['javascript:alert(1)', 'JavaScript:alert(1)', 'data:text/html,x', 'ftp://example.com/a', 'file:///etc/passwd', 'vbscript:x']) fails(u, /only http, https and mailto/);
	fails('//cdn.example.com/x', /protocol-relative/);
	assert.ok(link('HTTPS://example.com').same);
});

test('percent-escapes are decoded before the file is looked up; bad ones and NUL fail', () => {
	assert.equal(link('vision%2Emd').href, '/docs/vision/');
	fails('vision%ZZ.md', /bad percent-escape/);
	fails('vision.md%00', /NUL/);
});

test('an empty target fails', () => fails('  ', /empty/));

test('rule 4: an image under docs/ is served from /docs-assets/ with its size', () => {
	assert.deepEqual(link('img/a.svg', { image: true }), { src: '/docs-assets/img/a.svg', width: 640, height: 480 });
	assert.deepEqual(link('img/b.png', { image: true }), { src: '/docs-assets/img/b.png', width: 300, height: 100 });
	assert.deepEqual(imageSize(join(repoRoot, 'docs/img/viewbox.svg')), [100, 50]);
});

test('rule 4: images that cannot be served fail', () => {
	fails('../README.md', /outside docs\//, { image: true });
	fails('img/c.txt', /cannot read its size/, { image: true });
	fails('img/', /is a folder/, { image: true });
	fails('img/missing.svg', /does not exist/, { image: true });
	fails('https://example.com/a.png', /remote image/, { image: true });
	fails('escape.md', /outside the repository/, { image: true });
});

test('the Markdown plugin rewrites a link, appends the hidden text only for GitHub links, and reports the line', () => {
	const calls = [];
	const ctx = {
		fileURL: pathToFileURL(docFile),
		setField: (n, k, v) => calls.push(['set', k, v]),
		appendChild: (n, c) => calls.push(['append', c.value]),
	};
	const v = rewriteLinksPlugin({ repoRoot, published: published(), repo: REPO })();
	v.link({ url: 'vision.md#a', position: { start: { line: 5 } } }, ctx);
	v.link({ url: 'plans/p.md', position: { start: { line: 6 } } }, ctx);
	v.link({ url: 'https://example.com', position: { start: { line: 7 } } }, ctx);
	assert.deepEqual(calls, [
		['set', 'url', '/docs/vision/#a'],
		['set', 'url', `${REPO}/blob/main/docs/plans/p.md`],
		['append', GITHUB_HINT],
		['append', GITHUB_ARROW],
	]);
	assert.throws(() => v.link({ url: 'gone.md', position: { start: { line: 9 } } }, ctx), /^LinkError: docs\/vision\.md:9: "gone\.md" does not exist/);
	assert.throws(() => v.definition({ position: { start: { line: 1 } } }, ctx), /reference-style/);
	assert.equal(v.options.position, true);
});

test('the Markdown plugin gives an image its size, lazy loading and async decoding', () => {
	const calls = [];
	const ctx = { fileURL: pathToFileURL(docFile), setField: (n, k, v) => calls.push([k, v]) };
	rewriteLinksPlugin({ repoRoot, published: published(), repo: REPO })().image({ url: 'img/a.svg', position: { start: { line: 2 } } }, ctx);
	assert.deepEqual(calls, [['url', '/docs-assets/img/a.svg'], ['data', { hProperties: { width: 640, height: 480, loading: 'lazy', decoding: 'async' } }]]);
});
