package dockerapi

import (
	"slices"
	"strings"
	"testing"
)

// The answers below are Docker's own (29.10.1 with the containerd store, 25.0.5 with the
// older one), all with status 200.
func TestReadLoad(t *testing.T) {
	const ref = "serverdock.invalid/s45:b90"
	line := func(s string) string { return `{"stream":"` + s + `\n"}` + "\n" }
	loaded := line("Loaded image: " + ref)
	for name, body := range map[string]string{
		"a good load": loaded,
		"the older store moves a name": line("The image "+ref+" already exists, renaming the old one with ID sha256:"+
			strings.Repeat("0a", 32)+" to empty string") + loaded,
	} {
		out, err := readLoad(strings.NewReader(body))
		if err != nil || !slices.Equal(out.Names, []string{ref}) {
			t.Errorf("%s: %q %v", name, out.Names, err)
		}
	}
	for name, body := range map[string]string{
		"a failed unpack":        loaded + line(`Error unpacking image `+ref+`: apply layer error: wrong diff id calculated on extraction`),
		"an error field":         `{"errorDetail":{"message":"invalid diffID for layer 0"},"error":"invalid diffID for layer 0"}`,
		"only the detail":        loaded + `{"errorDetail":{"message":"no space left on device"}}`,
		"another line":           loaded + line("something new"),
		"a line that is no JSON": loaded + "Error unpacking\n",
		"a line cut off":         loaded + `{"stream":"Err`,
		"an over-long line":      loaded + line(strings.Repeat("x", 70<<10)),
		"too many lines":         strings.Repeat(loaded, MaxLoadMessages+1),
		"nothing":                "",
	} {
		if out, err := readLoad(strings.NewReader(body)); err == nil {
			t.Errorf("%s: accepted, %q", name, out.Names)
		}
	}
}
