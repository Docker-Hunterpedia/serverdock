package compose

import (
	"context"
	"errors"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

func TestApplyNeedsAKnownOrigin(t *testing.T) {
	for name, from := range map[string]Origin{
		"none":                       {},
		"an unknown one":             {Source: "upload"},
		"a template with no name":    {Source: SourceTemplate, Version: "1"},
		"a template with no version": {Source: SourceTemplate, Template: "a"},
		"a file of a template":       {Source: SourceFile, Template: "a", Version: "1"},
	} {
		if _, err := Apply(context.Background(), Deps{}, actions.Call{}, StackIn{}, from); !errors.Is(err, actions.ErrInvalidInput) {
			t.Error(name, err)
		}
	}
}
