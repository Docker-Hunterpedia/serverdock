// The files under a folder that contain one of the texts. Compressed files are unpacked first: a search of the packed
// bytes finds nothing.
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { gunzipSync } from 'node:zlib';

export function filesWith(dir, texts) {
	const found = [];
	for (const e of readdirSync(dir, { recursive: true, withFileTypes: true })) {
		if (e.isDirectory()) continue;
		const file = join(e.parentPath, e.name);
		const raw = readFileSync(file);
		const text = (file.endsWith('.gz') ? gunzipSync(raw) : raw).toString('utf8');
		for (const t of texts) if (text.includes(t)) found.push({ file, text: t });
	}
	return found;
}
