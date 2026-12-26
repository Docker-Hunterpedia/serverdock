package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The M10b kill matrix (plan 0036 D6): the agent is SIGKILLed at a stage boundary of a remote
// deploy while the hub goes on. The table is untagged so the listing tests below run in
// every PR; remote_killnine_integration_test.go (integration) runs it.

// Outcome classes of a row. The exact reason and app_safe of the PR rows are in the plan's D6 table;
// the other rows are classed, not pinned to a reason: the class says what must hold after the job.
const (
	// m10bOffline: the agent is still down when the 15 s retry runs: failed, server_offline, app_safe unknown.
	m10bOffline = "offline"
	// m10bRetried: the agent is back and synced when the retry runs: attempt 1 server_disconnected, attempt 2 succeeded.
	m10bRetried = "retried"
	// m10bFailedPre: failed before the switch (blue-green, or stop-first before its gap): server_disconnected or server_offline.
	m10bFailedPre = "failed-pre"
	// m10bFailedGap: failed in or after the stop-first gap: app_safe no, attention previous_down (or versions kept).
	m10bFailedGap = "failed-gap"
	// m10bSucceeded: the commit is database-only, so the deploy succeeded; what needed the agent is left to the sync.
	m10bSucceeded = "succeeded"
	// m10bSucceededWarn: as m10bSucceeded, with the warning that the previous container could not be stopped (the
	// agent had confirmed the switch's routes before it died, and the commit sends them no more).
	m10bSucceededWarn = "succeeded-warn"
)

type m10bRow struct {
	Strategy string // blue_green or stop_first
	Name     string // the subtest name: the pause point, or "pull:before-fast"
	Point    string // the pause point
	PR       bool   // runs in every PR (the other rows run in integration-m10b-full)
	Class    string
}

var m10bMatrix = []m10bRow{
	// blue-green: 11 rows
	{"blue_green", "pull:before", "pull:before", true, m10bOffline},
	{"blue_green", "pull:before-fast", "pull:before", true, m10bRetried},
	{"blue_green", "check:before", "check:before", false, m10bFailedPre},
	{"blue_green", "start:before", "start:before", false, m10bFailedPre},
	{"blue_green", "health:before", "health:before", true, m10bFailedPre},
	{"blue_green", "switch:before", "switch:before", true, m10bFailedPre},
	{"blue_green", "switch:after", "switch:after", true, m10bSucceededWarn},
	{"blue_green", "commit:before", "commit:before", false, m10bSucceeded},
	{"blue_green", "commit:after", "commit:after", true, m10bSucceeded},
	{"blue_green", "drain:before", "drain:before", false, m10bSucceeded},
	{"blue_green", "stop_old:before", "stop_old:before", false, m10bSucceeded},
	// stop-first: 12 rows
	{"stop_first", "pull:before", "pull:before", false, m10bFailedPre},
	{"stop_first", "check:before", "check:before", false, m10bFailedPre},
	{"stop_first", "maintenance:before", "maintenance:before", false, m10bFailedPre},
	{"stop_first", "stop_old_first:before", "stop_old_first:before", false, m10bFailedPre},
	{"stop_first", "stop_old_first:after", "stop_old_first:after", true, m10bFailedGap},
	{"stop_first", "start:before", "start:before", false, m10bFailedGap},
	{"stop_first", "start:after", "start:after", false, m10bFailedGap},
	{"stop_first", "health:before", "health:before", true, m10bFailedGap},
	{"stop_first", "switch:before", "switch:before", false, m10bFailedGap},
	{"stop_first", "commit:before", "commit:before", false, m10bSucceeded},
	{"stop_first", "commit:after", "commit:after", true, m10bSucceeded},
	{"stop_first", "stop_old:before", "stop_old:before", false, m10bSucceeded},
}

