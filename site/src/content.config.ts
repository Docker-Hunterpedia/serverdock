import { defineCollection } from 'astro:content';
import { glob, type Loader } from 'astro/loaders';
import { DOC_PATTERNS } from './docs.config.ts';
import { CHANGELOG, loadChangelog } from './lib/changelog';

// The glob loader with a base outside the Astro root (the repo root, "..") and the allowlist
// as its patterns. Ids keep the repo path, minus ".md" ("docs/vision", "SECURITY").
const docs = defineCollection({
	loader: glob({
		base: '..',
		pattern: DOC_PATTERNS,
		generateId: ({ entry }) => entry.replace(/\.md$/, ''),
	}),
});

// CHANGELOG.md, one entry per published version (plan 0076). Every part goes through the same Markdown
// pipeline as the docs, so its relative links become pages of this site.
const changelogLoader: Loader = {
	name: 'changelog',
	async load({ store, renderMarkdown, watcher }) {
		const fill = async () => {
			store.clear();
			const html = async (md: string) => (await renderMarkdown(md, { fileURL: new URL(`file://${CHANGELOG}`) })).html;
			for (const [order, v] of loadChangelog().entries()) {
				const { page, version, date, breaksNothing, breakingPlaces } = v;
				store.set({
					id: `v${version}`,
					data: { order, version, date, breaksNothing, breakingPlaces, summary: await html(v.summary), intro: await html(v.intro), breaking: await html(v.breaking), breakingShort: await html(v.breakingShort), summaryText: v.summary },
					rendered: await renderMarkdown(page, { fileURL: new URL(`file://${CHANGELOG}`) }),
				});
			}
		};
		await fill();
		watcher?.add(CHANGELOG);
		watcher?.on('change', (path) => { if (path === CHANGELOG) void fill(); });
	},
};

export const collections = { docs, changelog: defineCollection({ loader: changelogLoader }) };
