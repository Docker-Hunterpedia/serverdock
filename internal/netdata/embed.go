package netdata

import _ "embed"

// The embedded lists; build/netdata-gen writes them with sources.txt.
var (
	//go:embed hosting.bin
	hostingList string
	//go:embed search.bin
	searchList string
)
