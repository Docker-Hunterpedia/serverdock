# Handover: "Why it failed" (plan 0055, part 1)

Branch `wip/whyfailed`. Phase 3 is paused. Plan: `docs/plans/0055-why-it-failed-and-lost-login.md`.

## State

- Steps S1 to S4 are built. `feat/phase-3a` is merged in (up to v0.2.1 and lost login).
- One thing is missing: the guide picture (see "Open").
- Reviews: code review (not approved, 6 changes), security (1 change) and accessibility (3 changes). All required changes are fixed except the picture. The fixes were **not** re-reviewed.

## What was done

- A failed deploy or build says why in plain words, with links, **Ask your AI**, and on deploys **Raise the limit** or **Deploy again**.
- The rule now (plan D4a): a button only when it surely runs the version that failed. No button for data deploys (new field `changes_data` in `deploys.get`), previews, another saved image or newer upload, an unknown commit or changed branch, and any member on a git app (this departs from the earlier systems review, which gave members a button).
- A limit set by `serverdock.toml` is not raised from the panel. Newer builds that would be cancelled are named as a warning in the dialog. The app is read again after the dialog. A refused deploy puts the old limit back. A failed pre-check says nothing was started.
- All "should" items of the three reviews are also done.
- The demo app `monitoring/grafana` now fails with out of memory, so the guide picture shows a fix button.

## Open

1. **Guide picture.** `docs/guides/images/why-a-deploy-failed-card.webp` is referenced by `docs/guides/why-a-deploy-failed.md` but does not exist. The shot is already listed in `site/scripts/guide-screens.mjs`. Take it (from CI or the guide screens script), check the alt text, and commit it. Do not merge to a release without it.
2. **Re-review** of the fixes. Points to check: data deploys have no button; serverdock.toml limit; newer builds; promotion and other image; previews; the failed pre-check message; the always-present "Copied" status region; the dialog warning that names every build.
3. **Screenshots.** Web files changed, so the `screens` check will report stale. Refresh from the CI artifact (see `CONTRIBUTING.md`).

## Tested

After the last merge:
- `npm run check` (147 unit tests, no type errors), `npm run build` and `make build` (692.9 KB of 800 KB).
- Playwright on desktop, phone-390 and dark: why-failed, deploy-detail*, builds, serverdock-toml, settings-m3b: 538 passed.
- `go test` for internal/deploy, auth, api, jobs, build: passed. `go vet` for deploy, api, jobs, build and `gofmt`: clean.

Before the last merge only:
- Real Docker test `web/e2e/why-failed.docker.spec.ts` (needs a local registry, `SD_TEST_APP_IMAGE`, `E2E_SET=docker`): passed.

## Not tested

- The Docker test again after the last merge.
- Other specs on the last build (previews, people, services, service-detail, moves, moved-restore, overview, versions-disk, ci-deploy, access-stepup): stopped part way, no failure seen until then.
- The full UI suite, all other Docker specs, the whole `go test ./...` after the merge, the site build with the new guide.
- A real screen reader and 200% zoom.

## Next step

Run the Docker test and the full suite, take the picture, have the fixes reviewed, then merge.
