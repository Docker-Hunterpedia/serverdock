// No demo code in the program: fails when a file of web/build (or NO_DEMO_ROOT) has anything that only the public demo
// has (web/demo/). It runs in `npm run build` before the plain files are removed, and unpacks the compressed ones, so a
// release with demo code cannot be built.
import { fileURLToPath } from 'node:url';
import { relative } from 'node:path';
import { MARKERS } from '../demo/markers.mjs';
import { filesWith } from '../demo/search.mjs';

const root = process.env.NO_DEMO_ROOT ?? fileURLToPath(new URL('../build', import.meta.url));
const found = filesWith(root, MARKERS);
for (const { file, text } of found) console.error(`no-demo: ${relative(root, file)} has "${text}", which only the demo may have`);
if (found.length) process.exit(1);
console.log('no-demo: no demo code in the build');
