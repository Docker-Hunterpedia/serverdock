import { test } from 'node:test';
import assert from 'node:assert/strict';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { WIREFRAME_BADGE, WIREFRAME_SOURCES, blobHash, gateScreenFiles, gateWireframes, phaseRefProblem, runGates, wireframeCap } from '../scripts/gates.mjs';

const chunk = (id, n) => Buffer.concat([Buffer.from(id, 'latin1'), Buffer.from(new Uint32Array([n]).buffer), Buffer.alloc(n + (n % 2))]);
const riff = (...chunks) => {
	const body = Buffer.concat([Buffer.from('WEBP', 'latin1'), ...chunks]);
	return Buffer.concat([Buffer.from('RIFF', 'latin1'), Buffer.from(new Uint32Array([body.length]).buffer), body]);
};
/** A tiny WebP whose VP8L header declares w x h. */
const webpOf = (w, h) => {
	const data = Buffer.alloc(6);
	data[0] = 0x2f;
	data.writeUInt32LE((w - 1) | ((h - 1) << 14), 1);
	return riff(Buffer.concat([Buffer.from('VP8L', 'latin1'), Buffer.from(new Uint32Array([5]).buffer), data]));
};
const LEN = webpOf(1, 1).length;
const PNG = { 'docs/wireframes/Main.png': 'main', 'docs/wireframes/DeployFailed.png': 'failed', 'docs/wireframes/Servers.png': 'servers' };
const ROADMAP = '# Roadmap\n\n## Phase 0 — Foundations\n\n## Phase 1 — MVP\n\nPhase 2 is mentioned in body text.\n\n## Phase 2 — Multi\n\n## Phase 3 — AI\n';
const STATUS = { milestones: [{ id: 'M1', state: 'done' }, { id: 'M5', state: 'next' }] };
const DATA = {
	overview: { title: 'Overview', text: 'Every server on one screen.', alt: 'Design preview of the overview page, with placeholder data.', phase_label: 'Not built yet · Phase 1 to 2', phase_refs: ['Phase 1', 'Phase 2'] },
	'deploy-failed': { title: 'A failed deploy', text: 'The log and the cause.', alt: 'Design preview of a failed deploy, with placeholder data.', phase_label: 'Not built yet · Phase 1 (M5)', phase_refs: ['M5', 'Phase 3'] },
	servers: { title: 'Add servers', text: 'A small agent dials out.', alt: 'Design preview of the servers page, with placeholder data.', phase_label: 'Not built yet · Phase 2', phase_refs: ['Phase 2'] },
};
const WIDTHS = { overview: [720, 1440], 'deploy-failed': [540, 1080], servers: [540, 1080] };

/** A repo root with the three sources, roadmap, status, wireframes.json and public/wireframes. `over` tweaks pieces. */
function build(over = {}) {
	const root = mkdtempSync(join(tmpdir(), 'wf-gate-'));
	const put = (p, c) => {
		mkdirSync(dirname(join(root, p)), { recursive: true });
		writeFileSync(join(root, p), c);
	};
	for (const [p, c] of Object.entries(PNG)) put(p, c);
	put('docs/roadmap.md', over.roadmap ?? ROADMAP);
	put('site/src/data/status.json', JSON.stringify(over.status ?? STATUS));
	put('site/src/data/wireframes.json', JSON.stringify(over.data ?? DATA));
	const entries = Object.entries(WIREFRAME_SOURCES).map(([id, source]) => ({
		id, source, source_blob: blobHash(Buffer.from(PNG[source])),
		files: WIDTHS[id].map((w) => ({ name: `${id}-${w}.webp`, width: w, height: w / 2, bytes: LEN })),
	}));
	const manifest = over.manifest ? over.manifest(entries) : { entries };
	for (const e of manifest.entries ?? []) for (const f of e.files ?? []) if (f?.name) put(`site/public/wireframes/${f.name}`, over.webp?.[f.name] ?? webpOf(f.width, f.height));
	for (const [p, c] of Object.entries(over.files ?? {})) put(p, c);
	put('site/public/wireframes/manifest.json', JSON.stringify(manifest));
	return { root, site: join(root, 'site') };
}
const errsOf = (over, dist) => {
	const { root, site } = build(over);
	try { return gateWireframes(site, dist); } finally { rmSync(root, { recursive: true, force: true }); }
};
const fails = (over, re) => {
	const errs = errsOf(over);
	assert.ok(errs.length > 0, `expected a failure matching ${re}`);
	assert.match(errs.join('\n'), re);
};

test('gate 13: a good set passes, and a missing manifest fails', () => {
	assert.deepEqual(errsOf({}), []);
	const { root, site } = build();
	try {
		rmSync(join(site, 'public', 'wireframes', 'manifest.json'));
		assert.match(gateWireframes(site).join(), /manifest\.json is missing/);
	} finally { rmSync(root, { recursive: true, force: true }); }
});

