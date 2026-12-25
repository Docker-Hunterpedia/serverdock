// Removes every file under build/ that has its <file>.gz beside it: the program carries what is
// left, and carrying both forms made it half a megabyte larger. The server unpacks a file for
// the rare client that does not accept gzip (internal/api/spa.go). Runs last: the size check
// reads the plain files, and "npm run build" makes them all anew.
import { existsSync, readdirSync, rmSync } from 'node:fs';
import { join } from 'node:path';

const root = process.env.DROP_ROOT ?? new URL('../build', import.meta.url).pathname;
let n = 0;
for (const entry of readdirSync(root, { recursive: true, withFileTypes: true })) {
	const file = join(entry.parentPath, entry.name);
	if (!entry.isFile() || !existsSync(file + '.gz')) continue;
	rmSync(file);
	n++;
}
console.log(`drop-plain: removed ${n} files that are kept compressed`);
