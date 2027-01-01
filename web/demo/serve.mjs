// Serves the built demo with the headers of its own _headers file, as Cloudflare Pages does: an unknown address gets
// index.html, and a missing script gets a 404.
//
//   node demo/serve.mjs [dir] [port]      (default demo-dist and 5290)
import { createServer } from 'node:http';
import { existsSync, readFileSync, statSync } from 'node:fs';
import { extname, join, normalize, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const TYPES = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript; charset=utf-8', '.css': 'text/css; charset=utf-8', '.json': 'application/json', '.svg': 'image/svg+xml', '.png': 'image/png', '.txt': 'text/plain; charset=utf-8' };

export function serve(dir, port = 0) {
	const headers = readFileSync(join(dir, '_headers'), 'utf8').split('\n').filter((l) => /^\s+\S+:/.test(l)).map((l) => [l.slice(0, l.indexOf(':')).trim(), l.slice(l.indexOf(':') + 1).trim()]);
	const server = createServer((req, res) => {
		let path;
		try {
			path = normalize(decodeURIComponent(new URL(req.url, 'http://demo').pathname));
		} catch {
			return void res.writeHead(400).end();
		}
		let file = join(dir, path);
		let status = 200;
		if (path === '/_headers' || !existsSync(file) || !statSync(file).isFile()) {
			status = path.startsWith('/_app/') ? 404 : 200;
			file = join(dir, status === 404 ? '_app/404.html' : 'index.html');
		}
		for (const [name, value] of headers) res.setHeader(name, value);
		res.writeHead(status, { 'Content-Type': TYPES[extname(file)] ?? 'application/octet-stream' });
		res.end(readFileSync(file));
	});
	return new Promise((done) => server.listen(port, '127.0.0.1', () => done(server)));
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
	const dir = resolve(process.argv[2] ?? fileURLToPath(new URL('../demo-dist', import.meta.url)));
	const server = await serve(dir, Number(process.argv[3] ?? 5290));
	console.log(`demo on http://localhost:${server.address().port}`);
}
