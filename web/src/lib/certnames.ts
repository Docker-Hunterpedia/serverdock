// The names a pasted certificate holds (plan 0046 D): read in the browser, so that a person sees
// all of them before anything is sent. It only reads: whether the certificate is right is the
// server's to say. Free of the app's imports, so node can test it (scripts/certnames.test.mjs).

/** A box with a private key in it is never sent. */
export const holdsPrivateKey = (text: string) => /PRIVATE KEY/i.test(text);

type Node = { tag: number; body: Uint8Array };

function nodes(der: Uint8Array): Node[] {
	const out: Node[] = [];
	let i = 0;
	while (i < der.length) {
		const tag = der[i++];
		let len = der[i++];
		if (len === undefined) throw new Error('short');
		if (len & 0x80) {
			let n = len & 0x7f;
			if (n < 1 || n > 3) throw new Error('length');
			for (len = 0; n > 0; n--) len = len * 256 + der[i++];
		}
		if (!(i + len <= der.length)) throw new Error('short');
		out.push({ tag, body: der.subarray(i, i + len) });
		i += len;
	}
	return out;
}

// The OID 2.5.29.17, subjectAltName.
const isAltNames = (n: Node | undefined) => n?.tag === 6 && n.body.length === 3 && n.body[0] === 0x55 && n.body[1] === 0x1d && n.body[2] === 0x11;

// basicConstraints, 2.5.29.19.
const isConstraints = (n: Node | undefined) => n?.tag === 6 && n.body.length === 3 && n.body[0] === 0x55 && n.body[1] === 0x1d && n.body[2] === 0x13;

/** The value of the extension the test picks. */
function extension(n: Node, is: (n: Node | undefined) => boolean, depth: number): Node | undefined {
	if (!(n.tag & 0x20) || depth > 8) return undefined; // only a constructed node holds others
	const inner = nodes(n.body);
	if (is(inner[0])) return inner[inner.length - 1];
	for (const c of inner) {
		const found = extension(c, is, depth + 1);
		if (found) return found;
	}
	return undefined;
}

const text = (b: Uint8Array) => Array.from(b, (c) => (c > 32 && c < 127 ? String.fromCharCode(c) : '?')).join('');

function nameOf(n: Node): string {
	if (n.tag === 0x82) return text(n.body);
	if (n.tag === 0x81) return `the e-mail address ${text(n.body)}`;
	if (n.tag === 0x86) return `the address ${text(n.body)}`;
	if (n.tag === 0x87 && n.body.length === 4) return `the IP address ${n.body.join('.')}`;
	if (n.tag === 0x87) return 'an IPv6 address';
	return 'a name of another kind';
}

// What is pasted is looked at only up to these, as much as a page can show.
const MAX_TEXT = 64 * 1024;
const MAX_NAMES = 100;
const MAX_NAME = 253;

export type Pasted = {
	/** The names of each certificate that is not one of an authority; at most 100 in all. */
	certs: string[][];
	/** How many certificates of authorities stand beside them. */
	authorities: number;
};

/** The certificates in the text; undefined when it cannot be read, or is larger than a chain is. */
export function pastedCerts(pem: string): Pasted | undefined {
	if (pem.length > MAX_TEXT) return undefined;
	const out: Pasted = { certs: [], authorities: 0 };
	let room = MAX_NAMES;
	try {
		for (const block of pem.matchAll(/-----BEGIN CERTIFICATE-----([A-Za-z0-9+/=\s]+)-----END CERTIFICATE-----/g)) {
			const cert = nodes(Uint8Array.from(atob(block[1].replace(/\s/g, '')), (c) => c.charCodeAt(0)))[0];
			const basic = extension(cert, isConstraints, 0);
			// A SEQUENCE whose first value, a BOOLEAN, says that it is an authority.
			const first = basic?.tag === 4 ? nodes(nodes(basic.body)[0].body)[0] : undefined;
			if (first?.tag === 1 && first.body[0] !== 0) {
				out.authorities++;
				continue;
			}
			const alt = extension(cert, isAltNames, 0);
			const all = alt?.tag === 4 ? nodes(nodes(alt.body)[0].body) : [];
			const names = all.slice(0, room).map((n) => nameOf(n).slice(0, MAX_NAME));
			room -= names.length;
			// A cut list says so: a name that is not shown is in the certificate all the same.
			if (all.length > names.length) names.push(`and ${all.length - names.length} more`);
			out.certs.push(names);
		}
	} catch {
		return undefined;
	}
	return out.certs.length + out.authorities ? out : undefined;
}

/** What is said about them, one sentence. */
export function heldText({ certs, authorities }: Pasted): string {
	const holds = (names: string[]) => (names.length ? names.join(', ') : 'no name');
	const parts = certs.length === 1 ? [holds(certs[0])] : certs.map((names, i) => `certificate ${i + 1}: ${holds(names)}`);
	if (!certs.length) parts.push('no server certificate');
	const cas = authorities ? ` (and ${authorities === 1 ? 'one certificate' : `${authorities} certificates`} of an authority)` : '';
	return `${parts.join('; ')}${cas}.`;
}
