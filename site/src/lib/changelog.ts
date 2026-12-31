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
	/** What breaks: the section, or else the paragraph of the introduction. '' when neither is there. */
	breaking: string;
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
		const from = body.indexOf('### Breaking changes');
		const to = body.findIndex((l, j) => j > from && l.startsWith('### '));
		const note = named.find((p) => p.name === 'Breaking changes')?.md.replace(/^\*\*[^*]+\*\*\s*/, '') ?? '';
		const breaking = from < 0 ? note : body.slice(from + 1, to < 0 ? undefined : to).join('\n').trim();
		out.push({
			version: m[1],
			date: m[3],
			page: '\n'.repeat(at + 1) + body.map((l) => l.replace(/^#(#{2,5} )/, '$1')).join('\n'),
			summary,
			intro: named.filter((p) => p.name !== 'Breaking changes' && p.name !== 'Release keys').map((p) => p.md).join('\n\n'),
			breaking,
			breakingShort: breaking.split(/\n(?=- )/).map(firstSentence).join('\n'),
			breaksNothing: /^(- )?none\b/i.test(breaking),
		});
	});
	return out.sort((a, b) => compare(b.version, a.version));
}

export const loadChangelog = () => readChangelog(readFileSync(CHANGELOG, 'utf8'));
