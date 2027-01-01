# Releasing ServerDock

This is the maintainer's runbook for a release (plan 0009, decisions D3 and D21, ADR 0017). Only the maintainer follows it. **No agent creates, sees or handles a signing key, a token or a GitHub setting.** Everything below that touches a key, a tag or a setting is yours to do by hand, or through [the one command](#the-one-command), which you run yourself.

The idea in one paragraph: CI builds a **draft** from a tag you signed and holds no key. You rebuild the same tag **on your own machine from your own clone**, compare your manifest with CI's byte for byte, and sign **your** manifest with your own key. A compromised GitHub account or Action can change the draft, but it cannot get an unreviewed build signed, because you sign only what you rebuilt from the commit you reviewed.

Nothing in this file has been run for a real release yet. The first one is the release candidate of plan 0009 step 16.

## One-time setup

### 1. The signing keys

Two ECDSA P-256 keys, `current` and `next`, kept apart (ADR 0017, item 4, revised 2026-12-11). `current` lives in your Mac's Secure Enclave and signs releases. `next` is a passphrase-encrypted key file kept offline, never on the Mac. It takes over at the next rotation, or at once if the Mac is lost. Never keep both on the same device.

#### `current`: your Mac's Secure Enclave

The key is made inside the Secure Enclave and can never be copied out. `build/sesign` (a short Swift file, read it before you run it) makes it and signs with it; every signature asks for **Touch ID** with the fingerprints enrolled today (no password fallback; adding or removing a fingerprint ends the key). The prompt text and sesign's output come from whoever calls the Secure Enclave, so they are a convenience, not a protection against malware on your account (the accepted workstation risk).

```sh
swiftc -O build/sesign/sesign.swift -o bin/sesign
mkdir -p ~/.serverdock-release && chmod 700 ~/.serverdock-release
bin/sesign generate --key ~/.serverdock-release/current.sekey --pub internal/release/keys/current.pem
```

`bin/sesign` is not rebuilt by itself. After a change of `build/sesign/sesign.swift` (such as the one that lets the Touch ID window name the news file), build it again, check that it still opens your key, and record the new commit in `docs/release-keys/current.txt`:

```sh
swiftc -O build/sesign/sesign.swift -o bin/sesign
bin/sesign pub --key ~/.serverdock-release/current.sekey --pub /tmp/sesign-check.pem   # a new file: it never overwrites
cmp /tmp/sesign-check.pem internal/release/keys/current.pem && echo "same key"
```

- `current.sekey` is a **handle**, not the key: only this Mac's Secure Enclave can use it, so a copy is worthless elsewhere. Keep it outside the repository (it is never committed) and do not rely on a backup of it: a new Mac, a wiped Mac, or adding or removing a fingerprint ends this key, and you rotate to `next`.
- There is no attestation certificate for a Secure Enclave key. Its trust rests on the key id you publish (below). Record it with the tool that made it: commit `docs/release-keys/current.txt` holding the key id and the commit of `build/sesign/sesign.swift` you built from (`git rev-parse HEAD`).
- If you lose the public key file, `bin/sesign pub --key ~/.serverdock-release/current.sekey --pub current.pem` writes it again.

#### `next`: an encrypted key file kept offline

