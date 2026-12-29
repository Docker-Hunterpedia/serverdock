package hostpanel

import (
	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostssh"
)

// Short names for what this package's files use besides what hostjob exports.
var (
	cut         = hostjob.Cut
	namedParts  = hostjob.NamedParts
	afterUpdate = hostjob.AfterUpdate
	ParseNewKey = hostssh.ParseNewKey
)
