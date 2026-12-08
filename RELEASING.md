# Releasing ServerDock

This is the maintainer's runbook for a release (plan 0009, decisions D3 and D21, ADR 0017). Only the maintainer follows it. **No agent creates, sees or handles a signing key, a token or a GitHub setting.** Everything below that touches a key, a tag or a setting is yours to do by hand.

The idea in one paragraph: CI builds a **draft** from a tag you signed and holds no key. You rebuild the same tag **on your own machine from your own clone**, compare your manifest with CI's byte for byte, and sign **your** manifest with the hardware key. A compromised GitHub account or Action can change the draft, but it cannot get an unreviewed build signed, because you sign only what you rebuilt from the commit you reviewed.

Nothing in this file has been run for a real release yet. The first one is the release candidate of plan 0009 step 16.

## One-time setup

### 1. The signing keys

Two ECDSA P-256 keys, `current` and `next`, each on its own hardware token (a YubiKey 5, PIV slot 9c, or equivalent). `next` is kept offline and takes over at the next rotation (ADR 0017).

- **Generate on the device.** The private key is never on a computer. Example with `yubico-piv-tool` (check the options against your tool version):

  ```sh
  yubico-piv-tool -a generate -s 9c -A ECCP256 --pin-policy=always --touch-policy=always -o current-public.pem
  ```

- **PIN and touch for every signature** (`--pin-policy=always --touch-policy=always`). A key without both is not accepted.
- **Commit the PIV attestation certificates**, so anyone can check that the key was made on a device and cannot be exported: the slot's attestation (`yubico-piv-tool -a attest -s 9c`) and the device's attestation certificate (slot f9). Put them in `docs/release-keys/` next to the key id (`current.attest.pem`, `current.f9.pem`, and the same for `next`).
- **Commit the two public keys** as `internal/release/keys/current.pem` and `internal/release/keys/next.pem`. Until you do, the files hold a placeholder: the build and `make release-manifest` refuse, and every verification fails closed.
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
git tag -s vX.Y.Z -m "ServerDock X.Y.Z"            # a SIGNED tag (SSH or GPG, ideally on the hardware token)
git verify-tag vX.Y.Z                              # check your own signature
git push origin vX.Y.Z
```

The tag is on a commit in your local `main` that you have reviewed (SEC C1). A lightweight tag is refused later by `make release-verify`. Pushing the tag starts `release.yml`.

### 2. Approve the workflow; CI builds the draft

`release.yml` waits at the `attest` job for your approval of the `release` environment. Before approving, check that the run is for your tag. It then:

- checks the version is SemVer and the floor fits (`reltool check-version`), takes the notes from `CHANGELOG.md`;
- builds both binaries in the pinned image (`make release-build`) and writes the manifest (`make release-manifest`);
- starts each binary to `READY` under a transient systemd unit, natively on amd64 and arm64, and runs the SEC12 listener test against it;
- writes the CycloneDX SBOM and fails if `go.mod`, `go.sum` or `go mod graph` changed;
- attests every artifact and the SBOM (`gh attestation verify <file> -R Docker-Hunterpedia/serverdock`);
- creates a **draft** release with the assets and `source-commit.txt` (the commit it built). It signs nothing and publishes nothing.

A workflow dry run (Actions, release, "Run workflow", with a version such as `0.1.0-rc.1`) does the build, the smoke tests and the SBOM, and stops there: no attestation, no draft.

### 3. The required rebuild (do not skip)

In the same local clone, at the tag:

```sh
git switch --detach vX.Y.Z                         # HEAD is the tag's commit, tree clean
make release-build VERSION=X.Y.Z                   # in the pinned image (needs Docker); writes dist/
make release-manifest VERSION=X.Y.Z                # stamps install.sh, writes dist/serverdock-release.txt
make release-verify VERSION=X.Y.Z                  # the check below
```

`make release-verify` downloads the draft's `serverdock-release.txt` and `source-commit.txt` (it needs `gh`, signed in as you) and says **OK only when all of these hold**:

1. `git verify-tag vX.Y.Z` passes (a signed, annotated tag; its output names the signer, read it);
2. the draft was built from the commit the tag points at, and your clone is at that commit with no change to a tracked file;
3. both manifests parse, name version X.Y.Z, and are **equal byte for byte**. On a difference it names the first differing line and stops.

If it does not say OK, **do not sign and do not publish.** Find out why first: a difference means the two builds are not the same, which is either a reproducibility bug or something worse. Delete the draft, keep the tag (it is immutable once pushed; the next attempt is a new tag), and open a security advisory if you suspect tampering.

### 4. Sign your manifest

Sign **your** `dist/serverdock-release.txt`, never a downloaded file. PIN and touch are asked for every signature. Example with a PIV token through PKCS#11 (check against your tools; the output must be a DER ECDSA signature over SHA-256 of the exact manifest bytes, at most 80 bytes, like `openssl dgst -sha256 -sign` writes):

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

It prints the id of the key that verified. **Compare it with the id you published.** On a non-amd64 machine use `openssl dgst -sha256 -verify <key>.pem -signature dist/serverdock-release.txt.sig dist/serverdock-release.txt`.

Upload the signature and, for the record, the bench figures:

```sh
gh release upload vX.Y.Z dist/serverdock-release.txt.sig
gh release upload vX.Y.Z bench.txt     # the `serverdock bench` output from the VPS run (plan 0009 step 16); not trusted, for people
```

### 5. The preflight, before publishing

Run **release-preflight** (Actions, "Run workflow", with the tag). It downloads the draft's assets, serves them on loopback and runs the draft's own `install.sh --base-url` on fresh amd64 and arm64 runners. **Publishing depends on both jobs being green.** (Its job that reads the draft has `contents: write`, because GitHub shows draft releases only to people with push access; that job runs no code from the repository and writes nothing.)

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

## Marking a broken release

A published release is immutable. If it does not install, or is unsafe:

1. Add a warning to the top of the release notes (editing the release body is allowed; the assets are not) naming the problem and the fixed version, and open a security advisory if it is a vulnerability.
2. Ship the fix as a new version. If the old one must not be installed at all, **raise `build/FLOOR` to the fixed version**: installs and updates then refuse the broken one.
3. Do not delete the tag or the release; the ruleset forbids it and it would hide what happened.

## What is checked where

| Check | Where |
|---|---|
| tag is signed, draft and clone are at one commit, manifests equal | `make release-verify` (you, locally) |
| version is SemVer, floor fits, notes exist | `release.yml`, `make release-build` |
| both binaries start to READY; SEC12 | `release.yml`, `smoke` |
| `go.mod`, `go.sum`, `go mod graph` unchanged by the SBOM step | `release.yml`, `sbom` |
| fresh install from the draft, both architectures | `release-preflight.yml` (before publishing) |
| fresh install from the published release | `release-check.yml` (after publishing) |
| two builds are identical (weekly, and when a build file changes) | `reproducible.yml` |
| every Action pinned to a commit; actionlint | `ci.yml` and `internal/release/workflows_test.go` |