There is no YubiKey (the maintainer's choice, 2026-12-11). `next` is a software P-256 key, encrypted with a passphrase, and kept offline.

- **Generate it encrypted.** `openssl` asks for the passphrase. **The passphrase is never typed on a command line and never put in a script**, so it does not land in your shell history or in a process list; let the tool prompt for it. These are examples to check against the versions of the tools you have:

  ```sh
  openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -aes-256-cbc -out next-key.enc.pem
  openssl pkey -in next-key.enc.pem -pubout -out internal/release/keys/next.pem
  ```

- **Keep it offline.** Store `next-key.enc.pem` as a file in your password manager and on a USB stick. Then delete it from the Mac. Never store the passphrase on the USB stick next to the key.
- **Accepted risk:** a key made this way touches the computer it was made on. The first `next` was made on the everyday Mac and then moved off it (ADR 0017). For a later `next`, an offline machine is better.
- There is no attestation certificate for this key either. Its trust rests on the key id you publish. Commit `docs/release-keys/next.txt` holding the key id and how the key is kept.

#### Both keys

- **Commit the two public keys** as `internal/release/keys/current.pem` (written by `sesign generate`) and `internal/release/keys/next.pem` (written by `openssl pkey -pubout`). Until you do, the files hold a placeholder: the build and `make release-manifest` refuse, and every verification fails closed.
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

1. `CHANGELOG.md` has a `## vX.Y.Z — date` section (plan 0009 D23). **The release body is that section.** `release.yml` fails when it is missing or empty. **Before you tag**, check the text of the update dialog and read its lines: `go run ./internal/release/reltool news --version X.Y.Z --changelog CHANGELOG.md --out /tmp/serverdock-news-check.txt`. It fails when the **What you get.** part does not fit; `make release` (before the version is typed) and a dry run of `release.yml` run it too. No line may start like a line of a manifest (`version `, `floor `, `file `), and no two lines may be equal. A tag cannot be changed, so do this first.
2. `build/FLOOR` is the security floor and **must not be above the version**. A release candidate (`0.1.0-rc.N`) therefore needs `build/FLOOR` at `0.0.0` in the commit you tag; the commit for `v0.1.0` raises it to `0.1.0`. `make release-build` refuses a floor above the version and says so. The floor only ever goes up between final releases; a floor raise is also how a key compromise is closed (see "Rotation" below).
3. The release gates of `CONTRIBUTING.md` are green or noted. **The commit you tag has a full green `ci` run.** A pull request and a push to `main` run only a short part of the tests: the full run is the one of a push to `release/**`, or "Run workflow" on that commit's branch. `install-e2e` must be green on that commit too. `make release` checks both, and offers to start one that is missing. Neither runs the race detector or the real-Docker tests ([CONTRIBUTING.md](CONTRIBUTING.md#what-no-automatic-run-covers)).
4. The bump of the build image, if any, was its own reviewed pull request ("Bumping the build image").
5. **The first release with agents is preceded by a published rc.** The agent upgrade legs (below) need an earlier published release that has agent files, so `v0.1.1-rc.1` is published as a pre-release before `v0.1.1`.
6. **If `internal/agentupgrade`, or the agent `upgrade` or `upgrade-guard` commands in `internal/agentcmd`, change after rc.1, cut a new rc before the final.** The upgrade legs run the previous release's guard and upgrader, so they cannot test the new ones; the next release's legs will.
7. **Run by hand what the release touches.** CI has no job for the real-Docker tests. When a release touches remote agents or remote deploys, run the M10b kill matrix on the rc commit, on a throw-away machine with Docker: `SD_M10B_FULL=1 SD_M10B_REQUIRED=1 SD_PEBBLE_REQUIRED=1 go test -tags integration -v -timeout 30m -run '^TestIntegrationAgentKillNineMatrix$' ./cmd/serverdock` (the TLS registry and Pebble it needs are set up as in `templates.yml`). It must end with `M10B MATRIX rows=23 passed=23`; write that in the release notes' checklist, or write that it was not run.

8. **The `templates` workflow is green for the commit you tag** (plan 0044, E): it runs nightly, on `release/**` branches and by "Run workflow", on amd64 and arm64. A red run means a template of the catalog does not install or update as it was tested, or that a registry rebuilt a tag (common for `postgres`, `mysql` and `wordpress`): then check the new digest and update `templates/images.lock`. When a digest in `templates/images.lock` changes, raise that template's `version` (a whole number): the list announces updates by the version only.

## Releasing

### The one command

```sh
make release VERSION=X.Y.Z CHECK=1   # only look: the gates and what would be released; no tag, no workflow
make release VERSION=X.Y.Z           # the release, in your normal terminal
```

It does steps 1 to 6 below. It checks that your local `main` is `origin/main`, that `CHANGELOG.md` and `build/FLOOR` fit, and that the commit has a full green `ci` run and a green `templates` run (it offers to start a missing one). It shows what is released, signs the tag and pushes it, rebuilds in a clean clone of your repository (`~/.cache/serverdock-release/vX.Y.Z`, so an old `dist/` does not matter), runs `make release-verify`, signs and uploads both manifests and, when the build wrote one, the news file (it shows you its lines first), runs the preflight, checks that the draft still holds the verified bytes, publishes and waits for `release-check.yml`. When every failed job of the preflight or of `release-check.yml` only met a port 80 or 443 held by GitHub's own machine, it asks and re-runs those jobs, at most 3 times.

Yours, and nothing does them for you:

- read the changes, then type the version;
- the passphrase of your tag key;
- the approval on GitHub, in the browser, after checking tag and commit;
- Touch ID for each signature: the two manifests, and the news file when there is one (read its lines before you touch);
- the final `publish X.Y.Z`. It cannot be undone.

The command itself runs from your working copy, so it stops unless `HEAD` is your local `main` (or the tag's commit), no tracked file is changed, and nothing untracked lies under `build/`, `internal/`, `cmd/`, `vendor/` or at the top where `make` or `go` would read it; other untracked files are fine. The previous release, up to which you read the changes, is the newest lower version whose tag is the same as on `origin` and signed by a key listed in `tag-signers` both at that tag and now (so after removing a key from the list, the tags it signed no longer count). The draft's text must stay the `CHANGELOG.md` section until it is published.

It needs `bin/sesign` and `~/.serverdock-release/current.sekey`, `gh` signed in, Docker running, `jq`, `go`, `openssl` and `gpg`. When it stops, it says why and what to do; **run the same command again to continue**. It looks at git, GitHub and the files each time, so it does not tag, sign or upload twice. "Before every release" still applies, `bench.txt` is still yours to upload before the final word, and step 7 comes after.

The steps below are the way when the command cannot be used (the `next` key, for example: the command signs with `current` only).

Work in your normal clone, with `main` up to date and clean. **Never** build the release from a fresh clone of GitHub: the rebuild must come from the commit you reviewed.

### 1. Review, then create the signed tag locally

```sh
git switch main && git pull --ff-only
git log --oneline <previous signed tag>..HEAD      # read every commit
git diff <previous signed tag>..HEAD               # read the diff; for the first release, read the whole tree you ship
git tag -s vX.Y.Z -m "ServerDock X.Y.Z"            # a gpg-signed tag (gpg.format openpgp)
git verify-tag vX.Y.Z                              # check your own signature
git push origin vX.Y.Z
```

The tag is on a commit in your local `main` that you have reviewed (SEC C1). A lightweight tag is refused later by `make release-verify`. Pushing the tag starts `release.yml`.

**Tags are signed with gpg only.** `make release-verify` accepts a tag only when git reports a good OpenPGP signature by a key whose fingerprint is listed in `docs/release-keys/tag-signers`. It refuses SSH-signed and X.509-signed tags with a message (a conservative choice: pinning SSH signers would need an allowed-signers file as well). Before the first release, add your fingerprint to that file in a reviewed pull request (`gpg --fingerprint --with-colons <key id> | grep '^fpr'`). While the file lists nobody, `release-verify` refuses everything. A good signature by another key that is merely in your keyring is refused too.

### 2. Approve the workflow; CI builds the draft

`release.yml` waits for your approval of the `release` environment **once**, at the `attest` job; the `draft` job follows it without asking again. Before approving, check that the run is for your tag and your commit. It then:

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
make release-manifest VERSION=X.Y.Z                # stamps install.sh, writes the two manifests and, if any, the news file
make release-verify VERSION=X.Y.Z                  # the check below
```

`make release-verify` downloads the draft's manifests, `source-commit.txt` and, if the draft has one, `serverdock-news.txt` (it needs `gh`, signed in as you) and says **OK only when all of these hold**:

1. the tag is an annotated tag whose own name inside it is `vX.Y.Z`, and `git verify-tag --raw` reports one good gpg signature by a key listed in `docs/release-keys/tag-signers` (its output names the signer and the fingerprint, read it);
2. the draft was built from the commit the tag points at, your clone is at that commit, that commit is an ancestor of your local `main`, and the tree has **no change to a tracked file and no untracked file** (Go records untracked files in the binary as `vcs.modified` and compiles stray `.go` files; ignored files are fine);
3. both manifests parse, name version X.Y.Z, and are **equal byte for byte**. On a difference it names the first differing line and stops;
4. the news file (`serverdock-news.txt`) is equal byte for byte on the draft and in your `dist/`, or absent from both.

If it does not say OK, **do not sign and do not publish.** Find out why first: a difference means the two builds are not the same, which is either a reproducibility bug or something worse. Delete the draft, keep the tag (it is immutable once pushed; the next attempt is a new tag), and open a security advisory if you suspect tampering.

### 4. Sign your manifests and the news file

Sign **your** `dist/serverdock-release.txt`, never a downloaded file. The output must be a DER ECDSA signature over SHA-256 of the exact manifest bytes, at most 80 bytes, like `openssl dgst -sha256 -sign` writes.

With the `current` key (the Secure Enclave). It prints the manifest's size, SHA-256 and first line before it asks for Touch ID; check them against what `make release-verify` showed:

```sh
bin/sesign sign --key ~/.serverdock-release/current.sekey \
  --in dist/serverdock-release.txt --out dist/serverdock-release.txt.sig
```

With the `next` key (a rotation, or the Mac is gone): copy `next-key.enc.pem` from the USB stick or the password manager, sign, then delete the copy. `openssl` asks for the passphrase:

```sh
openssl dgst -sha256 -sign next-key.enc.pem -out dist/serverdock-release.txt.sig dist/serverdock-release.txt
rm next-key.enc.pem
```

Check it with the binary you built (it uses the keys built into it):

```sh
dist/serverdock-linux-amd64 verify-manifest --manifest dist/serverdock-release.txt --sig dist/serverdock-release.txt.sig \
  --version X.Y.Z --os linux --arch amd64
```

It prints the id of the key that verified. **Compare it with the id you published.** On anything that is not Linux amd64 use `openssl dgst -sha256 -verify <key>.pem -signature dist/serverdock-release.txt.sig dist/serverdock-release.txt`.

**The slim agent has its own manifest** (plan 0032, ADR 0031): `make release-manifest` also writes `dist/serverdock-agent-release.txt` (the two `serverdock-agent-linux-*` binaries), `make release-verify` compares it with the draft's copy, and you sign it **in the same session, with the same key**:

```sh
bin/sesign sign --key ~/.serverdock-release/current.sekey \
  --in dist/serverdock-agent-release.txt --out dist/serverdock-agent-release.txt.sig
```

(With the `next` key use the same `openssl dgst -sha256 -sign` form on that file.) The main manifest's format is unchanged, so older hubs keep verifying it.

**What is new, for the update dialog** (plan 0054): when the version's `CHANGELOG.md` section has a **What you get.** part, `make release-manifest` also writes `dist/serverdock-news.txt` (at most 6 lines of 200 plain characters: the list under that line, or else its sentences; it fails when they do not fit; each line starts with `- ` in the file) and `make release-verify` compares it with the draft's copy. People read these lines before they update: read them, then sign the file in the same session, with the same key:

```sh
cat dist/serverdock-news.txt
bin/sesign sign --key ~/.serverdock-release/current.sekey \
  --in dist/serverdock-news.txt --out dist/serverdock-news.txt.sig
openssl dgst -sha256 -verify internal/release/keys/current.pem \
  -signature dist/serverdock-news.txt.sig dist/serverdock-news.txt   # next.pem when the next key signed it
```

(With the `next` key sign with the same `openssl dgst -sha256 -sign` form.) `make release-manifest` removes an older `dist/serverdock-news.txt.sig`. The preflight refuses a draft that has the news file without its signature. No update depends on the news: a release without the file only shows no list in the dialog, only the link to the release notes.

Upload the signatures and, for the record, the bench figures:

```sh
gh release upload vX.Y.Z dist/serverdock-release.txt.sig dist/serverdock-agent-release.txt.sig
gh release upload vX.Y.Z dist/serverdock-news.txt.sig   # only when there is a news file
gh release upload vX.Y.Z bench.txt     # the `serverdock bench` output from the VPS run (plan 0009 step 16); not trusted, for people
```

**Checklist line: upload `bench.txt` (from the step 16 VPS run) to the draft before publishing.** Nothing checks it (neither `release-check.yml` nor the preflight reads it, and the manifest does not list it), so it is easy to forget; the release is immutable once published, and an asset cannot be added afterwards.

**Checklist line: a security fix to `host-update run` or to the root wrapper raises the manifest floor** (`build/FLOOR`), so installs refuse the older build (plan 0030, ADR 0028).

**Checklist line: measure the release binary** (linux/amd64 `-tags spa,nobadger,nomysql,nopgx`, `gzip -9`, in the pinned release container) and check it is at most **40 MB gzip** ([ADR 0064](docs/decisions/0064-program-size-40-mb.md)). CI checks it (`.github/scripts/binary-size.sh`, plan 0031 step 1); the pinned container figure is still the one that counts.

### 5. The preflight, before publishing

Run **release-preflight** (Actions, "Run workflow", with the tag). It downloads the draft's assets, serves them on loopback and, on fresh amd64 and arm64 runners, runs two legs: the draft's own `install.sh --base-url` (fresh), and the newest published release installed with its own `install.sh` and then asked to update itself to the draft: the leg signs in on loopback and calls the panel's `system.update` action (the same as Settings › Updates › **Update now**) with `--release-base-url` pointing at the loopback server, polls the update job, and waits for the update to end `done` (upgrade; it fails when that release cannot update itself, because `serverdock upgrade` refuses on an install that can; with no earlier release it says "no earlier release: upgrade leg skipped" and passes). Each leg then checks that the service is active, is the draft's version, and holds TCP 80 and 443 and nothing else (no UDP). The upgrade leg starts from the newest published release by date, so when you preflight a fix on an older line after a newer release is out (0.1.2 after 0.2.0, say), that leg would be a downgrade and fails loudly; that is expected, not a bug. **Publishing depends on all four being green.** The same run has an `agent` job per runner, per agent shape (`worker`, `edge`) and per leg: 8 jobs, from `.github/scripts/agent-legs.sh` of the tagged commit and the draft's files on loopback. The `fresh` leg installs the agent with the draft's `install.sh --agent` against a throwaway hub on the runner, checks that it connects and runs the draft's version, and that `upgrade --version X` and `upgrade --version 99.0.0` are refused and change nothing. The `upgrade` leg installs the previous release's agent with that release's own `install.sh`, then runs three upgrades by hand: one whose start is made to fail from outside (a test-only systemd drop-in under `/run`, removed afterwards), where the guard must roll back at the fourth start (`NRestarts` exactly 3, no start-limit hit); one with the hub stopped for the 5-minute trial, which must end `rolled_back` (or `kept_below_floor_risk` when the floor is above the previous version); and one that must end `done`. **If the previous release is older than `0.1.1-rc.1` (the first with agent files) an upgrade leg prints "agent upgrade leg skipped" and passes; a skipped leg proves nothing and closes no row of plan 0032's blocker table.** A previous release from `0.1.1-rc.1` on that lacks agent files fails the leg. What the rollback legs prove is the **previous** release's guard, upgrader and unit limits (for `v0.1.1`, rc.1's) on real systemd with signed binaries; what they do not prove is that a crash inside the new program trips the guard (a unit test does) or the candidate's own upgrade code (the next release's legs run it). **Publishing therefore also depends on all 8 agent jobs being green, and for a final release on the upgrade legs not being skipped.** (Its job that reads the draft has `contents: write`, because GitHub shows draft releases only to people with push access; that job runs no code from the repository and writes nothing.)

### 6. Publish

Only now: edit the draft in the GitHub UI (or `gh release edit vX.Y.Z --draft=false`), as a pre-release for `-rc.N`. Immutable releases then freeze the tag and assets. `release-check.yml` runs the **published** `install.sh` on fresh runners, and the same 8 agent legs from the published release on GitHub (its repeat is "Re-run jobs" on the run, not a new input); **read the result**. If it is red, see "Marking a broken release".

Then, once: key ids in the README and site are already published; for the first release also flip the docs and the site (plan 0009 step 17).

### 7. Flip the release switch

Every "not released yet" notice in the README, the docs and the website hangs on one flag: `release` in `site/src/data/status.json` (plan 0024 D7). Gate 14 of the site build fails if a notice is left behind after the flip, or removed before it.

**Never merge the flip before the release is published.**

1. Prepare the flip as a draft pull request during the rc rehearsal:
   - set `release` to `{ "version": "0.1.0", "date": "YYYY-MM-DD", "key_ids": ["…", "…"] }` (add `tested` and `minutes_to_panel` only from the rehearsal record) and `stage` to `"Early"`;
   - replace each `<!-- release-switch:pre -->` block in `README.md`, `SECURITY.md`, `CONTRIBUTING.md`, `docs/install.md` and `docs/guides/first-deploy.md` with its released text, and delete the markers;
   - tick the roadmap items whose gates are met.
2. After step 6 (Publish) and a green `release-check.yml` on the **published** release: fill in the date, run `npm --prefix site test` and the site gates, and merge.
3. The same merge starts `demo.yml`, which builds the live demo of the new version. If that run fails, the demo of the old version stays online: look at the run, then start it again by hand.
4. The site deploys from `main` as usual. Until that merge every surface still says "not published", which is true for the few minutes in between.

**The CHANGELOG.** A tag needs its own `## v<version>` section on the tagged commit:
- for `v0.1.0-rc.1`, add `## v0.1.0-rc.1 — <date>` with a short note ("Release candidate for v0.1.0, for the rehearsal; not for production. Everything under Unreleased below is in it.") above `## Unreleased`;
- for `v0.1.0`, turn `## Unreleased` into `## v0.1.0 — <date>` with a short top part (what you get, breaking changes, known limits, the two key ids), and add a new empty `## Unreleased` above it after the tag. Gate 14 allows that one `## v0.1.0` section while `release` is still `null` (the tag needs it on main before the flip), and refuses a second.

## Bumping the build image

`build/release.Dockerfile` pins the Debian base by the digest of its **linux/amd64** image manifest, and Go and Node by SHA-256. Any bump is a pull request of its own, reviewed by `security`:

- Debian: take the amd64 entry of the image index (`curl -H 'Accept: application/vnd.oci.image.index.v1+json' https://registry-1.docker.io/v2/library/debian/manifests/<tag>`), and check that the SHA-256 of the manifest you fetch by that digest equals it.
- Go: the `sha256` of the linux-amd64 archive in `https://go.dev/dl/?mode=json`. Keep the same `1.N` as `go.mod`.
- Node: the line in `https://nodejs.org/dist/vX.Y.Z/SHASUMS256.txt`, and `web/.nvmrc` to the same version.
- `TestReleaseBuildImagePins` checks the shape; the `reproducible` workflow and the next rebuild check the result.

The image is a trust root: whoever can change these lines can change what you sign, so you read the diff of this file yourself, every time.

## Rotation

- **Planned (the `next` key takes over):** sign a release with `next`; it must ship a build whose `internal/release/keys/current.pem` is the old `next` and whose `next.pem` is a new key (made as in "`next`: an encrypted key file kept offline", and kept offline); then add the old `current` key's id to the retired list on installs (`SECURITY.md`) in the release notes. Publish the new ids.
- **After a key compromise:** act on the other key at once. Ship a release **signed with the other key** that drops the compromised key from the set, **and raise `build/FLOOR`** to that release (SEC L2): installs that never upgrade keep trusting the old key until they upgrade, and a raised floor is what makes every upgrade path and `install.sh` refuse an older, compromised build. Say so plainly in the release notes and in `SECURITY.md`, list the compromised key id as retired, and tell users to update (Settings › Updates › Update now; the self-update checks the manifest against the keys in `/etc/serverdock/keys`, and `sudo serverdock upgrade` refreshes that root key set). **Open check:** whether the self-update itself refreshes `/etc/serverdock/keys` has not been confirmed; until it is, also tell users to run `sudo serverdock upgrade` after updating (the retired list is read by the installer, the wrapper and the installed binary; a downgrade never puts a retired key back).
- **Lost Mac:** the offline `next` key takes over as above.
- **Where the keys live after a rotation:** the old `next` (the encrypted key file) becomes `current`. The new `next` must again be **offline and not on the Mac**: an encrypted key file in the password manager and on a USB stick, never a Secure Enclave key or a key file left on the online Mac. Retire the old Secure Enclave key by listing its id as retired; deleting `current.sekey` does not destroy the key, because a Time Machine copy of the handle still works on the same Mac.

## Marking a broken release

A published release is immutable. If it does not install, or is unsafe:

1. Add a warning to the top of the release notes (editing the release body is allowed; the assets are not) naming the problem and the fixed version, and open a security advisory if it is a vulnerability.
2. Ship the fix as a new version. If the old one must not be installed at all, **raise `build/FLOOR` to the fixed version**: installs and updates then refuse the broken one.
3. Do not delete the tag or the release; the ruleset forbids it and it would hide what happened.

## What is checked where

| Check | Where |
|---|---|
| tag signed by a pinned gpg key, draft and clone at one commit on main, clean tree, manifests equal, news file equal or absent from both | `make release-verify` (you, locally) |
| version is SemVer, floor fits, notes exist | `release.yml`, `make release-build` |
| both binaries start to READY; SEC12 | `release.yml`, `smoke` |
| `go.mod`, `go.sum`, `go mod graph` unchanged by the SBOM step | `release.yml`, `sbom` |
| a draft with the news file also has its signature | `release-preflight.yml` (the signature itself is checked where it is made: `make release`, or your `openssl` line) |
| fresh install and upgrade from the previous release, both architectures | `release-preflight.yml` (before publishing) |
| fresh install from the published release | `release-check.yml` (after publishing) |
| worker and edge agent, fresh and upgraded from the previous release, with the crash and hub-timeout rollbacks, both architectures (8 jobs); a skipped upgrade leg proves nothing | `release-preflight.yml` (draft's files) and `release-check.yml` (published files), `.github/scripts/agent-legs.sh` |
| the decision logic of the agent legs (versions, the skip rule, the floor rule, the previous release, the token line) | `agent-legs_test.sh` in `ci.yml` (`lint-test`); no install runs on a pull request |
| two builds are identical (weekly, and after a merge to `main` that changes a build input) | `reproducible.yml` |
| every Action pinned to a commit; actionlint | `ci.yml` and `internal/release/workflows_test.go` |

## CI cost

Nothing here is measured yet. Every figure below is the implementer's **estimate, not measured yet — fill in after the first rc tag and the first reproducible run.** Replace the estimate column with the run time and the billed minutes from the Actions page, and delete the word "estimate" only then.

| Workflow | When it runs | Runner minutes per run (estimate, not measured yet) | Notes |
|---|---|---|---|
| `release.yml` | a pushed tag `v*`, or a dry run by hand | about 40 to 50 (build image and two builds' worth of Node and Go about 20, smoke on two architectures about 4, SBOM about 5, attest and draft about 3) | rare: a few times per release |
| `release-preflight.yml` | by hand, once per draft | about 90 (four server legs of about 4 to 5 minutes, plus the fetch job, plus 8 agent jobs: the 4 fresh ones about 5 minutes, the 4 upgrade ones about 12 minutes each because the hub-timeout trial alone is 5 minutes; about 15 minutes of wall time) | the arm64 runners are the same price class; free on a public repository (accepted by the maintainer 2026-12-14) |
| `release-check.yml` | when a release is published | about 75 (two installs, plus the same 8 agent jobs) | |
| `reproducible.yml` | weekly, a push to `main` that changes a build input, and by hand | about 20 to 30 (two full release builds in the image) | the dearest workflow: the build image is rebuilt every run |
| `ci.yml` | every pull request and push (short); `release/**`, by hand and the label `ci:full` (full, about 10 minutes of wall time) | see `CONTRIBUTING.md`; this plan adds about 1 minute for the workflow checks | |

If a figure is far above its estimate, change the trigger before the cost compounds (for `reproducible.yml`, the weekly run alone is the cheapest safe floor).
