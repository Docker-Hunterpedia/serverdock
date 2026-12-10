# Releasing ServerDock

This is the maintainer's runbook for a release (plan 0009, decisions D3 and D21, ADR 0017). Only the maintainer follows it. **No agent creates, sees or handles a signing key, a token or a GitHub setting.** Everything below that touches a key, a tag or a setting is yours to do by hand.

The idea in one paragraph: CI builds a **draft** from a tag you signed and holds no key. You rebuild the same tag **on your own machine from your own clone**, compare your manifest with CI's byte for byte, and sign **your** manifest with the hardware key. A compromised GitHub account or Action can change the draft, but it cannot get an unreviewed build signed, because you sign only what you rebuilt from the commit you reviewed.

Nothing in this file has been run for a real release yet. The first one is the release candidate of plan 0009 step 16.

## One-time setup

### 1. The signing keys

Two ECDSA P-256 keys, `current` and `next`, on two separate devices (ADR 0017, item 4). `current` lives in your Mac's Secure Enclave and signs releases. `next` is on a YubiKey kept offline and takes over at the next rotation, or at once if the Mac is lost. Never keep both on the same device.

#### `current`: your Mac's Secure Enclave

The key is made inside the Secure Enclave and can never be copied out. `build/sesign` (a short Swift file, read it before you run it) makes it and signs with it; every signature asks for **Touch ID** with the fingerprints enrolled today (no password fallback; adding or removing a fingerprint ends the key). The prompt text and sesign's output come from whoever calls the Secure Enclave, so they are a convenience, not a protection against malware on your account (the accepted workstation risk).

```sh
swiftc -O build/sesign/sesign.swift -o bin/sesign
mkdir -p ~/.serverdock-release && chmod 700 ~/.serverdock-release
bin/sesign generate --key ~/.serverdock-release/current.sekey --pub internal/release/keys/current.pem
```

- `current.sekey` is a **handle**, not the key: only this Mac's Secure Enclave can use it, so a copy is worthless elsewhere. Keep it outside the repository (it is never committed) and do not rely on a backup of it: a new Mac, a wiped Mac, or adding or removing a fingerprint ends this key, and you rotate to `next`.
- There is no attestation certificate for a Secure Enclave key. Its trust rests on the key id you publish (below). Record it with the tool that made it: commit `docs/release-keys/current.txt` holding the key id and the commit of `build/sesign/sesign.swift` you built from (`git rev-parse HEAD`).
- If you lose the public key file, `bin/sesign pub --key ~/.serverdock-release/current.sekey --pub current.pem` writes it again.

#### `next`: a YubiKey kept offline

- **Change the factory secrets first, before you generate anything.** A new YubiKey has the default PIV PIN, PUK and management key, which everyone knows. Change all three: the PIN, the PUK, and the management key (a generated one that is protected by the PIN, so you need not keep a 48 digit value). Optionally lower the PIN retry limit. **The PIN is never typed on a command line and never put in a script**, so it does not land in your shell history or in a process list; let the tool prompt for it. Examples with `ykman` (these are examples to check against the versions of the tools you have; run `ykman piv --help` first):

  ```sh
  ykman piv access change-pin
  ykman piv access change-puk
  ykman piv access change-management-key --generate --protect
  ykman piv access set-retries 5 5        # optional: PIN and PUK tries; check the argument order in your version
  ```

  `yubico-piv-tool` has equivalents (`-a change-pin`, `-a change-puk`, `-a set-mgm-key`); its `-P`/`--pin` option would put the PIN on the command line, so do not use it.
