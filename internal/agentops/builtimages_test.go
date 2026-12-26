package agentops

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

func TestBuiltImageRequestsAreChecked(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	if err := (ImageInArgs{Ref: build.ImageTag(3, 7)}).Check(); err != nil {
		t.Errorf("our own tag: %v", err)
	}
	for _, ref := range []string{"", "nginx:1", build.ImageHost + "/s0:b1", build.ImageTag(3, 7) + "@" + id, build.ImageHost + "/s1:latest"} {
		if (ImageInArgs{Ref: ref}).Check() == nil {
			t.Errorf("%q was accepted", ref)
		}
	}
	if err := (BuiltImagesRemoveArgs{Service: 1, Below: 2, Keep: []string{id}}).Check(); err != nil {
		t.Errorf("remove: %v", err)
	}
	many := make([]string, maxKeepImages+1)
	for i := range many {
		many[i] = id
	}
	for _, a := range []BuiltImagesRemoveArgs{{}, {Service: -1, Below: 1}, {Service: 1}, {Service: 1, Below: 1, Keep: []string{"nginx"}}, {Service: 1, Below: 1, Keep: many}} {
		if a.Check() == nil {
			t.Errorf("%+v was accepted", a)
		}
	}
}
