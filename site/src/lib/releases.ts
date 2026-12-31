import { getCollection } from 'astro:content';
import { REPO } from '../config';
import { addScrollCue, focusablePre, taskListRole } from './docs.mjs';
import type { Heading } from './load-doc';

/** One published version, rendered. The HTML comes from CHANGELOG.md through the docs pipeline. */
export interface ReleaseNotes {
	id: string;
	href: string;
	github: string;
	date: string;
	day: string;
	breaksNothing: boolean;
	summary: string;
	summaryText: string;
	intro: string;
	breaking: string;
	/** The first sentence of each breaking change, and whether that leaves something out. */
	breakingShort: string;
	bodyHtml: string;
	/** Where the breaking changes stand on the version's own page. */
	breakingHref: string;
	/** Its headings. `label` leaves plan numbers out, unless two would then read the same. */
	sections: (Heading & { label: string })[];
}

/** The published versions, newest first. */
export async function getReleases(): Promise<ReleaseNotes[]> {
	const all = (await getCollection('changelog')).sort((a, b) => a.data.order - b.data.order);
	return all.map(({ id, data, rendered }) => {
		const headings = (rendered?.metadata?.headings ?? []) as Heading[];
		const href = `/changelog/${id}/`;
		return {
			id,
			href,
			github: `${REPO}/releases/tag/${id}`,
			date: data.date,
			day: new Date(`${data.date}T00:00:00Z`).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' }),
			breaksNothing: data.breaksNothing,
			summary: data.summary,
			summaryText: data.summaryText,
			intro: data.intro,
			breaking: data.breaking,
			breakingShort: data.breakingShort,
			bodyHtml: taskListRole(addScrollCue(focusablePre(rendered?.html ?? ''))),
			breakingHref: headings.some((h) => h.slug === 'breaking-changes') ? `${href}#breaking-changes` : href,
			sections: labelled(headings.filter((h) => h.depth === 2)),
		};
	});
}

/** "Terminal (plan 0047)" as "Terminal", for the lists of what is in a version. */
function labelled(headings: Heading[]) {
	const short = headings.map((h) => h.text.replace(/\s*\([^()]*\bplan \d{4}[^()]*\)/, ''));
	return headings.map((h, i) => ({ ...h, label: short.filter((s) => s === short[i]).length > 1 ? h.text : short[i] }));
}
