package edgepolicy

// What guard_read says about the guard (plan 0040, track 40-C). Addresses are in here, so the
// hub shows it to admins only.

// The reasons the guard counts, refuses and logs a request by.
const (
	ReasonCloudflareOnly = "cf_only"
	ReasonBlock          = "block"
	ReasonOnly           = "only"
	ReasonCountry        = "country_unchecked" // the lookup failed for "only these countries"
	ReasonBanned         = "banned"
	ReasonSlowed         = "slowed"
	ReasonProbe          = "probe"
	ReasonSensitive      = "sensitive"
	ReasonLimit          = "limit"
	ReasonAppLimit       = "app_limit"
	ReasonCheck          = "check"
	ReasonBan            = "ban" // a ban that was made, or in watch would have been
	ReasonError          = "guard_error"
)

// The ban reasons.
const (
	BanProbes   = "probes"
	BanMissing  = "missing_pages"
	BanSlowScan = "slow_scan"
)

// Ban is one ban or slowing. Domain "" is the whole app, ":port" its public port.
type Ban struct {
	BanKey
	Reason  string `json:"reason"`
	PerMin  int    `json:"per_min,omitempty"` // 0: refused; else slowed to this
	First   int64  `json:"first"`             // unix seconds: the first ban of this run
	Since   int64  `json:"since"`
	Until   int64  `json:"until"`
	Strikes int    `json:"strikes"`
	Hits    int64  `json:"hits"` // requests since the ban: "still trying"
	Last    int64  `json:"last,omitempty"`
}

// AppGuard is the guard's counters and words about one app since the agent started.
type AppGuard struct {
	Service int64 `json:"service"`
	// Refused counts by reason; Watched what rules and detections in watch would have done.
	Refused map[string]int64 `json:"refused,omitempty"`
	Watched map[string]int64 `json:"watched,omitempty"`
	// Missing names the data a rule needs that this server does not have: country, tor,
	// hosting.
	Missing []string `json:"missing,omitempty"`
	// Partly: visitors whose address cannot be proved (unmarked Cloudflare, unknown, or this
	// machine's network) were seen in the last 10 minutes.
	Partly      bool  `json:"partly,omitempty"`
	BansFull    bool  `json:"bans_full,omitempty"`
	SigninUntil int64 `json:"signin_until,omitempty"` // distributed sign-in abuse: the check until then
}

// RangeSuggestion is "Block this range?": 4 bans in one /24 or /48 within an hour.
type RangeSuggestion struct {
	Service int64  `json:"service"`
	Range   string `json:"range"`
	Bans    int    `json:"bans"`
	Search  bool   `json:"search_engine,omitempty"` // a search engine is in it (/24 only)
}

// NetData is what one kind of network data is on the server: "" is none.
type NetData struct {
	Country string `json:"country,omitempty"`
	Tor     string `json:"tor,omitempty"`
	Hosting string `json:"hosting,omitempty"`
}
