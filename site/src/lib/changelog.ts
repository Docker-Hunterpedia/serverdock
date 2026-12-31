// Reads CHANGELOG.md, the only source of the changelog pages and the feed (plan 0076).
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { RELEASE } from './status';
import { REPO_ROOT } from './docs.mjs';

export const CHANGELOG = join(REPO_ROOT, 'CHANGELOG.md');

export interface Version {
	/** Without the "v": "0.2.1". */
	version: string;
	date: string;
	/** The section as a page of its own: its "###" headings are "##". Starts with as many empty lines as stand above it in the file, so that an error names the right line. */
	page: string;
	/** The first paragraph, '' when the version has none. */
	summary: string;
	/** The other paragraphs above the first heading, without the breaking changes and the release keys. */
	intro: string;
	/** What breaks, from every place of the version that says so. '' when none does. */
	breaking: string;
	/** Whether more than one place says what breaks, so that no single anchor shows it all. */
	breakingPlaces: number;
	/** The first sentence of each breaking change. */
	breakingShort: string;
	/** True when the changelog says itself that nothing breaks. */
	breaksNothing: boolean;
}

/** Negative when a is older than b. Both are "1.2.3". */
function compare(a: string, b: string): number {
	const [x, y] = [a, b].map((v) => v.split('.').map(Number));
	return x[0] - y[0] || x[1] - y[1] || x[2] - y[2];
}

/** The first sentence of a Markdown text, never cut inside bold text, code or brackets. */
export function firstSentence(md: string): string {
	for (const m of md.matchAll(/[.!?](?:\*\*)?(?=\s)/g)) {
		const s = md.slice(0, m.index + m[0].length);
		const n = (c: string) => s.split(c).length - 1;
		if (n('**') % 2 === 0 && n('`') % 2 === 0 && n('(') === n(')') && n('[') === n(']')) return s;
	}
	return md;
}

/** Shows "<version>" as it is written. Outside code, Markdown would take it for an HTML tag and the word would be lost. */
export function escapeTags(lines: string[]): string[] {
	let fence = false;
	return lines.map((l) => {
		if (/^\s*(```|~~~)/.test(l)) fence = !fence;
		return fence ? l : l.split(/(`+[^`]*`+)/).map((t, i) => (i % 2 ? t : t.replace(/<(?=[a-z/!])(?!https?:)/gi, '\\<'))).join('');
	});
}

/**
 * Everything a version says about breaking changes, in the order of the file: each "Breaking changes" section, each
 * paragraph that starts with "**Breaking changes.**" and each list item that starts with "**Breaking changes:**".
 * An introduction that says "None" speaks for the whole version, but for a section with something in it.
 */
export function breakingChanges(body: string[]): { breaking: string; breaksNothing: boolean; breakingPlaces: number } {
	const parts: { kind: 'section' | 'paragraph' | 'item'; lines: string[] }[] = [];
	let open: (typeof parts)[number] | null = null;
	body.forEach((l, i) => {
		const start = i === 0 || body[i - 1].trim() === '';
		const item = /^- \*\*Breaking changes[:.]\*\*\s*(.*)$/i.exec(l);
		const paragraph = start ? /^\*\*Breaking changes[:.]\*\*\s*(.*)$/i.exec(l) : null;
		if (/^###\s/.test(l)) {
			open = /^### Breaking changes?\b/i.test(l) ? { kind: 'section', lines: [] } : null;
			if (open) parts.push(open);
		} else if (open?.kind === 'section') open.lines.push(l);
		else if (item || paragraph) {
			open = { kind: item ? 'item' : 'paragraph', lines: [item ? `- ${item[1]}` : paragraph![1]] };
			parts.push(open);
		} else if (open?.kind === 'item' ? /^\S/.test(l) : start && /^\*\*[^*]+\.\*\*/.test(l)) open = null;
		else open?.lines.push(l);
	});
	const all = parts.map((p) => ({ kind: p.kind, md: p.lines.join('\n').trim() })).filter((p) => p.md !== '');
	const none = (md: string) => /^(- )?none\b/i.test(md);
	const saysNone = all.some((p) => p.kind === 'paragraph' && none(p.md));
	const real = all.filter((p) => !none(p.md) && !(saysNone && p.kind === 'item'));
	const shown = real.length > 0 ? real : all.filter((p) => none(p.md)).slice(0, 1);
	return { breaking: shown.map((p) => p.md).join('\n\n'), breaksNothing: real.length === 0 && shown.length > 0, breakingPlaces: shown.length };
}

/** The published versions, newest first. "Unreleased", release candidates and anything newer than status.json's release are left out. */
export function readChangelog(text: string, latest: string | undefined = RELEASE?.version): Version[] {
	const lines = escapeTags(text.split('\n'));
	const heads = lines.flatMap((l, i) => (l.startsWith('## ') ? [i] : []));
	const out: Version[] = [];
	heads.forEach((at, i) => {
		if (lines[at] === '## Unreleased') return;
		const m = /^## v(\d+\.\d+\.\d+)(-[\w.]+)? — (\d{4}-\d{2}-\d{2})$/.exec(lines[at]);
		if (!m) throw new Error(`CHANGELOG.md:${at + 1}: a version's heading must look like "## v1.2.3 — 2026-01-31"`);
		if (m[2] || !latest || compare(m[1], latest) > 0) return;
		const body = lines.slice(at + 1, heads[i + 1]);
		const cut = body.findIndex((l) => l.startsWith('### '));
		const paragraphs = body.slice(0, cut < 0 ? undefined : cut).join('\n').split(/\n\s*\n/).map((p) => p.trim()).filter(Boolean);
		// A paragraph may start with its name in bold ("**Known limits.** ..."); one without a name belongs to the one above.
		const named: { name: string; md: string }[] = [];
		for (const md of paragraphs) {
			const name = /^\*\*([^*]+)\.\*\*/.exec(md)?.[1];
			if (name || named.length === 0) named.push({ name: name ?? '', md });
			else named[named.length - 1].md += `\n\n${md}`;
		}
		const summary = named[0]?.name === '' ? named.shift()!.md : '';
		const { breaking, breaksNothing, breakingPlaces } = breakingChanges(body);
		out.push({
			version: m[1],
			date: m[3],
			page: '\n'.repeat(at + 1) + body.map((l) => l.replace(/^#(#{2,5} )/, '$1')).join('\n'),
			summary,
			intro: named.filter((p) => p.name !== 'Breaking changes' && p.name !== 'Release keys').map((p) => p.md).join('\n\n'),
			breaking,
			breakingShort: breaking.split(/(\n(?=- )|\n\s*\n(?=\S))/).map((t, i) => (i % 2 ? t : firstSentence(t))).join(''),
			breaksNothing,
			breakingPlaces,
		});
	});
	return out.sort((a, b) => compare(b.version, a.version));
}

export const loadChangelog = () => readChangelog(readFileSync(CHANGELOG, 'utf8'));
