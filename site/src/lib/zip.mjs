// A very small reader for the ZIP of community templates (stored or deflated entries, no ZIP64).
// node: built-ins only. The archive is data: nothing in it is run, and names are only looked up.
import { inflateRawSync } from 'node:zlib';

const MAX_ENTRY = 2 * 1024 * 1024;

/** A Map of entry name -> () => Buffer. */
export function readZip(buf) {
	let end = -1;
	for (let i = buf.length - 22; i >= Math.max(0, buf.length - 65557); i--) if (buf.readUInt32LE(i) === 0x06054b50) { end = i; break; }
	if (end < 0) throw new Error('not a ZIP file');
	const count = buf.readUInt16LE(end + 10);
	let at = buf.readUInt32LE(end + 16);
	const out = new Map();
	for (let n = 0; n < count; n++) {
		if (buf.readUInt32LE(at) !== 0x02014b50) throw new Error('bad ZIP directory');
		const method = buf.readUInt16LE(at + 10);
		const packed = buf.readUInt32LE(at + 20);
		const size = buf.readUInt32LE(at + 24);
		const nameLen = buf.readUInt16LE(at + 28);
		const skip = buf.readUInt16LE(at + 30) + buf.readUInt16LE(at + 32);
		const local = buf.readUInt32LE(at + 42);
		const name = buf.toString('utf8', at + 46, at + 46 + nameLen);
		out.set(name, () => {
			if (size > MAX_ENTRY) throw new Error(`${name}: too large`);
			const start = local + 30 + buf.readUInt16LE(local + 26) + buf.readUInt16LE(local + 28);
			const data = buf.subarray(start, start + packed);
			if (method === 0) return Buffer.from(data);
			if (method === 8) return inflateRawSync(data, { maxOutputLength: MAX_ENTRY });
			throw new Error(`${name}: unsupported ZIP method ${method}`);
		});
		at += 46 + nameLen + skip;
	}
	return out;
}
