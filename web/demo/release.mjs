// May the demo be built for this version? Only a published release vX.Y.Z from v0.3.0 on, and with a demo layer taken
// from main. demo.yml runs it from main's own copy, before the tag is checked out.
//
//   node web/demo/release.mjs <tag> <release.json: `gh release view --json tagName,isDraft,isPrerelease`> <yes|no: the layer's commit is on main>
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const FIRST = [0, 3, 0];

/** Why not, in words; '' when the demo may be built. */
export function refusal(tag, release, onMain) {
	const m = /^v(\d+)\.(\d+)\.(\d+)$/.exec(tag);
	if (!m) return `${tag} is not a version vX.Y.Z`;
	const v = m.slice(1).map(Number);
	const older = v.findIndex((n, i) => n !== FIRST[i]);
	if (older >= 0 && v[older] < FIRST[older]) return `${tag} is older than v0.3.0`;
	if (release?.tagName !== tag) return `there is no release of ${tag}`;
	if (release.isDraft !== false) return `${tag} is a draft, not published`;
	if (release.isPrerelease !== false) return `${tag} is a pre-release`;
	if (!onMain) return 'the commit of the demo layer is not on main';
	return '';
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
	const [tag, file, onMain] = process.argv.slice(2);
	const why = refusal(tag, JSON.parse(readFileSync(file, 'utf8')), onMain === 'yes');
	if (why) {
		console.error(`demo: ${why}`);
		process.exit(1);
	}
}
