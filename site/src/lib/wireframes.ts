import { existsSync, readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import wireframes from '../data/wireframes.json';

export const WIREFRAME_BADGE = 'Design preview · the target product, not built yet';

export interface WireframeFile { name: string; width: number; height: number; bytes: number }
export interface WireframeData {
	id: string;
	title: string;
	text: string;
	alt: string;
	phaseLabel: string;
	files: WireframeFile[];
}

/** One wireframe, from the committed manifest and src/data/wireframes.json (gate 13 checks both). */
export function getWireframe(id: string): WireframeData {
	const path = resolve(process.cwd(), 'public/wireframes/manifest.json');
	if (!existsSync(path)) throw new Error('no wireframes are committed (public/wireframes/manifest.json): run npm run wireframes');
	const manifest = JSON.parse(readFileSync(path, 'utf8')) as { entries: { id: string; files: WireframeFile[] }[] };
	const text = (wireframes as Record<string, { title: string; text: string; alt: string; phase_label: string }>)[id];
	const entry = manifest.entries.find((e) => e.id === id);
	if (!text || !entry) throw new Error(`no wireframe "${id}" in wireframes.json and the manifest`);
	return { id, title: text.title, text: text.text, alt: text.alt, phaseLabel: text.phase_label, files: entry.files.slice().sort((a, b) => a.width - b.width) };
}