test('gate 13: a stale source hash, an unknown manifest key, a source outside the allowlist', () => {
	fails({ manifest: (e) => ({ entries: e.map((x, i) => (i === 0 ? { ...x, source_blob: 'a'.repeat(40) } : x)) }) }, /wireframes are stale: run npm run wireframes/);
	fails({ manifest: (e) => ({ entries: e, extra: 1 }) }, /only key must be entries/);
	fails({ manifest: (e) => ({ entries: e.map((x, i) => (i === 0 ? { ...x, extra: 1 } : x)) }) }, /keys other than/);
	fails({ manifest: (e) => ({ entries: e.map((x, i) => (i === 0 ? { ...x, source: 'docs/wireframes/Settings.png' } : x)) }) }, /not in the allowlist/);
});

test('gate 13: a stray file, a missing file, a wrong size and the caps', () => {
	fails({ files: { 'site/public/wireframes/stray.webp': 'x' } }, /stray\.webp is not listed/);
	fails({ webp: { 'overview-720.webp': webpOf(700, 350) } }, /the file is 700x350/);
	fails({ webp: { 'overview-1440.webp': Buffer.concat([webpOf(1440, 720), Buffer.alloc(55001)]) } }, /bytes, over the/);
	fails({ manifest: (e) => ({ entries: e.map((x, i) => (i === 0 ? { ...x, files: [...x.files, { name: 'overview-999.webp', width: 999, height: 5, bytes: LEN }] } : x)) }) }, /width 999 is not one of/);
	fails({ manifest: (e) => ({ entries: e.map((x, i) => (i === 0 ? { ...x, files: [{ ...x.files[0], name: 'other-720.webp' }] } : x)) }) }, /does not match overview/);
	assert.equal(wireframeCap('servers', 1080), 48000);
	assert.equal(wireframeCap('deploy-failed', 1080), 40000);
	assert.equal(wireframeCap('overview', 1440), 55000);
});

test('gate 13: an EXIF chunk and a non-WebP file fail', () => {
	fails({ webp: { 'servers-540.webp': riff(chunk('VP8L', 6), chunk('EXIF', 4)) } }, /EXIF/);
	fails({ webp: { 'servers-540.webp': Buffer.from('not a webp at all, no') } }, /servers-540\.webp: not a RIFF/);
});

test('gate 13: wireframes.json ids, keys and alt rules', () => {
	fails({ data: { overview: DATA.overview } }, /no entry for manifest id servers/);
	fails({ data: { ...DATA, extra: DATA.servers } }, /extra, which is not in the manifest/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, extra: 1 } } }, /must have exactly/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, alt: 'The servers page, with placeholder data.' } } }, /alt must start with "Design preview of"/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, alt: 'Design preview of the servers page.' } } }, /placeholder data/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, alt: DATA.overview.alt } } }, /same as another figure/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, alt: 'Design preview of a screenshot, with placeholder data.' } } }, /screenshot/);
});

test('gate 13: phase label and references', () => {
	fails({ data: { ...DATA, servers: { ...DATA.servers, phase_label: 'Phase 2' } } }, /must start with "Not built yet · "/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, phase_refs: ['M1'] } } }, /already done/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, phase_refs: ['M99'] } } }, /not a milestone in status\.json/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, phase_refs: ['Phase 9'] } } }, /does not start a "## Phase N" heading/);
	fails({ data: { ...DATA, servers: { ...DATA.servers, phase_refs: ['soon'] } } }, /neither a milestone id nor/);
	// "Phase 1" is matched only by a "Phase 10" heading, or only by body text
	fails({ roadmap: '## Phase 10 — x\n## Phase 2 — y\n## Phase 3 — z\n' }, /"Phase 1" does not start/);
	fails({ roadmap: '## Phase 0 — x\nPhase 1 is in body text only.\n## Phase 2 — y\n## Phase 3 — z\n' }, /"Phase 1" does not start/);
	assert.equal(phaseRefProblem('Phase 1', [], '## Phase 1 — a\n'), null);
	assert.equal(phaseRefProblem('Phase 1', [], '## Phase 10 — a\n') !== null, true);
});

test('gate 13: banned words and ticks in any field', () => {
	for (const [k, v, re] of [['text', 'Works with one click.', /says "Works"/], ['text', 'Ready today.', /says "today"/], ['text', 'Available soon.', /says "Available"/], ['title', 'Now with servers', /says "Now"/], ['text', 'All done ✓', /tick/], ['phase_label', 'Not built yet · ✔ Phase 2', /tick/]]) {
		fails({ data: { ...DATA, servers: { ...DATA.servers, [k]: v } } }, re);
	}
	// whole words only: "knowledge" and "nowhere" are fine
	assert.deepEqual(errsOf({ data: { ...DATA, servers: { ...DATA.servers, text: 'Knowledge, nowhere, networks.' } } }), []);
});

// ---- the built pages ----
const BADGE = `<p class="badge">${WIREFRAME_BADGE}</p>`;
const fig = (id = 'overview', w = 720, { alt = DATA[id].alt, cap = `<strong>${DATA[id].title}</strong> ${DATA[id].text} <span>${DATA[id].phase_label}</span>`, lazy = true, cls = 'wireframe', src } = {}) =>
	`<figure class="${cls}"><img src="${src ?? `/wireframes/${id}-${w}.webp`}" width="${w}" height="500" alt="${alt}" decoding="async"${lazy ? ' loading="lazy"' : ''}><figcaption>${cap}</figcaption></figure>`;
