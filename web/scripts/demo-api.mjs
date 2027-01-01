// The demo API for `npm run demo`: a small Node server around demo/answer.mjs, so the UI can be opened and clicked through
// without Docker, a server or a sign-in. Development only: nothing here is built into the app or the binary.
// Reads answer with made-up data (example.com names only). Anything that would change something is refused in words.
import { createDemo } from '../demo/answer.mjs';
import { createHash } from 'node:crypto';
import { createServer } from 'node:http';

const PORT = Number(process.env.DEMO_API_PORT ?? 8099);
// The version is the one the guide pictures show.
const demo = createDemo({ version: '0.3.0', ufw: process.env.DEMO_UFW === '1', local: true });
const LOG = ['GET /healthz 200 1ms', 'GET / 200 14ms', 'GET /products 200 22ms', 'POST /cart 201 31ms', 'cache hit products:list', 'GET /products/42 200 18ms'];
const stamp = () => new Date().toISOString();

const server = createServer(async (req, res) => {
	const { pathname } = new URL(req.url, 'http://demo');
	const json = (code, body) => {
		res.writeHead(code, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store' });
		res.end(JSON.stringify(body));
	};
	let raw = '';
	for await (const c of req) if ((raw += c).length > 1e6) return req.destroy();
	let body = {};
	try {
		body = raw ? JSON.parse(raw) : {};
	} catch {
		return json(400, { error: { code: 'bad_request', message: 'Not JSON.' } });
	}
	const out = demo.answer(req.method, pathname, req.headers, body);
	if (out.status === 404 && /logs?/.test(pathname) && req.method === 'GET') {
		// a live log: one event-stream line a second until the page leaves
		res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-store' });
		let n = 0;
		const t = setInterval(() => res.write(`data: ${JSON.stringify({ line: `${stamp()} ${LOG[n++ % LOG.length]}` })}\n\n`), 1000);
		return void req.on('close', () => clearInterval(t));
	}
	json(out.status, out.body);
});
// The live logs are a WebSocket of text frames: one line a second until the page leaves.
server.on('upgrade', (req, socket) => {
	const accept = createHash('sha1').update(`${req.headers['sec-websocket-key']}258EAFA5-E914-47DA-95CA-C5AB0DC85B11`).digest('base64');
	socket.write(`HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: ${accept}\r\n\r\n`);
	const send = (text) => socket.write(Buffer.concat([Buffer.from([0x81, Buffer.byteLength(text)]), Buffer.from(text)]));
	let n = 0;
	const next = () => send(`${stamp()} ${LOG[n++ % LOG.length]}\n`);
	for (let i = 0; i < 8; i++) next();
	const t = setInterval(next, 1000);
	socket.on('error', () => {});
	socket.on('close', () => clearInterval(t));
	socket.on('data', (d) => (d[0] & 0x0f) === 8 && socket.end());
});
server.listen(PORT, '127.0.0.1', () => console.log(`demo API on http://127.0.0.1:${PORT}`));
