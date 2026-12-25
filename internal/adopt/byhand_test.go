package adopt

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// SHOULD 5: the commands are kept beside the database, for this user alone, until the
// adoption is closed or given back.
func TestByHandFile(t *testing.T) {
	data := t.TempDir()
	var out bytes.Buffer
	if err := PrintByHand(&out, data); err != nil || out.Len() != 0 {
		t.Fatalf("nothing there: %q %v", out.String(), err)
	}
	if err := writeByHand(data, 3, "shop", "shop", []string{"docker update --restart=always web", "docker start web"}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(byHandPath(data, 3))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	if err := PrintByHand(&out, data); err != nil || !strings.Contains(out.String(), "docker start web") {
		t.Fatalf("%q %v", out.String(), err)
	}
	for range 2 { // and again: already gone is fine
		if err := RemoveByHand(data, 3); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := PrintByHand(&out, data); err != nil || out.Len() != 0 {
		t.Fatalf("after the removal: %q %v", out.String(), err)
	}
}