// m10bExcluded are the pause points with no row of their own, each with its reason. A reason of the form
// "the same state as X" holds because no op runs between the two points (checked against the code when
// the list was made); if one stops holding, add a row instead.
var m10bExcluded = []struct{ Strategy, Point, Reason string }{
	{"both", "upload_claim:before", "not a stage of a deploy: a request on the control plane, plan 0044; TestKillNineDuringAnUpload kills there"},
	{"both", "pull:after", "the same state as check:before (rundeploy.go, adjacent)"},
	{"both", "check:after", "the same state as the next point (maintenance:before for stop-first, start:before for blue-green); no op between them"},
	{"stop_first", "maintenance:after", "the same state as stop_old_first:before (adjacent)"},
	{"blue_green", "start:after", "the same state as health:before (adjacent); stop-first has its own start:after row"},
	{"both", "health:after", "the same state as switch:before (nothing between them)"},
	{"stop_first", "switch:after", "the same database-only commit path as blue_green switch:after; the stop-first gap has its own rows"},
	{"both", "drain:after", "the same state as stop_old:before"},
	{"both", "stop_old:after", "after the job's last op: only the job's end and the post-job resync remain, which the deploy test covers"},
	{"blue_green", "maintenance:before", "not reached by blue-green"},
	{"blue_green", "maintenance:after", "not reached by blue-green"},
	{"blue_green", "stop_old_first:before", "not reached by blue-green"},
	{"blue_green", "stop_old_first:after", "not reached by blue-green"},
	// Plan 0037: reached only by an app that has a command around its deploys. A command waits in the
	// agent like a pull does, and its own tests cover a lost connection and an interrupted run.
	{"both", "before_deploy:before", "the same state as check:after: nothing was started or stopped yet"},
	{"both", "before_deploy:after", "the same state as the next point (maintenance:before or start:before); no op between them"},
	{"both", "data_commit:after", "only a deploy that switches a database's data reaches it, on the control plane's own server; TestIntegrationUpgradeKillNine kills there"},
	{"both", "after_deploy:before", "after the commit: whatever happens is a warning on a deploy that succeeded"},
	{"both", "after_deploy:after", "after the job's last op, as stop_old:after"},
	// Plan 0043: only a static site's deploy publishes files. It has its own run with the
	// real binary (TestKillNineStaticSite).
	{"both", "extract:before", "reached only by a static site: TestKillNineStaticSite"},
	{"both", "extract:after", "reached only by a static site: TestKillNineStaticSite"},
	// Plan 0046: only a move reaches these; its own kill tests (move_killnine_integration_test.go) pause and kill there.
	{"both", "move_held:after", "reached only by a move: TestIntegrationMoveKillNine kills there"},
	{"both", "move_stopped:before", "reached only by a move: TestIntegrationMoveKillNine kills there"},
	{"both", "move_stopped:after", "reached only by a move: TestIntegrationMoveKillNine kills there"},
	{"both", "move_dns:before", "reached only by a move: TestIntegrationMoveKillNineDomains kills there"},
	{"stop_first", "drain:before", "not reached by stop-first (as in stopFirstKillStages); if the code reaches it, add a row"},
}

func m10bPRRows() (n int) {
	for _, r := range m10bMatrix {
		if r.PR {
			n++
		}
	}
	return n
}

// TestM10bMatrixCoversEveryPausePoint: every pausePoint("...") name of internal/deploy has a matrix row or an
// exclusion with its reason, for both strategies; a new name with neither fails; the table has exactly the
// 23 rows of the plan, 9 of them in every PR.
func TestM10bMatrixCoversEveryPausePoint(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "deploy", "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no deploy sources: %v", err)
	}
	re := regexp.MustCompile(`pausePoint\("([a-z_]+:(?:before|after))"\)`)
	names := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			names[m[1]] = true
		}
	}
	if len(names) < 20 {
		t.Fatalf("found only %d pause points: %v", len(names), names)
	}
	row := map[string]bool{}
	for _, r := range m10bMatrix {
		if row[r.Strategy+"/"+r.Name] {
			t.Errorf("duplicate row %s/%s", r.Strategy, r.Name)
		}
		row[r.Strategy+"/"+r.Point+"|"+r.Name] = true
		row[r.Strategy+"/"+r.Name] = true
		if !names[r.Point] {
			t.Errorf("row %s/%s names a pause point that does not exist: %s", r.Strategy, r.Name, r.Point)
		}
	}
	excl := map[string]string{}
	for _, e := range m10bExcluded {
		if e.Reason == "" {
			t.Errorf("exclusion %s %s has no reason", e.Strategy, e.Point)
		}
		if !names[e.Point] {
			t.Errorf("exclusion %s %s names a pause point that does not exist", e.Strategy, e.Point)
		}
		for _, s := range []string{"blue_green", "stop_first"} {
			if e.Strategy == "both" || e.Strategy == s {
				if _, dup := excl[s+"/"+e.Point]; dup {
					t.Errorf("exclusion %s/%s is listed twice", s, e.Point)
				}
				excl[s+"/"+e.Point] = e.Reason
				if row[s+"/"+e.Point] {
					t.Errorf("%s/%s has a row and an exclusion", s, e.Point)
				}
			}
		}
	}
	var sorted []string
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	for _, n := range sorted {
		for _, s := range []string{"blue_green", "stop_first"} {
			if !row[s+"/"+n] && excl[s+"/"+n] == "" {
				t.Errorf("pause point %s of %s has neither a matrix row nor an exclusion (add one in cmd/serverdock/m10b_matrix_test.go)", n, s)
			}
		}
	}
	if len(m10bMatrix) != 23 {
		t.Errorf("the matrix has %d rows, the plan says 23", len(m10bMatrix))
	}
	if m10bPRRows() != 9 {
		t.Errorf("%d PR rows, the plan says 9", m10bPRRows())
	}
}

