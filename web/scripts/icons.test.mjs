// Tests for the heading-to-icon mapping (plan 0025 D4, step A2) and the DNS_NOT_READY list.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { test } from 'node:test';
import { ERROR_CODES, splitHeading } from '../src/lib/heading.ts';

test('a leading triangle is the warning icon, a cross the error icon and a dot the ok icon', () => {
	assert.deepEqual(splitHeading("▲ Let's Encrypt couldn't connect"), { icon: 'warn', word: "Let's Encrypt couldn't connect" });
	assert.deepEqual(splitHeading('Served by a wildcard'), { symbol: '', word: 'Served by a wildcard' });
	assert.deepEqual(splitHeading('✕ Expired'), { icon: 'error', word: 'Expired' });
	assert.deepEqual(splitHeading('● DNS points here'), { icon: 'ok', word: 'DNS points here' });
});

test('other glyphs stay glyphs and a heading with no glyph keeps its words', () => {
	assert.deepEqual(splitHeading('◇ Behind Cloudflare'), { symbol: '◇', word: 'Behind Cloudflare' });
	assert.deepEqual(splitHeading('◌ Could not check DNS'), { symbol: '◌', word: 'Could not check DNS' });
	assert.deepEqual(splitHeading('Secure'), { symbol: '', word: 'Secure' });
});

test('the error codes turn the warning glyph into the error icon', () => {
	for (const code of ['proxy_config_failed', 'cert_key_lost', 'cert_put_refused']) {
		assert.ok(ERROR_CODES.has(code));
		assert.equal(splitHeading('▲ Proxy configuration not applied', code).icon, 'error');
	}
	assert.equal(splitHeading('▲ No address records', 'dns_none').icon, 'warn');
});

test('prototype-name keys give no icon and do not throw', () => {
	for (const k of ['__proto__', 'constructor', 'toString', 'hasOwnProperty']) {
		assert.deepEqual(splitHeading(`${k} words here`), { symbol: k, word: 'words here' });
		assert.equal(splitHeading('▲ Words', k).icon, 'warn');
	}
});

test('the words are text: markup in a heading is not interpreted', () => {
	assert.equal(splitHeading('▲ <b>x</b>').word, '<b>x</b>');
});

test('DNS_NOT_READY is one array literal with one code per string, in domains.ts', () => {
	const src = readFileSync(new URL('../src/lib/domains.ts', import.meta.url), 'utf8');
	const m = /export const DNS_NOT_READY = \[([^\]]*)\]/.exec(src);
	assert.ok(m, 'DNS_NOT_READY not found');
	const codes = [...m[1].matchAll(/'([a-z0-9_]+)'/g)].map((x) => x[1]);
	assert.ok(codes.includes('dns_none') && codes.includes('caa_blocks'));
	assert.equal(new Set(codes).size, codes.length);
});
