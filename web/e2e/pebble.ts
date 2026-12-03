import { spawn, type ChildProcess } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { request } from 'node:https';
import { readFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { freePort } from './server';

// Pebble (a test ACME CA) for the UI tests that need real issuance (plan 0006 step 12 and 13). The same
// binaries and variables as the Go suite (internal/testpebble): PEBBLE_BIN, CHALLTESTSRV_BIN and
// PEBBLE_CERTS (a flat directory with Pebble's cert.pem, key.pem and pebble.minica.pem). The tests that use
// it skip when they are not set; the `pebble` CI job sets them (extracted from the pinned images).

export const pebbleAvailable = () => !!(process.env.PEBBLE_BIN && process.env.CHALLTESTSRV_BIN && process.env.PEBBLE_CERTS);

export type Pebble = {
	dirURL: string;
	/** Pebble's own TLS root (--acme-ca-root). */
	minica: string;
	/** A file with the root Pebble issues under: what the server under test trusts (SSL_CERT_FILE). */
	issuanceRoot: string;
	stop: () => void;
};

function get(url: string, ca: Buffer): Promise<string> {
	return new Promise((res, rej) => {
		const r = request(url, { ca }, (resp) => {
			let b = '';
			resp.on('data', (d) => (b += d));
			resp.on('end', () => res(b));
		});
		r.on('error', rej);
		r.end();
	});
}

async function waitFor(fn: () => Promise<unknown>, what: string) {
	for (let i = 0; i < 100; i++) {
		try {
			await fn();
			return;
		} catch {
			await new Promise((r) => setTimeout(r, 100));
		}
	}
	throw new Error(`${what} never came up`);
}

/** Starts Pebble and its challenge test server; names resolve to 127.0.0.1 and are validated on httpPort and tlsPort. */
export async function startPebble(httpPort: number, tlsPort: number): Promise<Pebble> {
	const certs = process.env.PEBBLE_CERTS!;
	const dir = mkdtempSync(join(tmpdir(), 'sdpeb-'));
	const [api, mgmt, dns, chal] = [await freePort(), await freePort(), await freePort(), await freePort()];
	const cfg = {
		pebble: {
			listenAddress: `127.0.0.1:${api}`,
			managementListenAddress: `127.0.0.1:${mgmt}`,
			certificate: join(certs, 'cert.pem'),
			privateKey: join(certs, 'key.pem'),
			httpPort,
			tlsPort,
			ocspResponderURL: '',
			externalAccountBindingRequired: false,
			retryAfter: { authz: 1, order: 1 },
			keyAlgorithm: 'ecdsa',
			profiles: { default: { description: 'd', validityPeriod: 7776000 } }
		}
	};
	writeFileSync(join(dir, 'pebble.json'), JSON.stringify(cfg));
	const procs: ChildProcess[] = [];
	const cs = spawn(process.env.CHALLTESTSRV_BIN!, ['-http01', '', '-https01', '', '-tlsalpn01', '', '-doh', '', '-defaultIPv6', '', '-dnsserver', `127.0.0.1:${dns}`, '-management', `127.0.0.1:${chal}`], { stdio: 'ignore' });
	const pb = spawn(process.env.PEBBLE_BIN!, ['-config', join(dir, 'pebble.json'), '-dnsserver', `127.0.0.1:${dns}`], { stdio: 'ignore', env: { ...process.env, PEBBLE_VA_NOSLEEP: '1', PEBBLE_WFE_NONCEREJECT: '0', PEBBLE_AUTHZREUSE: '0' } });
	procs.push(cs, pb);
	const minica = join(certs, 'pebble.minica.pem');
	const ca = readFileSync(minica);
	await waitFor(() => get(`https://localhost:${api}/dir`, ca), 'Pebble');
	const root = await get(`https://localhost:${mgmt}/roots/0`, ca);
	const issuanceRoot = join(dir, 'issuance-root.pem');
	writeFileSync(issuanceRoot, root);
	return {
		dirURL: `https://localhost:${api}/dir`,
		minica,
		issuanceRoot,
		stop() {
			for (const p of procs) p.kill('SIGKILL');
			rmSync(dir, { recursive: true, force: true });
		}
	};
}

/**
 * A tiny HTTP CONNECT proxy for the browser under test: a request for any name on port 443 goes to the test
 * server's HTTPS port (so "https://panel.example.com/" and "https://203.0.113.7/" reach it, as the redirect
 * expects), anything else goes where it was asked. The browser's own name resolution is not involved.
 */
export async function startConnectProxy(httpsPort: number): Promise<{ port: number; stop: () => void }> {
	const { createServer, connect } = await import('node:net');
	const sockets = new Set<import('node:net').Socket>();
	const srv = createServer((c) => {
		sockets.add(c);
		c.on('close', () => sockets.delete(c));
		c.on('error', () => c.destroy());
		c.once('data', (buf) => {
			const m = /^CONNECT ([^ ]+):(\d+) HTTP/.exec(buf.toString('latin1'));
			if (!m) return void c.end('HTTP/1.1 400 Bad Request\r\n\r\n');
			const to = Number(m[2]) === 443 ? { host: '127.0.0.1', port: httpsPort } : { host: m[1].replace(/^\[|\]$/g, ''), port: Number(m[2]) };
			const up = connect(to, () => {
				c.write('HTTP/1.1 200 Connection Established\r\n\r\n');
				up.pipe(c);
				c.pipe(up);
			});
			sockets.add(up);
			up.on('close', () => sockets.delete(up));
			up.on('error', () => c.destroy());
		});
	});
	await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
	return {
		port: (srv.address() as { port: number }).port,
		stop() {
			for (const s of sockets) s.destroy();
			srv.close();
		}
	};
}
