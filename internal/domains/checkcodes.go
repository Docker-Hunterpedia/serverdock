package domains

// Why a certificate order failed when Let's Encrypt gave no reason (plan 0041): the DNS
// record of a DNS-01 check was not made, or the order never got that far.
const (
	CodeDNSToken   = "dns_token"
	CodeDNSAPIDown = "dns_api_down"
	CodeDNSHubAway = "dns_hub_away"
	CodeDNSHold    = "dns_hold"
	CodeDNSRefused = "dns_refused"
	CodeDNSPort53  = "dns_port53"
	CodeDNSNotSeen = "dns_not_seen"
	CodeDNSCNAME   = "dns_cname"
	CodeDNSLimit   = "dns_limit" // the hub's limits for one server, not a refusal of the name
)

const checkProblemPrefix = "urn:serverdock:"

// CheckError is why the record of a DNS check was not made: one of the dns_* codes.
type CheckError struct {
	Code string
	Err  error
}

func (e *CheckError) Error() string { return e.Err.Error() }

func (e *CheckError) Unwrap() error { return e.Err }

// IsDNSCheckCode reports whether code is about the DNS check itself. Such a failure never
// reached Let's Encrypt, so it does not count against its limits.
func IsDNSCheckCode(code string) bool {
	switch code {
	case CodeDNSFailed, CodeDNSToken, CodeDNSAPIDown, CodeDNSHubAway, CodeDNSHold, CodeDNSRefused, CodeDNSPort53, CodeDNSNotSeen, CodeDNSCNAME, CodeDNSLimit:
		return true
	}
	return false
}

// CheckProblemType is the problem type a certificate event carries for a dns_* code.
func CheckProblemType(code string) string { return checkProblemPrefix + code }

// KnownFailCode reports whether code is one a server may report for a failed order. A
// server's word is never shown otherwise.
func KnownFailCode(code string) bool {
	switch code {
	case CodeConnection, CodeUnauthorized, CodeDNS, CodeRateLimited, CodeRejected, CodeContactDefault, CodeIdentifierPause, CodeOther:
		return true
	}
	return IsDNSCheckCode(code)
}
