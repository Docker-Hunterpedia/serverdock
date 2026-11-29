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

export const collections = { docs };
