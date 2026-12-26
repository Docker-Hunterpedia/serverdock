package previews

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// The names of a preview (plan 0045, "What is in a preview" and "Addresses").

// projectName is <base>-pr-<number>, at most 30 characters: a longer base is cut and gets
// its project's id, so that two cut names differ.
func projectName(base string, baseID int64, number int) string {
	tail := "-pr-" + strconv.Itoa(number)
	if len(base)+len(tail) <= 30 {
		return base + tail
	}
	tail = fmt.Sprintf("-%d%s", baseID, tail)
	return strings.TrimRight(base[:max(30-len(tail), 1)], "-") + tail
}

// addressName is pr-<number>-<service>-<base> under domain; a label past 63 characters is
// cut and ends in a short hash of the whole.
func addressName(number int, service, base, domain string) string {
	label := fmt.Sprintf("pr-%d-%s-%s", number, service, base)
	if len(label) > 63 {
		sum := sha256.Sum256([]byte(label))
		label = strings.TrimRight(label[:56], "-") + "-" + hex.EncodeToString(sum[:3])
	}
	return label + "." + domain
}
