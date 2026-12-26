import test from 'node:test';
import assert from 'node:assert/strict';
import { heldText, holdsPrivateKey, pastedCerts } from '../src/lib/certnames.ts';

// A certificate made once with openssl for this test; it has no use.
const AUTHORITY = `-----BEGIN CERTIFICATE-----
MIIB2zCCAYGgAwIBAgIUYxf0QfqBw3wkbsAUTFvBLnbUKicwCgYIKoZIzj0EAwIw
ETEPMA0GA1UEAwwGYS50ZXN0MCAXDTI2MTIyNTIwMTEwN1oYDzIxMjYxMjAxMjAx
MTA3WjARMQ8wDQYDVQQDDAZhLnRlc3QwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNC
AASs7DQ8PjJuSYWRgGgxGbxSncJB+nkVWq25AhsdquGv1Pl2hJ+3v72JWxXKrPi5
EndQ9Qe5Cm+7vKi0CBZ01LhRo4G0MIGxMB0GA1UdDgQWBBS02Y0iW5Ry0zbnwZv0
+MMVabqUoTAfBgNVHSMEGDAWgBS02Y0iW5Ry0zbnwZv0+MMVabqUoTAPBgNVHRMB
Af8EBTADAQH/MF4GA1UdEQRXMFWCD2FwcC5leGFtcGxlLm9yZ4IRb3RoZXIuZXhh
bXBsZS5vcmeHBAoAAAeBCGFAYi50ZXN0oB8GCisGAQQBgjcUAgOgEQwPYWRtaW5A
Y29ycC50ZXN0MAoGCCqGSM49BAMCA0gAMEUCIFHn/8CXWdo3qNDxBk9+DThxW0UW
3PVM3ucl4pKvAUs7AiEAmKD/SSD3IeAAvZQF90hUINm8DhVKu0YsAYUd3Eh89Ts=
-----END CERTIFICATE-----
`;

const CERT = `-----BEGIN CERTIFICATE-----
MIIB1zCCAX6gAwIBAgIUATXJjoflYn+/qiy32nfK19t1EGUwCgYIKoZIzj0EAwIw
ETEPMA0GA1UEAwwGYS50ZXN0MCAXDTI2MTIyNTIxMDI1NVoYDzIxMjYxMjAxMjEw
MjU1WjARMQ8wDQYDVQQDDAZhLnRlc3QwWTATBgcqhkjOPQIBBggqhkjOPQMBBwNC
AAR2/H92on7QjUhVv0cV5LIJDb9TWs9zja+hP1Ng0DZPZtW9mR7tsFXwGEcjpEbQ
pl9vB9+NsG3NU4+6UvLQHni2o4GxMIGuMB0GA1UdDgQWBBQA4Xvy+JhgwTGf202W
rVom1AOY2jAfBgNVHSMEGDAWgBQA4Xvy+JhgwTGf202WrVom1AOY2jAMBgNVHRMB
Af8EAjAAMF4GA1UdEQRXMFWCD2FwcC5leGFtcGxlLm9yZ4IRb3RoZXIuZXhhbXBs
ZS5vcmeHBAoAAAeBCGFAYi50ZXN0oB8GCisGAQQBgjcUAgOgEQwPYWRtaW5AY29y
cC50ZXN0MAoGCCqGSM49BAMCA0cAMEQCIANDNkIC5Hnbh8B1yOObpdb1ALM678bl
5w5PQrFcYSMGAiB1/XZDPwRqJ0PH4AKrx+o/1dBcyyPZDXQmmxSxrAJa6A==
-----END CERTIFICATE-----
`;

const NAMES = ['app.example.org', 'other.example.org', 'the IP address 10.0.0.7', 'the e-mail address a@b.test', 'a name of another kind'];

test('every name of each server certificate is read, and authorities stand apart', () => {
	assert.deepEqual(pastedCerts(CERT), { certs: [NAMES], authorities: 0 });
	// The authority first, as some hand it out: its names are not taken for the certificate's.
	assert.deepEqual(pastedCerts(AUTHORITY + CERT), { certs: [NAMES], authorities: 1 });
	assert.equal(heldText(pastedCerts(AUTHORITY + CERT)), `${NAMES.join(', ')} (and one certificate of an authority).`);
	assert.equal(heldText(pastedCerts(CERT + CERT)), `certificate 1: ${NAMES.join(', ')}; certificate 2: ${NAMES.join(', ')}.`);
	assert.equal(heldText(pastedCerts(AUTHORITY + AUTHORITY)), 'no server certificate (and 2 certificates of an authority).');
});

test('what cannot be read is not guessed', () => {
	for (const bad of ['', 'hello', '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----', CERT.replace(/\n.{20,64}\n-----END/, '\n-----END')]) assert.equal(pastedCerts(bad), undefined, bad.slice(0, 40));
});

test('no more is looked at than a chain holds, or shown than a page can', () => {
	assert.equal(pastedCerts(CERT + ' '.repeat(64 * 1024)), undefined);
	const one = pastedCerts(CERT).certs[0].length;
	const { certs } = pastedCerts(CERT.repeat(40));
	assert.equal(certs.flat().filter((n) => !n.endsWith(' more')).length, 100);
	// What is left out is counted, certificate by certificate.
	const left = certs.flat().filter((n) => n.endsWith(' more')).reduce((sum, n) => sum + Number(n.split(' ')[1]), 0);
	assert.equal(left, 40 * one - 100);
	assert.ok(certs.flat().every((n) => n.length <= 253));
});

test('a private key is seen in any of its forms', () => {
	for (const head of ['PRIVATE KEY', 'EC PRIVATE KEY', 'RSA PRIVATE KEY', 'ENCRYPTED PRIVATE KEY']) assert.ok(holdsPrivateKey(`${CERT}-----BEGIN ${head}-----`), head);
	assert.ok(!holdsPrivateKey(CERT));
});
