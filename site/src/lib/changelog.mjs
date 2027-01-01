// The changelog page (plan 0076): CHANGELOG.md as rendered by the docs pipeline, cut into its
// published versions and their sections. Nothing of a published version is dropped: a section or a
// bold label this file does not know is shown as it is.

const VOID = new Set(['area', 'br', 'col', 'hr', 'img', 'input', 'link', 'meta', 'source', 'wbr']);
const TAG = /<!--[\s\S]*?-->|<(\/?)([a-zA-Z][^\s/>]*)(?:"[^"]*"|'[^']*'|[^'">])*>/g;

/** The top-level elements of an HTML fragment, in order. Text between them is kept as its own entry. */
export function blocks(html) {
	const out = [];
	let depth = 0;
	let start = 0;
	let done = 0;
	const push = (from, to) => {
		const s = html.slice(from, to).trim();
		if (s) out.push(s);
	};
	for (const m of html.matchAll(TAG)) {
		const [tag, close, name] = m;
		if (!name) continue;
		const end = m.index + tag.length;
		if (close) {
			if (--depth === 0) { push(start, end); done = end; }
		} else if (!VOID.has(name.toLowerCase()) && !tag.endsWith('/>')) {
			if (depth++ === 0) { push(done, m.index); start = m.index; }
		} else if (depth === 0) {
			push(done, m.index);
			push(m.index, end);
			done = end;
		}
	}
	push(depth > 0 ? start : done, html.length);
	return out;
}

// What Markdown makes. Anything else is a "<version>" or "<time>" written in a sentence: it is
// shown as the words it is, or it would disappear and break the page's structure.
const NOT_MARKUP = /<(?!!--|\/?(?:a|blockquote|br|code|del|div|em|h[1-6]|hr|img|input|li|ol|p|pre|span|strong|sup|table|tbody|td|th|thead|tr|ul)(?![\w-]))/g;

const text = (html) => html.replace(/<[^>]+>/g, '').replace(/&amp;/g, '&').replace(/&quot;/g, '"').replace(/&#39;|&#x27;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>').trim();

/** -1, 0 or 1 for two "x.y.z" versions. */
export function compareVersions(a, b) {
	const [x, y] = [a, b].map((v) => v.split('.').map(Number));
	for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] < y[i] ? -1 : 1;
	return 0;
}

/** Entries of the lists that stand directly in these blocks. */
function countEntries(list) {
	let n = 0;
	for (const b of list) {
		const m = /^<(ul|ol)\b[^>]*>([\s\S]*)<\/\1>$/.exec(b);
		if (m) n += blocks(m[2]).filter((li) => li.startsWith('<li')).length;
	}
	return n;
}

const WARN_OPEN = /^(breaking changes|before you (upgrade|update))$/i;
const WARN = /^upgrade notes$/i;
const QUIET = /^(known limits|release keys)$/i;
const LABEL = /^<p><strong>([^<]+?)[.:]?<\/strong>/;

/** The part before the first "###": runs that each start with a bold label, such as "**Known limits.**". */
function introParts(list) {
	const runs = [{ label: '', blocks: [] }];
	for (const b of list) {
		const m = LABEL.exec(b);
		if (m) runs.push({ label: text(m[1]), blocks: [b] });
		else runs[runs.length - 1].blocks.push(b);
	}
	return runs.filter((r) => r.blocks.length > 0);
}

const slug = (s) => s.toLowerCase().replace(/[^\p{L}\p{N}\s-]/gu, '').trim().replace(/\s+/g, '-');

function version(number, date, body) {
	const firstH3 = body.findIndex((b) => b.startsWith('<h3'));
	const intro = introParts(firstH3 < 0 ? body : body.slice(0, firstH3));
	const highlights = intro.some((r) => /^what you get$/i.test(r.label) && countEntries(r.blocks) > 0);
	const parts = [];
	for (const run of intro) {
		if (QUIET.test(run.label)) {
			// The label becomes the summary, so it is not said twice.
			const [first, ...rest] = run.blocks;
			const head = first.replace(/^<p><strong>[^<]*<\/strong>\s*/, '<p>');
			parts.push({ title: run.label, titleHtml: run.label, blocks: head === '<p></p>' ? rest : [head, ...rest], fold: true, open: false, warn: false });
		} else parts.push({ title: run.label, blocks: run.blocks, fold: false, warn: WARN_OPEN.test(run.label) });
	}
	let opened = highlights;
	for (let i = firstH3; i >= 0 && i < body.length; ) {
		// The plan's number means nothing to a reader of this page.
		const titleHtml = body[i].replace(/^<h3\b[^>]*>|<\/h3>$/g, '').replace(/ \([^()]*\bplans? \d{4}[^()]*\)/, '');
		const title = text(titleHtml);
		let end = body.findIndex((b, j) => j > i && b.startsWith('<h3'));
		if (end < 0) end = body.length;
		const inner = body.slice(i + 1, end);
		const warn = WARN_OPEN.test(title) || WARN.test(title);
		// Without a "What you get" list, the first list of news is the first look.
		const first = !opened && !warn && !QUIET.test(title) && countEntries(inner) > 0;
		if (first) opened = true;
		parts.push({ title, titleHtml, blocks: inner, fold: true, open: first || WARN_OPEN.test(title), warn });
		i = end;
	}
	// Known limits and release keys are for looking up: they come after the news.
	parts.sort((a, b) => Number(QUIET.test(a.title)) - Number(QUIET.test(b.title)));
	const ids = new Map();
	return {
		number,
		date,
		parts: parts.map((p) => {
			const base = `v${number}-${slug(p.title) || 'section'}`;
			const n = ids.get(base) ?? 0;
			ids.set(base, n + 1);
			return { title: p.title, titleHtml: p.titleHtml, fold: p.fold, open: p.open ?? true, warn: p.warn, id: n ? `${base}-${n}` : base, count: p.fold ? countEntries(p.blocks) : 0, html: p.blocks.join('\n') };
		}),
	};
}

/**
 * The published versions in the file's order: "## vX.Y.Z" headings up to `latest`. Release
 * candidates, "Unreleased" and versions that are not out yet are left out.
 */
export function publishedVersions(html, latest) {
	const found = [];
	let current = null;
	for (const b of blocks(html.replace(NOT_MARKUP, '&lt;'))) {
		if (b.startsWith('<h2')) {
			const m = /^v(\d+\.\d+\.\d+)(?:\s+—\s+(\d{4}-\d{2}-\d{2}))?$/.exec(text(b));
			current = null;
			if (m && latest && compareVersions(m[1], latest) <= 0) found.push((current = { number: m[1], date: m[2] ?? null, body: [] }));
		} else current?.body.push(b);
	}
	return found.map((v) => version(v.number, v.date, v.body));
}
