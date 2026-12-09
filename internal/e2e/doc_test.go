// Package e2e holds the install end-to-end scenarios of plan 0009 steps 11a and 11b: the real install.sh, the real
// `serverdock install`, `upgrade` and `uninstall`, the real root wrapper and the real unit, on a real systemd host.
//
// Nothing here runs unless SERVERDOCK_E2E_SYSTEMD=1, so `go test ./...` skips every scenario. A scenario changes the
// whole host (it installs a system service, creates a user, removes /var/lib/serverdock), so it needs a throw-away
// machine: the GitHub runner of .github/workflows/install-e2e.yml, one fresh VM per scenario. It refuses to start on
// a host that already has a ServerDock install, unless SERVERDOCK_E2E_RESET=1 says the host may be wiped.
//
// What the scenarios use:
//   - a release set built from this tree with throwaway test keys (internal/e2e/relset), served on loopback
//     over plain http (the installers allow http to loopback only), reached with --base-url;
//   - the binaries are built with -tags releasetestkeys, which trusts /etc/serverdock-e2e/test-keys.pem (the job
//     writes it) and never a release key;
//   - sudo without a password, Docker, ssh to localhost, age, strace and `script` for the scenarios that need them.
//
// A "scenario" is one TestE2E* function: the workflow gives each its own fresh VM, and the checks that share one
// install are its subtests. The test build of the installer (-tags releasetestkeys) can be cut after any step by
// writing the step's name to /etc/serverdock-e2e/kill-after (cmd/serverdock/installhook_testkeys.go); the names come
// from internal/installsteps. The three scenarios that cut a run after each of them (TestE2EKilledAfterEachStepFresh
// and the two halves of ...Upgrade) cap each install.sh and upgrade run at 5 minutes, so a hang fails its own
// point only, write each point's duration to the summary, and write the transcript after each point.
//
// Environment:
//
//	SERVERDOCK_E2E_SYSTEMD=1          run the scenarios
//	SERVERDOCK_E2E_RELEASE_DIR=DIR    a set made by internal/e2e/mkrelease (default: build one now, which is slow)
//	SERVERDOCK_E2E_LOGS=DIR           where transcripts and journals are written (default: a temporary directory)
//	SERVERDOCK_E2E_RUNNER=NAME        the runner's label, for the baseline of `systemd-analyze security` and the summary
//	SERVERDOCK_E2E_SKIP_CHECKS=a,b    pre-flight checks to skip with install.sh --skip-check (recorded in the audit log)
//	SERVERDOCK_E2E_RESET=1            wipe an existing install before and after each scenario
//	SERVERDOCK_E2E_SUMMARY=FILE       append the footprint numbers (Markdown) here; the workflow passes $GITHUB_STEP_SUMMARY
//
// Run one scenario: go test ./internal/e2e -run '^TestE2EFreshInstallChecks$' -v
package e2e
