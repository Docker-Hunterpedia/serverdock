package alerts

import (
	"strings"
	"testing"
)

func TestServerCertsUncheckedText(t *testing.T) {
	a := ServerCertsUnchecked("Web1", 7)
	if a.Kind != KindServerCertsUnknown || a.Key != KindServerCertsUnknown+":web1" || a.Quiet ||
		!strings.Contains(a.Title, "Web1") || !strings.Contains(a.Detail, "7 days") {
		t.Errorf("%+v", a)
	}
}
