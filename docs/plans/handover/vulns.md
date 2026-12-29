# Handover: known problems and end of support (plans 0059 and 0061)

Phase 3 is paused. Branch `wip/vulns`, last commit `5cf320d`. It builds and merges into `feat/phase-3a` without a conflict (tried on 2026-12-29).

## State

**Do not merge it as it is.** The points of the first security, systems and accessibility reviews are worked in. The second review stopped early and has four required changes: [vulns-security.md](reviews/vulns-security.md). In short:

1. `requirements.txt` still leaks private names in three cases: a BOM, a last line that ends with `\`, a comment that ends with `\`.
2. A folder that is saved but not deployed counts as what runs, and can close an alert.
3. Two tests pass with broken code.
4. Ubuntu's list can change its form and give no findings without an error.

Its decision about private names: the switch for each app with the plain warning is enough, when point 1 is fixed and the dialog has one more sentence (in the review).

## Tested

`svelte-check`, the web script tests, the browser spec `security-pages` (21, desktop, phone and dark), the touched Go packages.

## Not tested

The child process under the real systemd unit (wanted before a release), a real OSV request, real lists over some days, the whole suites on the last commit.

## Next step

The four required changes with tests, then the "should" points, then the migrations' numbers (they must follow `feat/phase-3a` without a gap), then the pictures `vulnerabilities-list`, `end-of-support-list` and `app-dependencies-list` for the guides.
