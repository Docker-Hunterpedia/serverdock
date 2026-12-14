//go:build !linux

package hostupdate

import (
	"os"
	"time"
)

func fileCTime(*os.File) time.Time { return time.Time{} }
