import { test } from 'node:test';
import assert from 'node:assert/strict';
import { FILE_MIN_QUALITY, MIN_QUALITY, plan, pngSize, qualities } from '../scripts/wireframes.mjs';
import { webpProblem } from '../scripts/gates.mjs';
import { stripWebpMetadata } from '../scripts/webp.mjs';

const chunk = (id, data) => {
	const head = Buffer.alloc(8);
	head.write(id, 0, 'latin1');
	head.writeUInt32LE(data.length, 4);
	return Buffer.concat([head, data, Buffer.alloc(data.length % 2)]);
};
const riff = (...chunks) => {
	const body = Buffer.concat([Buffer.from('WEBP', 'latin1'), ...chunks]);
	const head = Buffer.alloc(8);
	head.write('RIFF', 0, 'latin1');
	head.writeUInt32LE(body.length, 4);
	return Buffer.concat([head, body]);
};
const ids = (buf) => {
	const out = [];
	for (let at = 12; at < buf.length; ) {
		const size = buf.readUInt32LE(at + 4);
		out.push(buf.toString('latin1', at, at + 4));
		at += 8 + size + (size % 2);
	}
	return out;
};

test('stripWebpMetadata drops ICCP, EXIF and XMP, keeps VP8, VP8L, VP8X and ALPH, and fixes the RIFF size', () => {
	const vp8x = Buffer.alloc(10);
	vp8x[0] = 0x20 | 0x08 | 0x04 | 0x10; // ICC, EXIF, XMP and alpha flags
	const src = riff(chunk('VP8X', vp8x), chunk('ICCP', Buffer.alloc(7)), chunk('ALPH', Buffer.alloc(3)), chunk('VP8 ', Buffer.alloc(9)), chunk('EXIF', Buffer.alloc(5)), chunk('XMP ', Buffer.alloc(4)));
	const out = stripWebpMetadata(src);
	assert.deepEqual(ids(out), ['VP8X', 'ALPH', 'VP8 ']);
	assert.equal(out.readUInt32LE(4) + 8, out.length);
	assert.equal(out[20] & (0x20 | 0x08 | 0x04), 0, 'the VP8X flags for ICC, EXIF and XMP are cleared');
	assert.equal(out[20] & 0x10, 0x10, 'the alpha flag stays');
	assert.equal(webpProblem(out), null);
	assert.deepEqual(ids(stripWebpMetadata(riff(chunk('VP8L', Buffer.alloc(6))))), ['VP8L']);
});

test('stripWebpMetadata rejects what is not a WebP file', () => {
	assert.throws(() => stripWebpMetadata(Buffer.from('hello world, not a webp')), /not a WebP/);
	assert.throws(() => stripWebpMetadata(Buffer.alloc(4)), /not a WebP/);
	const bad = riff(chunk('VP8L', Buffer.alloc(6)));
	assert.throws(() => stripWebpMetadata(bad.subarray(0, bad.length - 3)), /truncated|past the end/);
});

test('wireframes.mjs: PNG size, never upscaling, the quality steps and the floors', () => {
	const png = Buffer.alloc(33);
	Buffer.from([0x89]).copy(png, 0);
	png.write('PNG', 1, 'latin1');
	png.write('IHDR', 12, 'latin1');
	png.writeUInt32BE(1440, 16);
	png.writeUInt32BE(1261, 20);
	assert.deepEqual(pngSize(png), [1440, 1261]);
	assert.throws(() => pngSize(Buffer.alloc(40)), /not a PNG/);
	assert.deepEqual(plan('servers', 1440, 1261).map((t) => [t.width, t.height, t.cap]), [[540, 473, 20000], [1080, 946, 48000]]);
	assert.deepEqual(plan('overview', 1440, 1000).map((t) => [t.width, t.cap]), [[720, 30000], [1440, 55000]]);
	assert.deepEqual(plan('overview', 1000, 700).map((t) => t.width), [720], 'a width above the source is dropped');
	assert.throws(() => plan('overview', 500, 300), /no target width/);
	assert.deepEqual(qualities(), [0.8, 0.75, 0.7, 0.65, 0.6, 0.55, 0.5]);
	assert.equal(FILE_MIN_QUALITY, 0.5);
	assert.equal(MIN_QUALITY, 0.4);
	assert.equal(qualities(MIN_QUALITY).at(-1), 0.4);
});
