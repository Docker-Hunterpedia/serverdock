package netdata

import _ "embed"

// Google's crawler ranges, CC BY 4.0 (see sources.txt and NOTICE); build/netdata-gen writes
// them.
//
//go:embed search.bin
var searchList string
