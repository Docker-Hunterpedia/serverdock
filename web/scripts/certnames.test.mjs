import test from 'node:test';
import assert from 'node:assert/strict';
import { certNames, holdsPrivateKey } from '../src/lib/certnames.ts';

// A certificate made once with openssl for this test; it has no use.
const CERT = `-----BEGIN CERTIFICATE-----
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

test('every name of the first certificate is read, not only the one asked for', () => {
	assert.deepEqual(certNames(CERT + CERT), ['app.example.org', 'other.example.org', 'the IP address 10.0.0.7', 'the e-mail address a@b.test', 'a name of another kind']);
});

test('what cannot be read is not guessed', () => {
	for (const bad of ['', 'hello', '-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----', CERT.replace(/.{64}\n-----END/, '-----END')]) assert.equal(certNames(bad), undefined, bad.slice(0, 40));
});

test('a private key is seen in any of its forms', () => {
	for (const head of ['PRIVATE KEY', 'EC PRIVATE KEY', 'RSA PRIVATE KEY', 'ENCRYPTED PRIVATE KEY']) assert.ok(holdsPrivateKey(`${CERT}-----BEGIN ${head}-----`), head);
	assert.ok(!holdsPrivateKey(CERT));
});
