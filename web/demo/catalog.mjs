// The real templates for the public demo, read from the repository's templates/ when it is built: what a card shows, and
// the logos. A folder wins over an imported entry with the same id, as in the program.
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { readZip } from '../../site/src/lib/zip.mjs';
import { stripWebpMetadata } from '../../site/scripts/webp.mjs';

const ID = /^[a-z0-9][a-z0-9._-]*$/;
/** A top-level string of a template.toml: the lines before its first table. */
const top = (text, key) => new RegExp(`^${key}\\s*=\\s*"([^"\\\\]*)"`, 'm').exec(text.split(/^\s*\[/m)[0])?.[1] ?? '';

/** Writes `<module>` (the list) and `<logos>/<id>.webp`; answers how many templates there are. */
export function writeCatalog(templates, module, logos) {
	const zip = readZip(readFileSync(join(templates, 'community.zip')));
	const list = new Map();
	const pictures = new Map();
	for (const t of JSON.parse(zip.get('index.json')().toString('utf8')).templates) {
		if (!ID.test(t.id)) continue;
		const { id, name, category, summary, app_version, version, needs } = t;
		list.set(id, { id, name, category, summary, app_version, version, origin: 'community', logo: false, needs });
		pictures.set(id, zip.get(`${id}/logo.webp`));
	}
	for (const e of readdirSync(templates, { withFileTypes: true })) {
		const file = join(templates, e.name, 'template.toml');
		if (!e.isDirectory() || !ID.test(e.name) || !existsSync(file)) continue;
		const text = readFileSync(file, 'utf8');
		// The version of the app is the tag of its own image.
		const service = /^web\s*=.*\bservice\s*=\s*"([^"]+)"/m.exec(text)?.[1] ?? e.name;
		const app_version = new RegExp(`^  ${service}:\\n(?:    .*\\n)*?    image: \\S*:([^\\s:@]+)`, 'm').exec(readFileSync(join(templates, e.name, 'compose.yaml'), 'utf8'))?.[1] ?? '';
		list.set(e.name, { id: e.name, name: top(text, 'name'), category: top(text, 'category'), summary: top(text, 'summary'), app_version, version: top(text, 'version') || '1', origin: 'serverdock', logo: false, needs: { https: false } });
		const own = join(templates, e.name, 'logo.webp');
		pictures.set(e.name, existsSync(own) ? () => readFileSync(own) : zip.get(`${e.name}/logo.webp`));
	}
	mkdirSync(logos, { recursive: true });
	for (const [id, read] of pictures) {
		if (!read) continue;
		try {
			writeFileSync(join(logos, `${id}.webp`), stripWebpMetadata(read()));
			list.get(id).logo = true;
		} catch {
			// not a WebP picture: the card shows the first letters
		}
	}
	writeFileSync(module, `export const TEMPLATES = ${JSON.stringify([...list.values()])};\n`);
	return list.size;
}
