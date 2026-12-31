import { SITE } from '../../config';
import { docDescription } from '../../lib/docs.mjs';
import { getReleases } from '../../lib/releases';

const esc = (t: string) => t.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');

/** One entry per published version. A changelog has dates without a time, so each is midnight UTC. */
export async function GET() {
	const releases = await getReleases();
	const entries = releases.map((r) => `<entry><title>ServerDock ${r.id}</title><id>${SITE}${r.href}</id><link href="${SITE}${r.href}"/><updated>${r.date}T00:00:00Z</updated><summary>${esc(docDescription(`# x\n\n${r.summaryText}`, 1000))}</summary></entry>`);
	const updated = releases[0]?.date ?? '1970-01-01';
	const body = `<?xml version="1.0" encoding="UTF-8"?><feed xmlns="http://www.w3.org/2005/Atom"><title>ServerDock versions</title><id>${SITE}/changelog/</id><link href="${SITE}/changelog/"/><link rel="self" href="${SITE}/changelog/atom.xml"/><author><name>ServerDock</name></author><updated>${updated}T00:00:00Z</updated>${entries.join('')}</feed>\n`;
	return new Response(body, { headers: { 'Content-Type': 'application/atom+xml' } });
}
