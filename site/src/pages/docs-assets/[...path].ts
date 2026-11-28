import { getCollection } from 'astro:content';
import { readFileSync, realpathSync } from 'node:fs';
import { join, sep } from 'node:path';
import { REPO_ROOT } from '../../lib/docs.mjs';

// The images that published docs show, served at /docs-assets/<path under docs/>. The list is
// read from the rendered docs (the link rewriter already refused anything outside docs/), and
// each file is checked again to be inside docs/ after realpath.
const TYPES: Record<string, string> = { svg: 'image/svg+xml', png: 'image/png', gif: 'image/gif' };

export async function getStaticPaths() {
	const names = new Set<string>();
	for (const d of await getCollection('docs')) {
		for (const m of (d.rendered?.html ?? '').matchAll(/\/docs-assets\/([^"'?#]+)/g)) names.add(decodeURIComponent(m[1]));
	}
	return [...names].sort().map((path) => ({ params: { path } }));
}

export function GET({ params }: { params: { path: string } }) {
	const root = realpathSync(join(REPO_ROOT, 'docs'));
	const file = realpathSync(join(root, params.path));
	const ext = file.split('.').pop() ?? '';
	if (!file.startsWith(root + sep) || !(ext in TYPES)) throw new Error(`/docs-assets/${params.path} is not a servable image`);
	return new Response(readFileSync(file), { headers: { 'Content-Type': TYPES[ext] } });
}