const section = (inner, badge = BADGE) => `<section>${badge}<h2>Where it's going.</h2>${inner}</section>`;
const distCheck = (pages) => {
	const { root, site } = build();
	const dist = mkdtempSync(join(tmpdir(), 'wf-dist-'));
	try {
		for (const [n, html] of Object.entries(pages)) {
			mkdirSync(dirname(join(dist, n)), { recursive: true });
			writeFileSync(join(dist, n), `<!doctype html><html><body>${html}</body></html>`);
		}
		return gateWireframes(site, dist);
	} finally { rmSync(root, { recursive: true, force: true }); rmSync(dist, { recursive: true, force: true }); }
};
const distFails = (pages, re) => {
	const errs = distCheck(pages);
	assert.ok(errs.length > 0, `expected a failure matching ${re}`);
	assert.match(errs.join('\n'), re);
};

test('gate 13: built pages, good and bad', () => {
	const good = section(fig('overview', 720) + fig('servers', 540));
	assert.deepEqual(distCheck({ 'index.html': good }), []);
	assert.deepEqual(distCheck({ 'index.html': good, 'about/index.html': '<p>no wireframes</p>' }), []);
	distFails({ 'index.html': good, 'styleguide/index.html': good }, /styleguide\/index\.html: wireframes belong on Home only/);
	distFails({ 'index.html': section(fig('overview', 720, { cap: 'Overview. Planned.' })) }, /must say "Not built yet"/);
	distFails({ 'index.html': section(fig('overview', 720, { cap: 'Not built yet. Overview.' })) }, /lacks its phase label/);
	distFails({ 'index.html': section(fig('overview', 720, { cap: `Not built yet · Phase 1 to 2 · ${DATA.overview.phase_label} works` })) }, /says "works"/);
	distFails({ 'index.html': section(fig('overview', 720, { cap: `${DATA.overview.phase_label} ✓` })) }, /a tick/);
	distFails({ 'index.html': section(fig('overview', 720, { cap: `${DATA.overview.phase_label} Demo data: seeded.` })) }, /Demo data/);
	distFails({ 'index.html': section(fig('overview', 720, { alt: 'Not built yet. The overview page.' })) }, /alt must start with "Design preview of"/);
	distFails({ 'index.html': section(fig('overview', 720, { lazy: false })) }, /loading="lazy"/);
	distFails({ 'index.html': section(fig('overview', 720, { cls: 'screen' })) }, /outside figure\.wireframe/);
	distFails({ 'index.html': section('<img src="/wireframes/overview-720.webp" width="1" height="1" alt="Design preview of x">') }, /outside figure\.wireframe/);
	distFails({ 'index.html': good, 'features/index.html': good }, /features\/index\.html: wireframes belong on Home only/);
	distFails({ 'index.html': section(fig('overview', 720, { src: '/screens/services-dark-800.webp' })) }, /holds no wireframe image|holds a screenshot/);
	distFails({ 'index.html': section(fig('overview', 720).replace('</figure>', '<img src="/screens/a-dark-800.webp" alt="a"></figure>')) }, /holds a screenshot/);
	distFails({ 'index.html': `<section><h2>x</h2>${fig('overview', 720)}</section>` }, /must follow the badge/);
	distFails({ 'index.html': `<section>${BADGE}</section><section><h2>x</h2>${fig('overview', 720)}</section>` }, /must follow the badge/);
});

test('gate 5 extension: dist/wireframes holds only valid WebP files and manifest.json', () => {
	const d = mkdtempSync(join(tmpdir(), 'wf-files-'));
	try {
		mkdirSync(join(d, 'wireframes'));
		writeFileSync(join(d, 'wireframes', 'a-720.webp'), webpOf(720, 500));
		writeFileSync(join(d, 'wireframes', 'manifest.json'), '{}');
		assert.deepEqual(gateScreenFiles(d), []);
		writeFileSync(join(d, 'wireframes', 'b-720.webp'), riff(chunk('VP8L', 6), chunk('ICCP', 4)));
		assert.match(gateScreenFiles(d).join(), /wireframes\/b-720\.webp: chunk "ICCP"/);
		rmSync(join(d, 'wireframes', 'b-720.webp'));
		writeFileSync(join(d, 'wireframes', 'x.png'), 'x');
		assert.match(gateScreenFiles(d).join(), /only \.webp files and manifest\.json belong in wireframes\//);
	} finally { rmSync(d, { recursive: true, force: true }); }
});

test('the committed wireframes pass gate 13 against the real sources, and runGates includes it', () => {
	const site = fileURLToPath(new URL('..', import.meta.url));
	assert.deepEqual(gateWireframes(site), []);
	const d = mkdtempSync(join(tmpdir(), 'wf-rg-'));
	try {
		assert.ok(runGates(d, { siteDir: site }).some((g) => g.name.startsWith('13')));
	} finally { rmSync(d, { recursive: true, force: true }); }
});
