# Contributing to ServerDock

Thanks for your interest. The latest release is **v0.3.0**. It brought server care without SSH, a firewall, a project page, shared variables and networks. See the [roadmap](docs/roadmap.md).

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

There are two kinds of run of `ci.yml`.

**A short run** is what a pull request and a push to `main` get. It runs only what the change needs (`.github/scripts/ci-scope.sh` decides):

| You changed | A short run |
|---|---|
| Docs, Markdown or `site/` only | Builds nothing; the required checks pass without building |
| `web/` (not `web/dist/`) | The web app (`web`): types, checks and the build with its size limits |
| Go, module, workflow, CI-script or bench files, `docs/security.md`, `docs/security-unattended.md`, `docs/compose-support.md`, `docs/api/`, `web/dist/`, `web/.nvmrc`, `web/package.json` or `web/vite.config.ts` | `lint`, the Go tests without the race detector (three parts) and `web` |

A short run has no browser test and builds no binary. `build (amd64)`, `build (arm64)` and `bench-gate` are required checks, so they still report, in a few seconds.

**A full run** is every job of `ci.yml`: a short run's jobs, the Go tests with the lock-order checker (`testhooks`), the install scripts in `debian:12` and `ubuntu:24.04` containers, the Compose suite against Docker, the browser tests in Chromium (the desktop layout, axe over every page at 390 px and in dark mode, and the real Docker flows on the desktop) and the build for amd64 and arm64. It happens on a push to a release branch (`release/**`), by hand (Actions, "Run workflow") and on a pull request with the label `ci:full` (add it, then push or re-run the workflow). It should take about 10 minutes. Nothing of `ci.yml` or `install-e2e.yml` runs on a schedule.

The **install end-to-end** workflow (`install-e2e.yml`, plan 0009 steps 11a and 11b) installs, upgrades, restores and uninstalls the real service on fresh ubuntu-24.04 amd64 runner VMs, one VM per scenario, from a release directory signed with a throwaway key made in the job. It runs on pushes to `release/**`, by hand, and on pull requests labelled `ci:full`; adding another label starts nothing, and while `ci:full` stays on, every push to the pull request starts it again (take the label off to stop that). A run is 10 jobs (one build and 9 scenarios); it is not a required check. The scenarios are `internal/e2e` and skip unless `SERVERDOCK_E2E_SYSTEMD=1`; they change the whole host, so run them only on a throw-away VM (`go run ./internal/e2e/mkrelease --out DIR`, then `SERVERDOCK_E2E_SYSTEMD=1 SERVERDOCK_E2E_RELEASE_DIR=DIR go test ./internal/e2e -run '^TestE2EFreshInstallChecks$' -v`; the package comment lists the rest).

A green short run does not show that the browser or install tests pass, or that the arm64 binary builds. Add `ci:full` to a pull request before you merge it when it is large, when it changes anything that drives Docker (deploys, builds, databases, backups, volumes, moves, agents, the proxy) or the install and upgrade path, and always for a release pull request.

### What no automatic run covers

No run of CI, short or full, does any of this. The test code is in the repository; run by hand what your change touches.

- **The race detector.** `go test -race ./...`
- **The real-Docker integration tests**, the `kill -9` suites, the database engines and their upgrades, moves between servers, remote agents and previews. On a throw-away machine with Docker: `go test -tags integration -run '^TestKillNine' ./cmd/serverdock`, or `go test -tags integration ./internal/deploy` and so on for the package you changed. A test that cannot run skips and names the variable or image it needs, so read the output with `-v`. `.github/workflows/templates.yml` shows how to set up the local registries and Pebble.
- **Certificates against Pebble**, the Go tests and `web/e2e/domains.pebble.spec.ts` (see `internal/testpebble`).
- **Idle memory and CPU.** `bench/run.sh`.
- **Safari (WebKit), Firefox and the other screen sizes**: `cd web && npx playwright test --project=webkit` (or `phone-320`, `zoom-200`, `reduced-motion`, `forced-colors`, `firefox`, `docker-phone`; without `--project` it runs all).
- **Other Ubuntu and Debian versions, arm64 installs**, and the install scenarios that `install-e2e.yml` does not list.
- **The slow parts of SSH protection** (about half an hour: the timer that goes back, a killed helper, a full disk, several changes in a row), on a throw-away system: `SERVERDOCK_E2E_SYSTEMD=1 go test ./internal/e2e -run '^TestE2EHostSSH$' -v -timeout 50m`. CI runs its short parts.
- **Docker 25, Docker 27 and Docker release candidates.** CI uses the Docker the runner ships.

The public website has its own workflow, `site.yml`, outside `ci.yml`: it runs on a push to `main` that changes the site, published docs or templates, and by hand. It builds, checks the build (`site/scripts/gates.mjs`) and deploys. It does not run on pull requests (see [The public website](#the-public-website)). The templates workflow (`templates.yml`) does not run on pull requests; it runs nightly, on `release/**` and by hand. The `reproducible` workflow does not run on pull requests.

## Release checklist

The maintainer ticks these in the release pull request. CI cannot do them.

- [ ] **A full green run.** `ci.yml` and `install-e2e.yml` are green with `ci:full` (every job) on the commit that is released: the runs of the last push to the release branch, "Run workflow" runs on that commit, or the runs of the release pull request with the label `ci:full`.
- [ ] **Run by hand what the change touches.** Everything under [What no automatic run covers](#what-no-automatic-run-covers) that the release's changes touch was run, and the release pull request says what was run, where, and what was not.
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
- [ ] **Release numbers:** S2, S4 (median of at least 3), VmHWM as a watch figure, binary (40 MB gzip at most, ADR 0064; see architecture.md, Footprint budget), SPA.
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

## The public website

The website lives in `site/` (Astro, static). CI does not check it on pull requests, so check it yourself before you merge a change to `site/`, `templates/` or a published doc:

```sh
cd site
npm ci --ignore-scripts
npm run check && npm run build && npm run gates
npm test            # Playwright + axe over every page, desktop and phone, about a minute
npm run dev         # http://127.0.0.1:4321
```

The first time, run `npx playwright install chromium` as well.

Its screenshots show the real dashboard with demo data, in `site/public/screens/`. When the UI changes, start a demo dashboard and run `npm run screens -- http://localhost:5190` with its address. Look at every changed picture: they must show only demo data.

The pages may load one script, `site/public/site.js` (copy buttons, tabs and the template filter, at most 2 KB), and everything must work without it. No inline code, no third-party requests, no cookies.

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
