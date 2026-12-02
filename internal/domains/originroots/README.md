# Cloudflare Origin CA roots

Two public certificates, embedded in the binary and used only to recognise a Cloudflare
Origin certificate by its signature (plan 0006, D11). They are never trusted for anything
else and are never added to a trust store.

| File | Source | SHA-256 of the certificate (DER) | Valid until |
|---|---|---|---|
| `origin_ca_rsa_root.pem` | https://developers.cloudflare.com/ssl/static/origin_ca_rsa_root.pem | `d3c7e85c91707fc0a12abc5d88266747aa4fa8e7b162f633ffb3c9d989947620` | 2029-08-15 |
| `origin_ca_ecc_root.pem` | https://developers.cloudflare.com/ssl/static/origin_ca_ecc_root.pem | `aa63697a22764b67b2134ce14cb5690ea336940b93986113f49545917832d80d` | 2029-08-15 |

Fetched on 2026-12-02 over HTTPS from the Cloudflare documentation, linked from
https://developers.cloudflare.com/ssl/origin-configuration/origin-ca/. The fingerprints are
pinned in `origin_test.go` (`TestEmbeddedOriginRootsAreTheCloudflareOnes`), so a change to a
file fails the build until the table above and the test are updated together. Check any new
value against the Cloudflare page by a second route before changing them.

Recognition checks the signature only, never the root's own validity dates, so a leaf stays
recognised after the root's `notAfter`. When Cloudflare publishes a new Origin CA root, add
its file here and to `origin.go`.
