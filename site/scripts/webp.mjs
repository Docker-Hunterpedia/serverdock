// WebP container helper for scripts/wireframes.mjs. Only node: built-ins.
// A copy of the screens encoder's rewrite in web/e2e/screens.capture.ts (the site cannot import from web/).

/** Chunks a committed image may contain (gates 10 and 13 check the same list). ICCP, EXIF and XMP are dropped. */
export const KEEP_CHUNKS = ['VP8 ', 'VP8L', 'VP8X', 'ALPH'];

/**
 * Chromium's canvas encoder adds an sRGB ICCP chunk. Metadata has no place in a public file, and sRGB is the
 * default anyway, so the RIFF container is rewritten without ICCP, EXIF and XMP (and the VP8X flags for them
 * cleared), with the RIFF size fixed.
 */
export function stripWebpMetadata(buf) {
	if (buf.length < 12 || buf.toString('latin1', 0, 4) !== 'RIFF' || buf.toString('latin1', 8, 12) !== 'WEBP') throw new Error('not a WebP file');
	const kept = [];
	for (let at = 12; at < buf.length; ) {
		if (at + 8 > buf.length) throw new Error('truncated WebP chunk header');
		const id = buf.toString('latin1', at, at + 4);
		const size = buf.readUInt32LE(at + 4);
		const end = at + 8 + size + (size % 2);
		if (end > buf.length + 1) throw new Error('a WebP chunk runs past the end of the file');
		if (KEEP_CHUNKS.includes(id)) {
			let chunk = Buffer.from(buf.subarray(at, Math.min(end, buf.length)));
			if (chunk.length % 2) chunk = Buffer.concat([chunk, Buffer.alloc(1)]); // a chunk is padded to an even size
			if (id === 'VP8X') chunk[8] &= ~(0x20 | 0x08 | 0x04); // ICC, EXIF, XMP flags
			kept.push(chunk);
		}
		at = end;
	}
	const body = Buffer.concat([Buffer.from('WEBP', 'latin1'), ...kept]);
	const head = Buffer.alloc(8);
	head.write('RIFF', 0, 'latin1');
	head.writeUInt32LE(body.length, 4);
	return Buffer.concat([head, body]);
}
