import test from 'node:test';
import assert from 'node:assert/strict';
import { fingerprintPairs, headerBytes, longDate, parseZones, privateName, rootFile, zoneHolds } from '../src/lib/internalca.ts';

test('private names and what a zone holds', () => {
	for (const n of ['wiki.corp.internal', 'a.lan', 'nas.home.arpa', 'printer.local']) assert.equal(privateName(n), true, n);
	for (const n of ['internal.example.com', 'example.com', 'lan', 'a.arpa']) assert.equal(privateName(n), false, n);
	assert.equal(zoneHolds(['corp.internal'], 'wiki.corp.internal'), true);
	assert.equal(zoneHolds(['corp.internal'], 'corp.internal'), true);
	assert.equal(zoneHolds(['corp.internal'], 'evilcorp.internal'), false);
	assert.equal(zoneHolds(['corp.internal'], '*.corp.internal'), false);
});

test('what is shown and what is sent', () => {
	assert.equal(fingerprintPairs('0a1bff'), '0A 1B FF');
	assert.equal(longDate('2031-12-23T10:00:00Z'), '23 December 2031');
	assert.equal(rootFile('Home network'), 'Home-network-root.crt');
	assert.equal(rootFile('../x'), '..-x-root.crt');
	assert.equal(rootFile('بيت'), 'internal-ca-root.crt');
	assert.deepEqual(parseZones(' corp.internal,\nlan  home.arpa\n'), ['corp.internal', 'lan', 'home.arpa']);
	assert.equal(headerBytes('home'), 'home');
	// One code unit per UTF-8 byte: what fetch puts on the wire for a header.
	assert.equal(Buffer.from(headerBytes('Büro بيت'), 'latin1').toString('utf8'), 'Büro بيت');
});
