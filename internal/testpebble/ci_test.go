package testpebble

import (
	"os"
	"path/filepath"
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
		"TestRestartHealsContactDefault", "TestPebbleIssuesOverHTTP01", "TestPebbleIssuesOverTLSALPN01", "TestIssuanceFailureLeavesAppsAndPanelServing",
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
	for _, v := range []string{"PEBBLE_IMAGE: ghcr.io/letsencrypt/pebble@sha256:", "CHALLTESTSRV_IMAGE: ghcr.io/letsencrypt/pebble-challtestsrv@sha256:"} {
		if !strings.Contains(job, v) {
			t.Errorf("the pebble job does not pin %q by digest", v)
		}
	}
	if strings.Contains(job, "pebble:latest") || strings.Contains(job, "pebble:2") {
		t.Error("a floating Pebble tag in the job")
	}
}
