package testpebble

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every test of plan 0006 step 11 is run by the pebble job, and the job pins both images
// by digest (never a floating tag).
func TestPebbleSuiteIsListedInCI(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	ci := string(b)
	i := strings.Index(ci, "\n  pebble:\n")
	if i < 0 {
		t.Fatal("ci.yml has no pebble job")
	}
	job := ci[i+1:]
	if j := strings.Index(job, "\n  bench:"); j > 0 {
		job = job[:j]
	}
	for _, name := range []string{
		"TestPebbleImageIssuesOneCertificate", "TestBackToBackLoadsWithTwoFailingNamesStayWithinBudget", "TestNoEmailWithExistingDefaultAccount",
		"TestRestartHealsContactDefault", "TestContactDefaultFromPebbleIsClassified", "TestEmptyUsersDefaultFolderIsRemovedAtStart", "TestFailingPanelDomainStaysWithinTheBudgetAcrossRestarts", "TestPebbleIssuesOverHTTP01", "TestPebbleIssuesOverTLSALPN01", "TestPebbleIssuesAWildcardOverDNS01", "TestIssuanceFailureLeavesAppsAndPanelServing",
		"TestDeployDuringIssuanceCausesNoLoad", "TestDeployWhilePauseRecordedCausesNoLoad", "TestAddDomainUnderLoadIsOneLoad",
		"TestFailingNameAuthorizationsStayUnderTheLimitAcrossReloadsAndBoot", "TestCertificateSurvivesRestartWithoutReissue",
		"TestRemovedAndReaddedDomainReusesTheStoredCert", "TestTestToProductionServesTheProductionCert", "TestBootWithAFailingDomainServesTheRest",
		"TestPanelDomainServedWithDockerDown", "TestBaseConfigFailureFallsBackToPanelOnly", "TestIssuanceOverIPv6Only",
		"TestIPPanelAnswersAgainWhenTheDomainCertExpires", "TestKeepIPFlagKeepsTheIPPanel", "TestHSTSHeaderOnTheRealPanelDomain",
		"TestCertFailureShowsInNeedsAttention", "TestUploadedCertServedAndReplacedUnderLoad", "TestKill9DuringIssuanceThenRestart",
		"TestKill9WhilePausedStaysPaused", "TestDockerRestartKeepsDomainsServing", "TestConcurrentCertStatusDuringLoadsIsRaceFree",
		"TestIssuancePeaks", "TestIdleCPUWithTenFailingNames", "TestLagAtFiftyFailingNames",
	} {
		if !strings.Contains(job, name) {
			t.Errorf("the pebble CI job does not run %s", name)
		}
	}
	// Both images are named by a full digest and by nothing else: "@sha256:" and 64 hex
	// characters, and no ":tag" on them anywhere in the job.
	for _, env := range []string{"PEBBLE_IMAGE", "CHALLTESTSRV_IMAGE"} {
		m := regexp.MustCompile(`(?m)^\s+` + env + `: (\S+)$`).FindStringSubmatch(job)
		if m == nil {
			t.Errorf("the pebble job does not set %s", env)
			continue
		}
		if !digestRef.MatchString(m[1]) {
			t.Errorf("%s = %q is not a digest reference", env, m[1])
		}
	}
	for _, line := range strings.Split(job, "\n") {
		if strings.Contains(line, "ghcr.io/letsencrypt/pebble") && !digestRef.MatchString(strings.TrimSpace(line[strings.Index(line, "ghcr.io"):])) && !strings.HasPrefix(strings.TrimSpace(line), "#") {
			t.Errorf("an image reference that is not a digest: %q", strings.TrimSpace(line))
		}
	}
	if strings.Contains(job, "SD_PEBBLE_REQUIRED") == false {
		t.Error("the pebble job does not set SD_PEBBLE_REQUIRED (a skipped test would pass the job)")
	}
	if strings.Contains(job, "pebble:latest") || strings.Contains(job, "pebble:2") {
		t.Error("a floating Pebble tag in the job")
	}
}

var digestRef = regexp.MustCompile(`^ghcr\.io/letsencrypt/pebble(-challtestsrv)?@sha256:[0-9a-f]{64}$`)
