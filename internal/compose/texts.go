package compose

import (
	"encoding/json"
	"errors"
	"strings"
)

// RecordTexts lists every text of a sealed compose_stacks.applied, opened, as it could show up
// elsewhere: a variable's value without the mark in front of it, a command, an entrypoint and a
// health check by their arguments. The support bundle looks for them in the journal.
func RecordTexts(pt []byte) ([]string, error) {
	var doc appliedDoc
	if json.Unmarshal(pt, &doc) != nil || doc.V != appliedVersion {
		return nil, errors.New("a sealed Compose state was not understood")
	}
	var out []string
	for _, a := range doc.Services {
		if a == nil {
			continue
		}
		for key, v := range a.Vals {
			switch {
			case v == "":
			case strings.HasPrefix(key, sEnv):
				value, _ := splitEnv(v)
				out = append(out, value)
			case key == sCommand || key == sEntrypoint:
				out = append(out, valueArgv(v)...)
			case key == sCheck:
				h := valueCheck(v)
				out = append(out, h.Shell)
				out = append(out, h.Command...)
			default:
				out = append(out, v)
			}
		}
	}
	return out, nil
}
