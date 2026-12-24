import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

/** Every page in the test build's sitemap, plus the 404 page (served for an unknown path), /styleguide/ and /docs/roadmap/ (a duplicate of /roadmap/, so not in the sitemap, but still tested). */
export function sitePaths(): string[] {
	const xml = readFileSync(resolve(process.cwd(), 'dist-test/sitemap.xml'), 'utf8');
	const paths = [...xml.matchAll(/<loc>https:\/\/serverdock\.oday-bakkour\.com([^<]*)<\/loc>/g)].map((m) => m[1]);
	return [...new Set([...paths, '/styleguide/', '/docs/roadmap/', '/this-page-does-not-exist/'])];
}

// The generated doc pages share one template, so most run in a subset of projects (the CI job
// time ceiling, plan 0014 section 7). Hand-written pages and these doc pages run in all projects:
// /docs/ (the index), /docs/security/, /docs/security-evidence/, /docs/security-risks/ (wide tables), /docs/security-unattended/ (long lines), /docs/architecture/ and one ADR.
const GENERATED = (p: string) => p.startsWith('/docs/') || p === '/security/' || p === '/contributing/';
const FULL_DOCS = new Set(['/docs/', '/docs/security/', '/docs/security-evidence/', '/docs/security-risks/', '/docs/security-unattended/', '/docs/architecture/', '/docs/decisions/0001-license/']);
export const SUBSET_PROJECTS = ['desktop', 'phone-320', 'zoom-400', 'webkit'];
export function runsIn(path: string, project: string): boolean {
	return !GENERATED(path) || FULL_DOCS.has(path) || SUBSET_PROJECTS.includes(project);
}
