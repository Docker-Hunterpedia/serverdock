import { getCollection } from 'astro:content';
import { readFileSync, realpathSync, statSync } from 'node:fs';
import { join, sep } from 'node:path';
import { REPO_ROOT } from '../../lib/docs.mjs';

// The images that published docs show, served at /docs-assets/<path under docs/>. The list is
// read from <img src> and <a href> attributes of the rendered docs (not from their text, so prose
// that mentions the path is harmless). It is not collected by the rewriter itself: the rewriter
// runs in the Astro config's module and not in this bundle, and a cached render would skip it.
// The rewriter already refused anything outside docs/; each file is checked again here.
const TYPES: Record<string, string> = { svg: 'image/svg+xml', png: 'image/png', gif: 'image/gif', webp: 'image/webp' };

export async function getStaticPaths() {
	const names = new Set<string>();
	for (const d of await getCollection('docs')) {
		for (const m of (d.rendered?.html ?? '').matchAll(/<(?:img|a)\b[^>]*?\s(?:src|href)="\/docs-assets\/([^"?#]+)"/g)) names.add(decodeURIComponent(m[1]));
	}
	return [...names].sort().map((path) => ({ params: { path } }));
}

export function GET({ params }: { params: { path: string } }) {
	const root = realpathSync(join(REPO_ROOT, 'docs'));
	const file = realpathSync(join(root, params.path));
	const ext = (file.split('.').pop() ?? '').toLowerCase();
	if (!file.startsWith(root + sep) || !statSync(file).isFile() || !(ext in TYPES)) throw new Error(`/docs-assets/${params.path} is not a servable image`);
	return new Response(readFileSync(file), { headers: { 'Content-Type': TYPES[ext] } });
}
