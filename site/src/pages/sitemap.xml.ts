import { getCollection } from 'astro:content';
import { SITE } from '../config';
import { getReleases } from '../lib/releases';
import { routeFor } from '../lib/docs.mjs';

// The fixed pages, plus one entry per published doc and version (from the same collections that build them).
const PAGES = ['/', '/install/', '/features/', '/templates/', '/guides/', '/benchmarks/', '/philosophy/', '/compare/', '/changelog/', '/roadmap/', '/docs/'];

export async function GET() {
	const docs = (await getCollection('docs')).map((d) => routeFor(`${d.id}.md`));
	const paths = [...PAGES, ...docs, ...(await getReleases()).map((r) => r.href)].sort((a, b) => (a === '/' ? -1 : b === '/' ? 1 : a < b ? -1 : a > b ? 1 : 0));
	const urls = paths.map((p) => `<url><loc>${SITE}${p}</loc></url>`).join('');
	const body = `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">${urls}</urlset>\n`;
	return new Response(body, { headers: { 'Content-Type': 'application/xml' } });
}
