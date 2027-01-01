import { defineCollection } from 'astro:content';
import { glob } from 'astro/loaders';
import { DOC_PATTERNS } from './docs.config.ts';

// The glob loader with a base outside the Astro root (the repo root, "..") and the allowlist
// as its patterns. Ids keep the repo path, minus ".md" ("docs/vision", "SECURITY").
const docs = defineCollection({
	loader: glob({
		base: '..',
		pattern: DOC_PATTERNS,
		generateId: ({ entry }) => entry.replace(/\.md$/, ''),
	}),
});

// CHANGELOG.md is not a doc (it has a page of its own, /changelog/), but goes through the same pipeline.
const changelog = defineCollection({
	loader: glob({ base: '..', pattern: 'CHANGELOG.md', generateId: () => 'changelog' }),
});

export const collections = { docs, changelog };
