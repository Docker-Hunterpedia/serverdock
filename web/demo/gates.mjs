// The gates of the demo's files, run on the build and again before it is deployed. Only node: built-ins are imported, so
// this runs with no node_modules (the deploy job runs it before the token step).
//
//   node demo/gates.mjs <dir> [--tag vX.Y.Z]
import { createHash } from 'node:crypto';
import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join, relative, resolve, sep } from 'node:path';
import { gzipSync } from 'node:zlib';
import { fileURLToPath } from 'node:url';

/** The demo's own code and data, gzipped, on top of the app. */
export const LIMIT = 60 * 1024;

const SCRIPT = /<script\b([^>]*)>([\s\S]*?)<\/script>/g;
export const inlineHashes = (html) => [...html.matchAll(SCRIPT)].filter(([, attrs]) => !/\bsrc\s*=/.test(attrs)).map(([, , text]) => `'sha256-${createHash('sha256').update(text).digest('base64')}'`);

/** The one _headers file the demo may have, for this index.html. */
export function headers(html) {
	const csp = `default-src 'none'; script-src 'self' ${inlineHashes(html).join(' ')}; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'none'; worker-src 'none'; manifest-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; upgrade-insecure-requests`;
	return [
		'/*',
		`  Content-Security-Policy: ${csp}`,
		'  Referrer-Policy: no-referrer',
		'  X-Content-Type-Options: nosniff',
		'  X-Frame-Options: DENY',
		'  Permissions-Policy: camera=(), microphone=(), geolocation=(), usb=(), payment=()',
		'  Cross-Origin-Opener-Policy: same-origin',
		'  Cross-Origin-Resource-Policy: same-origin',
		'  Strict-Transport-Security: max-age=31536000',
		'  X-Robots-Tag: noindex, nofollow',
		''
	].join('\n');
}

const TYPES = /\.(html|js|css|json|svg|png|webp|txt)$/;
const FORBIDDEN = /(^|\/)(functions|_worker\.js|_redirects|_routes\.json|sw\.js|offline\.html|wrangler\.(toml|jsonc?)|package\.json|\.npmrc)(\/|$)|\.webmanifest$/;

/** Every fault of the folder, in words; an empty list is a pass. `tag` is the version the files must be of. */
export function gates(dir, tag) {
	if (!existsSync(join(dir, 'index.html'))) return ['index.html is missing'];
	const errs = [];
	const entries = readdirSync(dir, { recursive: true, withFileTypes: true });
	const files = [];
	for (const e of entries) {
		const name = relative(dir, join(e.parentPath, e.name)).split(sep).join('/');
		if (FORBIDDEN.test(name)) errs.push(`${name}: not allowed in the demo`);
		if (e.isDirectory()) continue;
		if (!e.isFile()) errs.push(`${name}: not a plain file`);
		else if (name !== '_headers' && !TYPES.test(name)) errs.push(`${name}: a file type the demo does not have`);
		else files.push(name);
	}
	const read = (name) => (existsSync(join(dir, name)) ? readFileSync(join(dir, name), 'utf8') : '');

	const html = read('index.html');
	if (inlineHashes(html).length !== 2) errs.push('index.html: two inline scripts are expected (the theme and the start of the app)');
	if (read('_headers') !== headers(html)) errs.push('_headers: not exactly the expected headers for this index.html');
	const bar = html.indexOf('<aside id="sd-demo-bar"');
	const app = html.indexOf('class="app-root"');
	if (bar < 0 || app < 0 || bar > app) errs.push('index.html: the demo bar must be there, before the app');
	if (!html.includes('<link rel="stylesheet" href="/demo.css" />') || !existsSync(join(dir, 'demo.css'))) errs.push('index.html: demo.css is missing');
	if (/rel="manifest"/.test(html)) errs.push('index.html: a manifest link');
	// A second page would have no bar: only the app's page and the "not found" of a gone script may be there.
	for (const f of files) {
		if (!f.endsWith('.html')) continue;
		if (f !== 'index.html' && f !== '_app/404.html') errs.push(`${f}: a page the demo does not have`);
		if (/http-equiv\s*=\s*["']?\s*refresh/i.test(read(f))) errs.push(`${f}: sends the visitor elsewhere`);
	}
	if (existsSync(join(dir, '404.html'))) errs.push('404.html at the root: the app’s addresses would not open');
	if (!existsSync(join(dir, '_app/404.html'))) errs.push('_app/404.html is missing');

	const version = read('version.txt').split('\n')[0];
	if (!/^v\d+\.\d+\.\d+$/.test(version)) errs.push('version.txt: no version vX.Y.Z on its first line');
	else if (tag && version !== tag) errs.push(`version.txt: ${version}, and ${tag} was asked for`);

	const own = files.filter((f) => f === 'demo.css' || (f.endsWith('.js') && read(f).includes('sd-demo-layer')));
	const size = own.reduce((sum, f) => sum + gzipSync(readFileSync(join(dir, f)), { level: 9 }).length, 0);
	if (own.length < 2) errs.push('the demo layer is not in the build');
	if (size > LIMIT) errs.push(`the demo's own files are ${size} bytes of gzip, over the limit of ${LIMIT}`);
	return errs;
}

export function ownSize(dir) {
	return readdirSync(dir, { recursive: true, withFileTypes: true })
		.filter((e) => e.isFile() && (e.name === 'demo.css' || (e.name.endsWith('.js') && readFileSync(join(e.parentPath, e.name), 'utf8').includes('sd-demo-layer'))))
		.reduce((sum, e) => sum + gzipSync(readFileSync(join(e.parentPath, e.name)), { level: 9 }).length, 0);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
	const [dir, flag, tag] = process.argv.slice(2);
	if (!dir || (flag && (flag !== '--tag' || !tag))) {
		console.error('usage: node demo/gates.mjs <dir> [--tag vX.Y.Z]');
		process.exit(2);
	}
	const errs = gates(dir, tag);
	for (const e of errs) console.error(`gate: ${e}`);
	if (errs.length) process.exit(1);
	console.log(`demo gates passed; the demo's own files are ${ownSize(dir)} bytes of gzip (limit ${LIMIT})`);
}
