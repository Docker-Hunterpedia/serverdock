import { getCollection, render } from 'astro:content';
import { readFileSync, realpathSync } from 'node:fs';
import { join } from 'node:path';
import { REPO } from '../config';
import { REPO_ROOT, addScrollCue, taskListRole, docDescription, focusablePre, docTitle, lastChanged, routeFor } from './docs.mjs';

export interface Heading { depth: number; slug: string; text: string; }
export interface LoadedDoc {
	id: string;
	/** The repo path, e.g. "docs/vision.md". */
	repoPath: string;
	route: string;
	title: string;
	description: string;
	/** The doc's own first heading, as HTML (it becomes the page's h1). */
	h1Html: string;
	/** Everything after the first heading, as HTML. */
	bodyHtml: string;
	headings: Heading[];
	changed: string | null;
	sourceUrl: string;
	editUrl: string;
}

const cache = new Map<string, Promise<LoadedDoc>>();

/** Load one published doc from the "docs" collection by id ("docs/vision", "SECURITY"). */
export function loadDoc(id: string): Promise<LoadedDoc> {
	if (!cache.has(id)) cache.set(id, load(id));
	return cache.get(id)!;
}

async function load(id: string): Promise<LoadedDoc> {
	const entry = (await getCollection('docs')).find((d) => d.id === id);
	if (!entry) throw new Error(`"${id}" is not in the docs allowlist (src/docs.config.ts)`);
	const repoPath = `${id}.md`;
	// Symlinks are refused by design: the file and every folder above it must be real.
	if (realpathSync(join(REPO_ROOT, repoPath)) !== join(realpathSync(REPO_ROOT), repoPath)) throw new Error(`${repoPath} (or a folder above it) is a symlink; symlinks are refused`);
	const body = entry.body ?? '';
	const title = docTitle(body);
	if (!title) throw new Error(`${repoPath}: the doc must start with a "# " heading`);
	const html = entry.rendered?.html ?? '';
	const m = /^\s*(<h1\b[^>]*>[\s\S]*?<\/h1>)\s*/.exec(html);
	if (!m) throw new Error(`${repoPath}: the first element must be the "# " heading`);
	const { headings } = await render(entry);
	let bodyHtml = linkPictures(taskListRole(addScrollCue(focusablePre(html.slice(m[0].length)))));
	if (id === 'docs/roadmap') bodyHtml = roadmapChart(bodyHtml, headings as Heading[]);
	return {
		id,
		repoPath,
		route: routeFor(repoPath),
		title,
		description: docDescription(body),
		h1Html: m[1],
		bodyHtml,
		headings: headings as Heading[],
		changed: lastChanged(REPO_ROOT, repoPath),
		sourceUrl: `${REPO}/blob/main/${repoPath}`,
		editUrl: `${REPO}/edit/main/${repoPath}`,
	};
}

/** A screenshot is a link to itself, so that its small text can be read at full size. */
const linkPictures = (html: string) => html.replace(/<img\s[^>]*?src="(\/docs-assets\/[^"]+\.webp)"[^>]*>/g, (img, src) => `<a class="shot-link" href="${src}">${img}<span class="sr-only"> (open full size)</span></a>`);

const CHART = /<p><img src="(\/docs-assets\/diagrams\/roadmap-phases\.svg)" alt="[^"]*" width="(\d+)" height="(\d+)"[^>]*><\/p>/;
const esc = (t: string) => t.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

/**
 * The roadmap's phase chart as a figure: a proper alt text, a caption that says when the chart
 * was drawn (it is a drawing and can lag the checklist), a link to the image file, and a text
 * version linking to the matching headings. Fails the build if the doc no longer has the chart.
 */
function roadmapChart(html: string, headings: Heading[]): string {
	const m = CHART.exec(html);
	if (!m) throw new Error('docs/roadmap.md: the phase chart image (diagrams/roadmap-phases.svg) was not found');
	const svg = readFileSync(join(REPO_ROOT, 'docs', 'diagrams', 'roadmap-phases.svg'), 'utf8');
	const drawn = /updated (\d{4}-\d{2}-\d{2})/.exec(svg)?.[1];
	// The alt text is built from the drawing's own <desc>, so the words in the chart and its alt cannot drift apart.
	const desc = /<desc[^>]*>([^<]*)<\/desc>/.exec(svg)?.[1]?.replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>').trim();
	if (!desc) throw new Error('docs/diagrams/roadmap-phases.svg has no <desc>');
	const alt = `Chart of the ServerDock phases 0 to 5${drawn ? `, drawn on ${drawn}` : ''}. ${desc} Details are in the phase checklists below.`;
	const phases = headings.filter((h) => h.depth === 2 && /^Phase \d/.test(h.text));
	const links = phases.map((h) => `<a href="#${h.slug}">${esc(h.text)}</a>`).join(', ');
	const fig = [
		'<figure class="chart">',
		`<img src="${m[1]}" alt="${esc(alt).replace(/"/g, '&quot;')}" width="${m[2]}" height="${m[3]}" loading="lazy" decoding="async">`,
		`<figcaption>${drawn ? `The chart was drawn on ${drawn}` : 'The chart is a drawing'} and can lag the checklists below, which are the current record. <a href="${m[1]}">Open the chart as an image file</a>, or pinch to zoom.</figcaption>`,
		`<p>Chart as text: ${links}.</p>`,
		'</figure>',
	].join('\n');
	return html.replace(CHART, fig);
}
