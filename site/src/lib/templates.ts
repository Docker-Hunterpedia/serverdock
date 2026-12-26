// @ts-nocheck — the site has no Node types; this runs at build time only.
// The one loader of the template list, read from the repository's templates/ at build time. Two shapes
// are read and either may be absent: folders templates/<id>/template.toml (written in this repository),
// and templates/community.zip with index.json and <id>/logo.webp (imported from a public collection).
// A folder wins over a community entry with the same id. No number is written by hand anywhere: every
// count on the site is the length of this list.
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { REPO_ROOT } from './docs.mjs';
import { readZip } from './zip.mjs';
import { stripWebpMetadata } from '../../scripts/webp.mjs';

export interface Template {
	id: string;
	name: string;
	summary: string;
	category: string;
	/** "serverdock": written in this repository. "community": imported, nobody here tried it. */
	origin: 'serverdock' | 'community';
	logo: boolean;
}

const ID = /^[a-z0-9][a-z0-9._-]*$/;
const dir = join(REPO_ROOT, 'templates');

/** A top-level string of a template.toml: the lines before its first table. */
function tomlString(text: string, key: string): string {
	const head = text.split(/^\s*\[/m)[0];
	return new RegExp(`^${key}\\s*=\\s*"((?:[^"\\\\]|\\\\.)*)"`, 'm').exec(head)?.[1]?.replace(/\\(["\\])/g, '$1') ?? '';
}

let cache: { list: Template[]; logos: Map<string, () => Buffer> } | null = null;

function load() {
	if (cache) return cache;
	const zipPath = join(dir, 'community.zip');
	const zip = existsSync(zipPath) ? readZip(readFileSync(zipPath)) : new Map<string, () => Buffer>();
	const byId = new Map<string, Template>();
	const logos = new Map<string, () => Buffer>();
	const index = zip.get('index.json');
	if (index) {
		for (const t of JSON.parse(index().toString('utf8')).templates) {
			if (!ID.test(t.id) || !t.name) continue;
			byId.set(t.id, { id: t.id, name: String(t.name), summary: String(t.summary ?? ''), category: String(t.category || 'Other'), origin: t.origin === 'serverdock' ? 'serverdock' : 'community', logo: false });
		}
	}
	for (const e of readdirSync(dir, { withFileTypes: true })) {
		const file = join(dir, e.name, 'template.toml');
		if (!e.isDirectory() || !ID.test(e.name) || !existsSync(file)) continue;
		const text = readFileSync(file, 'utf8');
		const name = tomlString(text, 'name');
		if (!name) throw new Error(`templates/${e.name}/template.toml has no name`);
		byId.set(e.name, { id: e.name, name, summary: tomlString(text, 'summary'), category: tomlString(text, 'category') || 'Other', origin: 'serverdock', logo: false });
		const own = join(dir, e.name, 'logo.webp');
		if (existsSync(own)) logos.set(e.name, () => readFileSync(own));
	}
	if (byId.size === 0) throw new Error('templates/ holds no template');
	for (const t of byId.values()) {
		const read = logos.get(t.id) ?? zip.get(`${t.id}/logo.webp`);
		if (!read) continue;
		try {
			const clean = stripWebpMetadata(read());
			logos.set(t.id, () => clean);
			t.logo = true;
		} catch {
			logos.delete(t.id); // not a WebP picture: the card shows the first letter
		}
	}
	const list = [...byId.values()].sort((a, b) => a.name.localeCompare(b.name, 'en', { sensitivity: 'base' }));
	cache = { list, logos };
	return cache;
}

export const templates = (): Template[] => load().list;
export const templateLogo = (id: string): Buffer => load().logos.get(id)!();

/** Categories with their templates, by name, "Other" last. */
export function byCategory(): { name: string; slug: string; items: Template[] }[] {
	const groups = new Map<string, Template[]>();
	for (const t of templates()) groups.set(t.category, [...(groups.get(t.category) ?? []), t]);
	return [...groups]
		.sort(([a], [b]) => Number(a === 'Other') - Number(b === 'Other') || a.localeCompare(b))
		.map(([name, items]) => ({ name, slug: `cat-${name.toLowerCase().replace(/[^a-z0-9]+/g, '-')}`, items }));
}

export const ownCount = () => templates().filter((t) => t.origin === 'serverdock').length;
