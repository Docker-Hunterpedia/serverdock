import { getCollection } from 'astro:content';
import { SITE } from '../config';
import { routeFor } from '../lib/docs.mjs';

// The fixed pages, plus one entry per published doc (from the same collection that builds them).
const PAGES = ['/', '/install/', '/features/', '/benchmarks/', '/philosophy/', '/compare/', '/roadmap/', '/docs/'];

export async function GET() {
	// /docs/roadmap/ duplicates /roadmap/ (its canonical page), so it is not listed.
	const docs = (await getCollection('docs')).filter((d) => d.id !== 'docs/roadmap').map((d) => routeFor(`${d.id}.md`));
	const paths = [...PAGES, ...docs].sort((a, b) => (a === '/' ? -1 : b === '/' ? 1 : a < b ? -1 : a > b ? 1 : 0));
	const urls = paths.map((p) => `<url><loc>${SITE}${p}</loc></url>`).join('');
	const body = `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">${urls}</urlset>\n`;
	return new Response(body, { headers: { 'Content-Type': 'application/xml' } });
}
