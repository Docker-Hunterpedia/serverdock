// The docs allowlist (plan 0014 section 3.3). THIS FILE IS CODE-OWNED. A repo file is
// published on the site only if a pattern here matches it; everything else stays
// unpublished and is linked on GitHub instead. A build gate (scripts/gates.mjs, gate 6)
// checks that the built /docs/<slug>/ routes equal what these patterns expand to.
//
// Symlinks are refused by design: a listed file, or a folder on its path, that is a symlink
// fails the build (here, in gate 6, and again when the doc is loaded), because it could publish
// a file from outside this list or outside the repo.
//
// Patterns are relative to the repo root. A "*" is allowed in the last path segment only.
// Keep this file plain data (no type annotations, no imports): scripts/gates.mjs reads it
// with Node directly, and the Astro content collection reads it through Vite.
export const DOC_PATTERNS = [
	'docs/vision.md',
	'docs/features.md',
	'docs/architecture.md',
	'docs/install.md',
	'docs/guides/first-deploy.md',
	'docs/compose-support.md',
	'docs/roadmap.md',
	'docs/security.md',
	'docs/security-evidence.md',
	'docs/security-risks.md',
	'docs/security-unattended.md',
	'docs/ui.md',
	'docs/decisions/000*.md', 'docs/decisions/001*.md', 'docs/decisions/002*.md', 'docs/decisions/003*.md', 'docs/decisions/004*.md', 'docs/decisions/0050*.md', // TEMP
	'SECURITY.md',
	'CONTRIBUTING.md',
];

// The root files are published at their own routes, not under /docs/.
export const ROOT_ROUTES = {
	'SECURITY.md': '/security/',
	'CONTRIBUTING.md': '/contributing/',
};