var m10bTests = []string{
	"TestIntegrationRemoteDeployAndDomain", "TestIntegrationAgentKillNineMatrix", "TestIntegrationRemoteServesWithoutHub",
	"TestIntegrationTwoInstancesOnOneHost", "TestIntegrationRevokeStopsTheNextOp", "TestIntegrationRemoteVolumes",
}

// ciJob returns the text of one job of ci.yml: from its header to the next job's.
func ciJob(t *testing.T, ci, name string) string {
	t.Helper()
	i := strings.Index(ci, "\n  "+name+":\n")
	if i < 0 {
		t.Fatalf("ci.yml has no job %s", name)
	}
	rest := ci[i+1:]
	if j := regexp.MustCompile(`\n  [a-z][a-z0-9-]*:\n`).FindStringIndex(rest[1:]); j != nil {
		rest = rest[:j[0]+1]
	}
	return rest
}

// TestM10bSuiteIsListedInCI: the CI jobs run the six tests by name with -v, require their prerequisites, check
// the PASS lines (no skip, no fail, the exact row count), keep the images digest-pinned, and set no test hook.
func TestM10bSuiteIsListedInCI(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	ci := string(b)
	if strings.Contains(ci, "SERVERDOCK_TESTHOOK_") {
		t.Error("ci.yml names a SERVERDOCK_TESTHOOK_ variable: the tests pass hooks to their own children only")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", ".github", "scripts", "m10b-check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- PASS: $name ", "--- (SKIP|FAIL)", "M10B MATRIX rows=$rows passed=$rows", "TestIntegrationAgentKillNineMatrix/", "GITHUB_STEP_SUMMARY"} {
		if !strings.Contains(string(script), want) {
			t.Errorf("m10b-check.sh lacks %q", want)
		}
	}
	digest := regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	pinned := func(job, block, env string) {
		m := regexp.MustCompile(`(?m)^\s+` + env + `: (\S+)$`).FindStringSubmatch(block)
		if m == nil || !digest.MatchString(m[1]) {
			t.Errorf("%s: %s is not set to a digest reference", job, env)
		}
	}
	checkLine := func(job, block, rows string, names []string) {
		want := ".github/scripts/m10b-check.sh m10b.log " + rows + " " + strings.Join(names, " ")
		if !strings.Contains(block, want) {
			t.Errorf("%s lacks the check %q", job, want)
		}
	}
	runRE := "TestIntegration(RemoteDeployAndDomain|AgentKillNineMatrix|RemoteServesWithoutHub|TwoInstancesOnOneHost|RevokeStopsTheNextOp|RemoteVolumes)"
	for _, job := range []string{"integration", "integration-rc"} {
		block := ciJob(t, ci, job)
		for _, want := range []string{"-run '^" + runRE + "$'", "go test -race -tags integration", " -v", `SD_M10B_REQUIRED: "1"`, `SD_PEBBLE_REQUIRED: "1"`, "tee m10b.log", "SD_TEST_REMOTE_APP_IMAGE"} {
			if !strings.Contains(block, want) {
				t.Errorf("%s lacks %q", job, want)
			}
		}
		checkLine(job, block, strconv.Itoa(m10bPRRows()), m10bTests)
		if strings.Contains(block, "SD_M10B_FULL") {
			t.Errorf("%s sets SD_M10B_FULL: the PR run is 9 rows", job)
		}
		i, j := strings.Index(block, "the M10b remote integration tests (plan 0036)"), strings.Index(block, "Docker daemon restart (TestDaemonRestartKeepsRoutesCorrect)")
		if i < 0 || j < 0 || i > j {
			t.Errorf("%s: the M10b step must come before the Docker-restart step (last)", job)
		}
		for _, env := range []string{"REGISTRY_IMAGE", "PEBBLE_IMAGE", "CHALLTESTSRV_IMAGE"} {
			pinned(job, block, env)
		}
	}
	// 50 for the M10b suite (plan 0036), and 15 for the volume, worker and backup tests added since.
	if m := regexp.MustCompile(`(?m)^    timeout-minutes: (\d+)`).FindStringSubmatch(ciJob(t, ci, "integration")); m == nil || m[1] != "65" {
		t.Errorf("the integration job's timeout is not 65 minutes: %v", m)
	}
	full := ciJob(t, ci, "integration-m10b-full")
	if m := regexp.MustCompile(`(?m)^    if: (.*)$`).FindStringSubmatch(full); m == nil ||
		!strings.Contains(m[1], "schedule") || !strings.Contains(m[1], "workflow_dispatch") || strings.Contains(m[1], "pull_request") {
		t.Errorf("integration-m10b-full must run only on schedule and workflow_dispatch: %v", m)
	}
	for _, want := range []string{"needs: [changes]", `SD_M10B_FULL: "1"`, `SD_M10B_REQUIRED: "1"`, `SD_PEBBLE_REQUIRED: "1"`, "-run '^TestIntegrationAgentKillNineMatrix$'", " -v", "tee m10b.log", "timeout-minutes: 30", "-timeout 20m"} {
		if !strings.Contains(full, want) {
			t.Errorf("integration-m10b-full lacks %q", want)
		}
	}
	checkLine("integration-m10b-full", full, strconv.Itoa(len(m10bMatrix)), []string{"TestIntegrationAgentKillNineMatrix"})
	for _, env := range []string{"REGISTRY_IMAGE", "PEBBLE_IMAGE", "CHALLTESTSRV_IMAGE"} {
		pinned("integration-m10b-full", full, env)
	}
}

