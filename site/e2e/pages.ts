import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

/** Every page in the test build's sitemap, plus the 404 page (served for an unknown path) and /styleguide/. */
export function sitePaths(): string[] {
	const xml = readFileSync(resolve(process.cwd(), 'dist-test/sitemap.xml'), 'utf8');
	const paths = [...xml.matchAll(/<loc>https:\/\/serverdock\.oday-bakkour\.com([^<]*)<\/loc>/g)].map((m) => m[1]);
	return [...new Set([...paths, '/styleguide/', '/this-page-does-not-exist/'])];
}

// The generated doc pages share one template, so most run in a subset of projects (the CI job
// time ceiling, plan 0014 section 7). Hand-written pages and these doc pages run in all projects:
// /docs/ (the index), /docs/security/ (wide tables), /docs/architecture/ and one ADR.
const GENERATED = (p: string) => p.startsWith('/docs/') || p === '/security/' || p === '/contributing/';
const FULL_DOCS = new Set(['/docs/', '/docs/security/', '/docs/architecture/', '/docs/decisions/0001-license/']);
export const SUBSET_PROJECTS = ['desktop', 'phone-320', 'dark', 'light', 'webkit'];
export function runsIn(path: string, project: string): boolean {
	return !GENERATED(path) || FULL_DOCS.has(path) || SUBSET_PROJECTS.includes(project);
}
