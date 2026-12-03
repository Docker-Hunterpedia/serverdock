#!/bin/sh
# Runs each spike test in its own process (Caddy and certmagic keep process-wide
# state, so tests must not share one). Needs PEBBLE_BIN, CHALLTESTSRV_BIN and
# PEBBLE_CERTS (see README.md). Output goes to $OUT (default: results.txt).
set -u
cd "$(dirname "$0")/../.." || exit 1
OUT=${OUT:-spike/m4a/results.txt}
: > "$OUT"
for t in TestV2V5V8V13 TestV3HTTP01AnsweredOnHTTPSServer TestV4TLSALPN TestV5BadInputsAtLoad \
  TestEmailPlaceholderIsExpanded TestV6V19ReloadsWithAFailingName TestV7AllMatchingCertificatesRace \
  TestV8EmitIsSynchronousAndErrorsClassify TestV10Goroutines TestV11ManagerWithDeny TestV12SourceSwitch \
  TestV15OneServerOneReverseProxy TestV16ShortValidityRenewal TestV17WildcardListenerDualStack \
  TestV20IssuanceConcurrency TestNoEmailTwoNamesFreshStorage TestNoEmailTwoFailingNamesFreshStorage TestEventsViaConfigControl \
  TestEventsSubscribedInProvisionHaveNoRace; do
  race=-race
  [ "$t" = TestV20IssuanceConcurrency ] && race=   # memory numbers without the race detector
  echo "=== $t ($race)" >> "$OUT"
  go test -tags m4aspike $race ./spike/m4a -run "^$t\$" -v -count=1 -timeout 5m 2>&1 \
    | grep -v '^{"level":"\(warn\|info\|error\)"' | cut -c1-400 >> "$OUT"
done