// renewalTests are the real-program tests of certificate renewal and re-key (plan 0046 E1 to E5).
var renewalTests = []string{
	"TestIntegrationAgentRenews", "TestIntegrationRenewKillNine", "TestIntegrationRenewHubRestored",
	"TestIntegrationTwoAgentsOneIdentity", "TestIntegrationRekeyResumeRealProgram",
}

// TestRenewalSuiteIsListedInCI: the integration job runs the five by name, requires their
// prerequisites and checks a PASS line for each, between the M10b check and the daemon restart.
func TestRenewalSuiteIsListedInCI(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	block := ciJob(t, string(b), "integration")
	const title = "- name: the certificate renewal and re-key tests (plan 0046)"
	i := strings.Index(block, title)
	after, before := strings.Index(block, "the M10b tests passed (not skipped)"), strings.Index(block, "Docker daemon restart (TestDaemonRestartKeepsRoutesCorrect)")
	if i < 0 || after < 0 || before < 0 || i < after || i > before {
		t.Fatalf("the step is missing or out of place (M10b check %d, step %d, daemon restart %d)", after, i, before)
	}
	step := block[i+len(title):]
	if j := strings.Index(step, "\n      - "); j >= 0 {
		step = step[:j]
	}
	for _, want := range []string{
		`SD_M10B_REQUIRED: "1"`, `SD_PEBBLE_REQUIRED: "1"`, `PEBBLE_VA_NOSLEEP: "1"`, `PEBBLE_WFE_NONCEREJECT: "0"`,
		"go test -race -tags integration", " -v", "-timeout 20m", "tee renewal.log", `status="${PIPESTATUS[0]}"`, `exit "$status"`,
		"-run '^TestIntegration(AgentRenews|RenewKillNine|RenewHubRestored|TwoAgentsOneIdentity|RekeyResumeRealProgram)$'",
		".github/scripts/pass-check.sh renewal.log " + strings.Join(renewalTests, " "),
	} {
		if !strings.Contains(step, want) {
			t.Errorf("the step lacks %q", want)
		}
	}
	rest := block[i:before]
	for _, want := range []string{"- name: upload the renewal log", "if: always()", "name: renewal-log", "path: renewal.log"} {
		if !strings.Contains(rest, want) {
			t.Errorf("the log of the step is not uploaded: %q is missing", want)
		}
	}
}

// TestPassCheckScript: a run counts only when each named test passed and nothing was skipped.
func TestPassCheckScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	const one, two = "--- PASS: TestOne (1.00s)\n", "--- PASS: TestTwo (2.00s)\n"
	for name, c := range map[string]struct {
		log   string
		names []string
		ok    bool
	}{
		"both passed":        {one + two + "PASS\n", []string{"TestOne", "TestTwo"}, true},
		"one did not run":    {one + "PASS\n", []string{"TestOne", "TestTwo"}, false},
		"a skip":             {one + "--- SKIP: TestTwo (0.00s)\n", []string{"TestOne", "TestTwo"}, false},
		"a skipped subtest":  {one + "    --- SKIP: TestOne/x (0.00s)\n", []string{"TestOne"}, false},
		"another test fails": {one + "--- FAIL: TestTwo (0.00s)\n", []string{"TestOne"}, false},
		"only a longer name": {"--- PASS: TestOneMore (1.00s)\n", []string{"TestOne"}, false},
		"no names":           {one, nil, false},
		"an empty log":       {"", []string{"TestOne"}, false},
	} {
		log := filepath.Join(t.TempDir(), "test.log")
		if err := os.WriteFile(log, []byte(c.log), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(filepath.Join("..", "..", ".github", "scripts", "pass-check.sh"), append([]string{log}, c.names...)...)
		cmd.Env = append(os.Environ(), "GITHUB_STEP_SUMMARY=")
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok {
			t.Errorf("%s: ok %v (%v), want %v:\n%s", name, err == nil, err, c.ok, out)
		}
	}
}