- **Generate on the device.** The private key is never on a computer. Example with `yubico-piv-tool` (an example, check the options against your tool version; it asks for the management key and, if you did not use `--protect`, so should you not put it on the command line either):

  ```sh
  yubico-piv-tool -a generate -s 9c -A ECCP256 --pin-policy=always --touch-policy=always -o next-public.pem
  ```

  Usability note: some versions of `ykcs11` (the PKCS#11 module used for signing below) need a certificate in the slot: they list the slot as a signing key only when it also holds one. If `pkcs11-tool --list-objects` shows no key, make a self-signed certificate for the slot (`yubico-piv-tool -a verify-pin -a selfsign-certificate -s 9c -S "/CN=ServerDock release/" -i next-public.pem -o cert.pem`, then `-a import-certificate -s 9c -i cert.pem`; again, examples to check) and keep the attestation certificates below as the proof that the key was made on the device.

- **PIN and touch for every signature** (`--pin-policy=always --touch-policy=always`). A key without both is not accepted.
- **Commit the PIV attestation certificates**, so anyone can check that the key was made on a device and cannot be exported: the slot's attestation (`yubico-piv-tool -a attest -s 9c`) and the device's attestation certificate (slot f9). Put them in `docs/release-keys/` next to the key id (`next.attest.pem`, `next.f9.pem`).

#### Both keys

- **Commit the two public keys** as `internal/release/keys/current.pem` (written by `sesign generate`) and `internal/release/keys/next.pem` (the YubiKey's `next-public.pem`). Until you do, the files hold a placeholder: the build and `make release-manifest` refuse, and every verification fails closed.
- **The key id** is the first 16 hex digits of the SHA-256 of the key's public-key DER:

  ```sh
  openssl pkey -pubin -in internal/release/keys/current.pem -outform DER | sha256sum | cut -c1-16
  ```

  **Publish both ids in `README.md`, on the website and in `SECURITY.md`**, in the same pull request that commits the keys. People check a release against these, so they must come from somewhere other than the release itself.

### 2. GitHub settings (only you can do these)

1. **Create the `release` environment** (Settings, Environments): deployment branches and tags limited to the tag pattern `v*`; you as the required reviewer. "Prevent self-review" stays **off** (there is one maintainer). No secrets in it: nothing in the release workflows uses a secret.
2. **Enable immutable releases** (Settings, General, Releases): once a release is published, its assets and its tag can no longer change.
3. **Add a tag ruleset for `v*`** (Settings, Rules, Rulesets): restrict creation, updates and deletion of tags matching `v*` to you, and block force pushes. A moved tag would change what CI builds.
4. **Recommended:** make sure `.github/CODEOWNERS` names you for `.github/workflows/`, `build/`, `internal/release/` and `RELEASING.md`, so a change to the release machinery is always reviewed by you.

## Before every release

1. `CHANGELOG.md` has a `## vX.Y.Z — date` section (plan 0009 D23). **The release body is that section.** `release.yml` fails when it is missing or empty.
2. `build/FLOOR` is the security floor and **must not be above the version**. A release candidate (`0.1.0-rc.N`) therefore needs `build/FLOOR` at `0.0.0` in the commit you tag; the commit for `v0.1.0` raises it to `0.1.0`. `make release-build` refuses a floor above the version and says so. The floor only ever goes up between final releases; a floor raise is also how a key compromise is closed (see "Rotation" below).
3. The release gates of `CONTRIBUTING.md` are green or noted.
4. The bump of the build image, if any, was its own reviewed pull request ("Bumping the build image").

## Releasing

Work in your normal clone, with `main` up to date and clean. **Never** build the release from a fresh clone of GitHub: the rebuild must come from the commit you reviewed.

### 1. Review, then create the signed tag locally

```sh
git switch main && git pull --ff-only
git log --oneline <previous signed tag>..HEAD      # read every commit
git diff <previous signed tag>..HEAD               # read the diff; for the first release, read the whole tree you ship
git tag -s vX.Y.Z -m "ServerDock X.Y.Z"            # a gpg-signed tag (gpg.format openpgp), ideally with a key on the hardware token
git verify-tag vX.Y.Z                              # check your own signature
git push origin vX.Y.Z
```

The tag is on a commit in your local `main` that you have reviewed (SEC C1). A lightweight tag is refused later by `make release-verify`. Pushing the tag starts `release.yml`.

**Tags are signed with gpg only.** `make release-verify` accepts a tag only when git reports a good OpenPGP signature by a key whose fingerprint is listed in `docs/release-keys/tag-signers`. It refuses SSH-signed and X.509-signed tags with a message (a conservative choice: pinning SSH signers would need an allowed-signers file as well). Before the first release, add your fingerprint to that file in a reviewed pull request (`gpg --fingerprint --with-colons <key id> | grep '^fpr'`). While the file lists nobody, `release-verify` refuses everything. A good signature by another key that is merely in your keyring is refused too.

### 2. Approve the workflow; CI builds the draft

`release.yml` waits for your approval of the `release` environment **twice**: at the `attest` job and again at the `draft` job (each job that uses the environment asks). Before approving, check that the run is for your tag. It then:

- checks the version is SemVer and the floor fits (`reltool check-version`), takes the notes from `CHANGELOG.md`;
- builds both binaries in the pinned image (`make release-build`) and writes the manifest (`make release-manifest`);
- starts each binary to `READY` under a transient systemd unit, natively on amd64 and arm64, and runs the SEC12 listener test against it;
- writes the CycloneDX SBOM and fails if `go.mod`, `go.sum` or `go mod graph` changed;
- attests every artifact and the SBOM (`gh attestation verify <file> -R Docker-Hunterpedia/serverdock`);
- creates a **draft** release with the assets and `source-commit.txt` (the commit it built). It signs nothing and publishes nothing.

A workflow dry run (Actions, release, "Run workflow", with a version such as `0.1.0-rc.1`) does the build of both binaries, the smoke tests, SEC12 and the SBOM, and stops there: **no manifest** (the log says "dry run: manifest not built (it needs the real keys)"), no attestation, no draft. A pushed tag always builds the manifest and fails closed while the committed keys are placeholders.

### 3. The required rebuild (do not skip)

In the same local clone, at the tag:

```sh
git switch --detach vX.Y.Z                         # HEAD is the tag's commit, tree clean
make release-build VERSION=X.Y.Z                   # in the pinned image (needs Docker); writes dist/
make release-manifest VERSION=X.Y.Z                # stamps install.sh, writes dist/serverdock-release.txt
make release-verify VERSION=X.Y.Z                  # the check below
```

`make release-verify` downloads the draft's `serverdock-release.txt` and `source-commit.txt` (it needs `gh`, signed in as you) and says **OK only when all of these hold**:

1. the tag is an annotated tag whose own name inside it is `vX.Y.Z`, and `git verify-tag --raw` reports one good gpg signature by a key listed in `docs/release-keys/tag-signers` (its output names the signer and the fingerprint, read it);
2. the draft was built from the commit the tag points at, your clone is at that commit, that commit is an ancestor of your local `main`, and the tree has **no change to a tracked file and no untracked file** (Go records untracked files in the binary as `vcs.modified` and compiles stray `.go` files; ignored files are fine);
3. both manifests parse, name version X.Y.Z, and are **equal byte for byte**. On a difference it names the first differing line and stops.

If it does not say OK, **do not sign and do not publish.** Find out why first: a difference means the two builds are not the same, which is either a reproducibility bug or something worse. Delete the draft, keep the tag (it is immutable once pushed; the next attempt is a new tag), and open a security advisory if you suspect tampering.

### 4. Sign your manifest

Sign **your** `dist/serverdock-release.txt`, never a downloaded file. The output must be a DER ECDSA signature over SHA-256 of the exact manifest bytes, at most 80 bytes, like `openssl dgst -sha256 -sign` writes.

With the `current` key (the Secure Enclave). It prints the manifest's size, SHA-256 and first line before it asks for Touch ID; check them against what `make release-verify` showed:

```sh
bin/sesign sign --key ~/.serverdock-release/current.sekey \
  --in dist/serverdock-release.txt --out dist/serverdock-release.txt.sig
```

With the `next` key (a rotation, or the Mac is gone): PIN and touch are asked for every signature. Example with a PIV token through PKCS#11 (check against your tools):

```sh
pkcs11-tool --module /usr/lib/x86_64-linux-gnu/libykcs11.so --login --id 02 \
  --sign --mechanism ECDSA-SHA256 --signature-format openssl \
  --input-file dist/serverdock-release.txt --output-file dist/serverdock-release.txt.sig
```

Check it with the binary you built (it uses the keys built into it):

```sh
dist/serverdock-linux-amd64 verify-manifest --manifest dist/serverdock-release.txt --sig dist/serverdock-release.txt.sig \
  --version X.Y.Z --os linux --arch amd64
```

It prints the id of the key that verified. **Compare it with the id you published.** On anything that is not Linux amd64 use `openssl dgst -sha256 -verify <key>.pem -signature dist/serverdock-release.txt.sig dist/serverdock-release.txt`.

Upload the signature and, for the record, the bench figures:

```sh
gh release upload vX.Y.Z dist/serverdock-release.txt.sig
gh release upload vX.Y.Z bench.txt     # the `serverdock bench` output from the VPS run (plan 0009 step 16); not trusted, for people
```

**Checklist line: upload `bench.txt` (from the step 16 VPS run) to the draft before publishing.** Nothing checks it (neither `release-check.yml` nor the preflight reads it, and the manifest does not list it), so it is easy to forget; the release is immutable once published, and an asset cannot be added afterwards.

### 5. The preflight, before publishing

Run **release-preflight** (Actions, "Run workflow", with the tag). It downloads the draft's assets, serves them on loopback and, on fresh amd64 and arm64 runners, runs two legs: the draft's own `install.sh --base-url` (fresh), and the newest published release installed with its own `install.sh` and then moved to the draft with `serverdock upgrade --version X.Y.Z --base-url ... --yes` (upgrade; with no earlier release it says "no earlier release: upgrade leg skipped" and passes). Each leg then checks that the service is active, is the draft's version, and holds TCP 80 and 443 and nothing else (no UDP). The upgrade leg starts from the newest published release by date, so when you preflight a fix on an older line after a newer release is out (0.1.2 after 0.2.0, say), that leg would be a downgrade and fails loudly; that is expected, not a bug. **Publishing depends on all four being green.** (Its job that reads the draft has `contents: write`, because GitHub shows draft releases only to people with push access; that job runs no code from the repository and writes nothing.)

### 6. Publish

Only now: edit the draft in the GitHub UI (or `gh release edit vX.Y.Z --draft=false`), as a pre-release for `-rc.N`. Immutable releases then freeze the tag and assets. `release-check.yml` runs the **published** `install.sh` on fresh runners; **read the result**. If it is red, see "Marking a broken release".

Then, once: key ids in the README and site are already published; for the first release also flip the docs and the site (plan 0009 step 17).

## Bumping the build image

`build/release.Dockerfile` pins the Debian base by the digest of its **linux/amd64** image manifest, and Go and Node by SHA-256. Any bump is a pull request of its own, reviewed by `security`:

- Debian: take the amd64 entry of the image index (`curl -H 'Accept: application/vnd.oci.image.index.v1+json' https://registry-1.docker.io/v2/library/debian/manifests/<tag>`), and check that the SHA-256 of the manifest you fetch by that digest equals it.
- Go: the `sha256` of the linux-amd64 archive in `https://go.dev/dl/?mode=json`. Keep the same `1.N` as `go.mod`.
- Node: the line in `https://nodejs.org/dist/vX.Y.Z/SHASUMS256.txt`, and `web/.nvmrc` to the same version.
- `TestReleaseBuildImagePins` checks the shape; the `reproducible` workflow and the next rebuild check the result.

The image is a trust root: whoever can change these lines can change what you sign, so you read the diff of this file yourself, every time.

## Rotation

- **Planned (the `next` key takes over):** sign a release with `next`; it must ship a build whose `internal/release/keys/current.pem` is the old `next` and whose `next.pem` is a new key (generate it on a new device); then add the old `current` key's id to the retired list on installs (`SECURITY.md`) in the release notes. Publish the new ids.
- **After a key compromise:** act on the other key at once. Ship a release **signed with the other key** that drops the compromised key from the set, **and raise `build/FLOOR`** to that release (SEC L2): installs that never upgrade keep trusting the old key until they upgrade, and a raised floor is what makes every upgrade path and `install.sh` refuse an older, compromised build. Say so plainly in the release notes and in `SECURITY.md`, list the compromised key id as retired, and tell users to run `sudo serverdock upgrade` (the retired list is read by the installer, the wrapper and the installed binary; a downgrade never puts a retired key back).
- **Lost device:** the offline `next` token takes over as above.
- **Where the keys live after a rotation:** the old `next` (the YubiKey) becomes `current`. The new `next` must again be **offline and on another device**, never a Secure Enclave key on the online Mac. Retire the old Secure Enclave key by listing its id as retired; deleting `current.sekey` does not destroy the key, because a Time Machine copy of the handle still works on the same Mac.

## Marking a broken release

A published release is immutable. If it does not install, or is unsafe:

1. Add a warning to the top of the release notes (editing the release body is allowed; the assets are not) naming the problem and the fixed version, and open a security advisory if it is a vulnerability.
2. Ship the fix as a new version. If the old one must not be installed at all, **raise `build/FLOOR` to the fixed version**: installs and updates then refuse the broken one.
3. Do not delete the tag or the release; the ruleset forbids it and it would hide what happened.

## What is checked where

| Check | Where |
|---|---|
| tag signed by a pinned gpg key, draft and clone at one commit on main, clean tree, manifests equal | `make release-verify` (you, locally) |
| version is SemVer, floor fits, notes exist | `release.yml`, `make release-build` |
| both binaries start to READY; SEC12 | `release.yml`, `smoke` |
| `go.mod`, `go.sum`, `go mod graph` unchanged by the SBOM step | `release.yml`, `sbom` |
| fresh install and upgrade from the previous release, both architectures | `release-preflight.yml` (before publishing) |
| fresh install from the published release | `release-check.yml` (after publishing) |
| two builds are identical (weekly, and when a build file changes) | `reproducible.yml` |
| every Action pinned to a commit; actionlint | `ci.yml` and `internal/release/workflows_test.go` |

## CI cost

Nothing here is measured yet. Every figure below is the implementer's **estimate, not measured yet — fill in after the first rc tag and the first reproducible run.** Replace the estimate column with the run time and the billed minutes from the Actions page, and delete the word "estimate" only then.

| Workflow | When it runs | Runner minutes per run (estimate, not measured yet) | Notes |
|---|---|---|---|
| `release.yml` | a pushed tag `v*`, or a dry run by hand | about 40 to 50 (build image and two builds' worth of Node and Go about 20, smoke on two architectures about 4, SBOM about 5, attest and draft about 3) | rare: a few times per release |
| `release-preflight.yml` | by hand, once per draft | about 20 (four legs of about 4 to 5 minutes, plus the fetch job) | the arm64 runners are the same price class |
| `release-check.yml` | when a release is published | about 8 (two installs) | |
| `reproducible.yml` | weekly, a push to `main` that changes a build input, and a pull request that changes the build image, `build/release-inner.sh` or the workflow | about 20 to 30 (two full release builds in the image) | the dearest workflow: the build image is rebuilt every run |
| `ci.yml` | every pull request and push | see `CONTRIBUTING.md`; this plan adds about 1 minute for the workflow checks | |

If a figure is far above its estimate, change the trigger before the cost compounds (for `reproducible.yml`, the weekly run alone is the cheapest safe floor).
