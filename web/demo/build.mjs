// Builds the demo into web/demo-dist/: the app as it is, in a temporary copy of web/, with the demo's layer around it.
// Nothing is written to web/build, so the program cannot pick the demo up.
//
//   node demo/build.mjs            SD_DEMO_TAG=vX.Y.Z says which version the demo shows (default: the published one)
//                                  SD_DEMO_COMMITS is written under it in version.txt
import { execFileSync } from 'node:child_process';
import { cpSync, existsSync, mkdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { gates, headers, ownSize } from './gates.mjs';
import { writeCatalog } from './catalog.mjs';
import { MARKERS } from './markers.mjs';
import { filesWith } from './search.mjs';

const web = fileURLToPath(new URL('..', import.meta.url));
// Inside web/, so that the copy finds web/node_modules.
const work = join(web, '.demo-build');
const out = join(web, 'demo-dist');

function published() {
	const file = join(web, '../site/src/data/status.json');
	return existsSync(file) ? `v${JSON.parse(readFileSync(file, 'utf8')).release.version}` : 'v0.0.0';
}
const tag = process.env.SD_DEMO_TAG || published();
if (!/^v\d+\.\d+\.\d+$/.test(tag)) throw new Error(`demo build: ${tag} is not a version vX.Y.Z`);

rmSync(work, { recursive: true, force: true });
rmSync(out, { recursive: true, force: true });
mkdirSync(work);
for (const name of ['src', 'static', 'demo', 'package.json', 'tsconfig.json', 'vite.config.ts', 'vite-xterm-csp.ts']) {
	cpSync(join(web, name), join(work, name), { recursive: true });
}
const templates = writeCatalog(join(web, '../templates'), join(work, 'demo/templates.mjs'), join(work, 'static/logos'));
execFileSync(process.execPath, [join(web, 'node_modules/vite/bin/vite.js'), 'build', '--config', 'demo/demo.config.ts'], {
	cwd: work,
	stdio: 'inherit',
	env: { ...process.env, SD_DEMO_VERSION: tag.slice(1), SD_WEB_VERSION: `demo-${tag}` }
});
cpSync(join(work, 'build'), out, { recursive: true });
rmSync(work, { recursive: true, force: true });

// No manifest and no worker: the demo is not installed and shows no notifications.
for (const name of ['manifest.webmanifest', 'sw.js', 'offline.html', 'offline.css', 'icon-192.png', 'icon-512.png', 'icon-maskable-512.png']) {
	rmSync(join(out, name), { force: true });
}

const index = join(out, 'index.html');
let html = readFileSync(index, 'utf8');
const put = (find, replace) => {
	if (!html.includes(find)) throw new Error(`demo build: index.html has no ${find}`);
	html = html.replace(find, () => replace);
};
put('<link rel="manifest" href="/manifest.webmanifest" />', '');
put('</head>', '<link rel="stylesheet" href="/demo.css" />\n\t</head>');
put('<body>', `<body>\n\t\t${readFileSync(join(web, 'demo/bar.html'), 'utf8').trim()}`);
writeFileSync(index, html);
cpSync(join(web, 'demo/demo.css'), join(out, 'demo.css'));
writeFileSync(join(out, '_headers'), headers(html));
writeFileSync(join(out, 'version.txt'), `${tag}\n${process.env.SD_DEMO_COMMITS ?? ''}`);
writeFileSync(join(out, 'robots.txt'), 'User-agent: *\nAllow: /\n');
// A script that is gone is answered with an error, not with the app's page.
writeFileSync(join(out, '_app/404.html'), '<!doctype html><title>Not found</title>\n');

// The searches that keep the demo out of the program must find every marker here, or they check nothing.
const missing = MARKERS.filter((m) => filesWith(out, [m]).length === 0);
if (missing.length) throw new Error(`demo build: the marker "${missing.join('", "')}" is not in the demo`);
const errs = gates(out, tag);
if (errs.length) throw new Error(`demo build:\n${errs.join('\n')}`);
console.log(`demo ${tag} is in web/demo-dist/ with ${templates} templates; its own files are ${ownSize(out)} bytes of gzip`);
