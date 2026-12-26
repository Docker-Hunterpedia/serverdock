# Contributing to ServerDock

Thanks for your interest. The latest release is **v0.1.1**: more than one server, managed from one panel. See the [roadmap](docs/roadmap.md).

## Before you start

1. Read [docs/vision.md](docs/vision.md), the core promise (light, safe, honest, simple), and [docs/architecture.md](docs/architecture.md).
2. For anything non-trivial, open an issue or discussion first. Features that raise idle RAM/CPU or widen the attack surface need a strong reason.

## How work flows

1. **Plan:** non-trivial changes get a short plan in `docs/plans/NNNN-<slug>.md` (goal, out of scope, design, footprint budget, security notes, test plan).
2. **Review the plan** before writing code.
3. **Implement** in small PRs with tests.
4. **Review:** correctness, plus security, accessibility, and footprint reviews where relevant.

Lasting decisions are recorded as ADRs in [docs/decisions/](docs/decisions/).

## Rules that are not negotiable

- **No shell strings.** Use the Docker API / compose-go; exec only with argv arrays.
- **Footprint budgets** in [docs/architecture.md](docs/architecture.md#footprint-budget) are hard limits.
- **Never log or return secrets**, and never send them to an AI provider.
- **Honest state:** never report success before the work is done.
- Tests for every change; integration tests use a real Docker daemon.

## Testing notes

- `go test ./...` also builds the real binary for a few tests (file modes, the secret-sentinel suite); `go test -short` skips them.
- Run the suite on Linux as root and as a non-root user: some tests need root (running as another uid) and some fail only for a non-root user (privileged ports). The tests never bind `:80` or `:443`.
- The shell scripts (`build/install.sh` and the root wrapper) are tested in Debian and Ubuntu containers. `SERVERDOCK_CONTAINER_TESTS=1 go test -run '^Test(Wrapper|Script|Refusals|ParallelRoot)' ./cmd/serverdock` runs them (needs Docker; `SERVERDOCK_CONTAINER_IMAGES=debian:12,ubuntu:24.04` picks images). Without the variable they skip with a message. `SERVERDOCK_SCRIPT_TOOLS=1` makes a missing `shellcheck`, `dash` or `gpg` fail the static script checks instead of skipping them. `make release-install-script` stamps the release copy of `install.sh` and refuses while the committed release keys are placeholders.
- `SERVERDOCK_TEST_PROXY_LOG_LEVEL=DEBUG` makes the embedded Caddy log at DEBUG. It exists for `TestSecretsNeverLeak`, which scans Caddy's and the server's logs for secrets. It is read by the server only for that purpose: there is no flag and it is not in `--help`. The server logs a WARN at start when it is set to anything but WARN or ERROR. The proxy's log encoder (`redactedHeaders()` in `internal/agent/proxy/redact.go`) hides the `X-SD-CSRF` header from Caddy's logs: **extend that list for any new secret-bearing header**, and add the secret to the sentinel suite.

## What CI runs

CI runs only the jobs your change needs (`.github/scripts/ci-scope.sh` and `bench-needed.sh` decide; the table is at the top of `.github/workflows/ci.yml`):

| You changed | CI runs |
|---|---|
| Docs, Markdown or `site/` only | Nothing heavy; the required checks pass without building |
| `web/` (not `web/dist/`) | The web app, its end-to-end tests and the bench |
| The committed screenshots (`site/public/screens/`) | The web app, its end-to-end tests and the screenshot check |
| Go, module, workflow, CI-script or bench files, `docs/security.md`, `docs/security-unattended.md`, `docs/api/` or `web/dist/` | The Go tests, the build, the bench (not for tests alone), the web app's end-to-end tests in two layouts (in all of them after a change under `web/`), and the Docker suites that the change can affect |
| The CI workflow, its scripts, `go.mod` or `go.sum` | Everything |

On a pull request, "you changed" means since the last commit of your branch whose CI run was green (`.github/scripts/tested-base.sh`), so a small fix does not test the whole pull request again. After a red run, the required checks go by the last green commit; only a long Docker suite that passed whole in the red run (or the browser layouts) is not run again until something it needs changes. Runs of pull requests into another branch do not count. The first run of a pull request tests all of it.

Which Docker suites a change needs is decided by `.github/scripts/ci-areas.sh`. Each suite lists the packages it does **not** need, so a new package counts for all of them until someone adds it there; `ci-areas_test.sh` checks what it can against the import graph. A line that is wrong is found by the next full run: every push to `main` and to a release branch runs all Docker suites, and the nightly run everything.

The **Docker RC** job (`integration-rc`: the integration tests against the newest Engine on Docker's `test` channel, usually a release candidate) is separate and never a required check. It runs nightly and on a push to a release branch (`release/**`), not for pull requests: it takes about 50 minutes and repeats the integration tests (`.github/scripts/docker-rc-needed.sh` decides; `docker-rc-needed_test.sh` tests it). A manual run, or the label `ci:full` (add it, then push or re-run), runs it too. A red RC job does not fail the run; it is read at release time (see the release checklist below).

The **install end-to-end** workflow (`install-e2e.yml`, plan 0009 steps 11a and 11b) installs, upgrades, restores and uninstalls the real service on fresh GitHub runner VMs (ubuntu-22.04, ubuntu-24.04, ubuntu-24.04-arm), one VM per scenario, from a release directory signed with a throwaway key made in the job. It runs nightly, on pushes to `release/**`, and on pull requests labelled `ci:full` (ubuntu-24.04 only there); adding another label starts nothing, and while `ci:full` stays on, every push to the pull request starts a full run again (take the label off to stop that); a `ci:full` pull request run is 31 jobs (one build and 30 scenario jobs: 24 scenarios, and the 6 Docker cases again with Docker 27), the nightly run and a push to a release branch 72 (two builds and 70 scenario jobs: 3 runners x 24 scenarios less 14 that are not run on every runner, plus 12 Docker cases again with Docker 25 and 27); the scenarios that cut a run after each install step (a fresh install, and an upgrade in two halves) run on ubuntu-24.04 amd64 only, with 5 minutes for each command; it is not a required check on every pull request. The scenarios are `internal/e2e` and skip unless `SERVERDOCK_E2E_SYSTEMD=1`; they change the whole host, so run them only on a throw-away VM (`go run ./internal/e2e/mkrelease --out DIR`, then `SERVERDOCK_E2E_SYSTEMD=1 SERVERDOCK_E2E_RELEASE_DIR=DIR go test ./internal/e2e -run '^TestE2EFreshInstallChecks$' -v`; the package comment lists the rest).

The public website has its own workflow, `site.yml`, which runs only for `site/` and published docs. To run everything on a PR anyway, add the label `ci:full`, then push or re-run the workflow. Do that once before a large pull request is merged. The templates workflow (`templates.yml`) compares with its own last green run in the same way. The nightly run checks everything.

## Release checklist

The maintainer ticks these in the release pull request. CI cannot do them.

- [ ] **Docker RC.** The `integration-rc` job of `ci.yml` (the newest Engine on Docker's `test` channel; its summary names the version, and says so when that build is older than the runner's stable engine) is green on the release branch, **or** the PR carries a written note naming the Docker bug that breaks it (with a link to the Docker issue) and what ServerDock does about it. The job is never a required check, so a red one does not stop a merge: this line is where it is read.
- [ ] **RC on the release branch's last push.** If the last push to the release branch skipped the RC job (a docs-only push turns the whole Go scope off, and the RC with it), run the workflow by hand with `workflow_dispatch` on that branch and read the result.
- [ ] **Own proxies can be declared (plan 0041, D).** Do not release the visitor's address change without plan 0040's trusted proxy setting: apps behind an own proxy on another public machine lose Cloudflare's visitor headers at the upgrade and have no way out without it. The release notes say this, and also that a proxy on the same machine is not seen as local when it connects to a public address the machine has only through the cloud's 1:1 NAT (point it at loopback or the private address).
- [ ] **Cloudflare's ranges.** Compare `internal/cfranges/cloudflare-ips.txt` with <https://www.cloudflare.com/ips-v4> and <https://www.cloudflare.com/ips-v6>, and change its `Retrieved:` date. A missing range strips the headers from real Cloudflare traffic.

### Gates for a release (plan 0009 step 16)

The release itself is run from [RELEASING.md](RELEASING.md). These gates are read before `v0.1.0` and recorded in the release pull request; a failed gate blocks the release, and its fix is its own reviewed change and a new release candidate.

- [ ] **Release candidate through the whole pipeline.** `v0.1.0-rc.1` was tagged locally (signed), rebuilt from that clone, `make release-verify` said OK, the manifest was signed, `release-preflight.yml` was green on amd64 and arm64, it was published as a pre-release, and `release-check.yml` was green.
- [ ] **Fresh installs recorded** on fresh VMs (Debian 12 with Docker through the offer, Debian 13, Ubuntu 22.04, 24.04 and 26.04, one arm64), each pair in `docs/research/09-phase1-vps-bench.md`'s "Install evidence" table.
- [ ] **Rehearsal from the install page:** a fresh 1 GB VPS installed with the rc command, then the "first ten minutes" steps followed word for word from `/install/`, each timed (plan 0024 D10).
- [ ] **The release switch:** the flip pull request (RELEASING.md step 7) is merged only after `release-check.yml` is green on the published release.
- [ ] **An update recorded** (`rc.1` to `rc.2` with `serverdock upgrade`) with an administrator, an app and a domain.
- [ ] **The M4a manual real-domain check** (plan 0006's checklist, including idle VmRSS with 0 and 3 domains).
- [ ] **The VPS bench:** the full `bench/run.sh`, `serverdock bench` on the systemd install, the cut-down loaded run with its issuer named, the host facts.
- [ ] **Release numbers:** S2, S4 (median of at least 3), VmHWM as a watch figure, binary (25.5 MB gzip at most, ADR 0039; see architecture.md, Footprint budget), SPA.
- [ ] **Y3, the Docker RC item** (above), **screen-reader passes** for M3b's, M4a's and M7a's screens, the **paused-identifier decision**, and the **first pre-dogfood run** in `docs/research/08-dogfood.md`.
- [ ] **`install-e2e.yml` is green** on the RC commit, and the `reproducible` workflow is green (weekly run, or by hand on the release commit).
- [ ] **The fixture database** from the recorded update is kept for M7b (`internal/store/testdata/`).
- [ ] **Release settings are in place** (maintainer): the `release` environment, immutable releases, the `v*` tag ruleset, and both key ids published in the README, the website and `SECURITY.md`.

## Sign your commits (DCO)

We use the [Developer Certificate of Origin](https://developercertificate.org/), not a CLA. Add a sign-off to every commit:

```bash
git commit -s -m "Your message"
```

## License

By contributing you agree that your contributions are licensed under the [AGPL-3.0](LICENSE).

## Security issues

Do not open public issues for vulnerabilities. See [SECURITY.md](SECURITY.md).

## Code of conduct

This project follows the [Contributor Covenant](CODE_OF_CONDUCT.md).

## Refresh screenshots

The public website shows real screenshots of the web UI with demo data (six views, dark and light, in `site/public/screens/`). They are made by `web/e2e/screens.capture.ts` in CI, never by hand. A change to the UI (`web/src/`), the capture, the lockfile or `docs/api/openapi.json` makes them stale, and the `screens` check in CI says so. A Dependabot `web` PR flags it too: a new lockfile usually means a new Chromium.

**Only the CI artifact may be committed.** Local captures differ in fonts and rendering. `make screens` is for previewing only; it writes to a scratch folder, never to `site/public/screens/`.

To refresh:

1. Open the failed or warning `screens-capture` job of the PR's latest run. On a stale `main`, use the latest push run on `main`.
2. Check that `gh --version` is **2.63.0 or later** (earlier versions have a path traversal in `gh run download`, CVE-2024-54132). Then run `gh run download <run-id> -n site-screens -D site/public/screens`.
3. Run `git status`. It must show changes **only under `site/public/screens/`**. Stop and report anything else. Commit with the message "Refresh screenshots (run <run-id>)" and push. On a stale `main`, open a PR named "Refresh screenshots" with only that commit.
4. The re-run of `screens-hash` then takes the fast path, and `screens-capture` is skipped.

Once the `screens` check is required, also turn on "Require branches to be up to date before merging" for `main`: the check hashes the merge result, so a second UI PR must rebase and refresh before it merges.

If the job reports that committed files are no longer produced, remove them with `git rm`. Review every changed image in the PR: GitHub shows image diffs, and the pictures must show only demo data.

## The web app

The single-page app lives in `web/` (SvelteKit, static output). Node (see `web/.nvmrc`) is needed only to build it: `go build` and `go test` work without it and embed a placeholder page (`serverdock version` prints `ui=placeholder`).

- `make web` installs the pinned dependencies (`npm ci`), runs svelte-check, the colour and contrast check (`web/scripts/contrast-check.mjs`: contrast pairs in every theme, and no literal colours outside the tokens in `app.css`) and the script tests, then builds `web/build` (gzip twins, 260.5 KB JavaScript budget). `web/scripts/size-check.mjs` also fails the build above the JavaScript and CSS baselines in `web/scripts/size-limits.mjs` plus their allowances (plan 0016); raising one needs a written reason and a `footprint` review. `make build` then embeds it (`-tags spa`, `ui=spa`).
- `make dev` runs a throwaway server and Vite over HTTPS (self-signed certificate) at https://localhost:5173, proxying `/api`. The Host allowlist and Origin rule are not loosened; `web/scripts/dev-proxy-check.sh` verifies that.
- `make web-types` regenerates `web/src/lib/api-types.ts` from `docs/api/openapi.json`; CI fails if it is stale.
- npm dependencies are pinned exactly and kept minimal; add one only with a plan that names it.
- TypeScript is pinned to 6.x (SvelteKit's peer). `openapi-typescript` (codegen only, dev) declares a 5.x peer, so `package.json` has an explicit `overrides` entry that lets it use the same TypeScript; every `npm ci` reproduces that. Drop the override when the tool supports 6.
- `npm audit --omit=dev` and `npm audit --audit-level=high` (dev included, since vite and its plugins write the shipped bundle) both run in CI.
- Any future release workflow must build `web/build` itself from the checked-out commit (`npm ci --ignore-scripts && npm run build`). It must never download an artifact by run id or with a token, because a release must not embed a bundle it did not build.
- `make e2e` runs the Playwright + axe suite (`web/e2e`) against `bin/serverdock` (so run `make web build` first; the first time, `cd web && npx playwright install chromium webkit firefox`). It starts the binary on high ports with a temp data directory, does the first run through the API and checks every shell state in eight projects (desktop, phone, 320 px, 200% zoom, dark, reduced motion, forced colours, WebKit). Firefox runs only the proof that xterm.js keeps to the Content-Security-Policy. Zero axe violations and zero CSP violations are required.
- Playwright tests that change state use the `server` and `admin` fixtures (`web/e2e/fixtures.ts`): a fresh binary per test, so back-off counters and the one-time setup token are never shared. They expire or revoke sessions, pending sign-ins and setup tokens by editing the temp database with Node's built-in `node:sqlite`, so no test-only flag exists in the server.
