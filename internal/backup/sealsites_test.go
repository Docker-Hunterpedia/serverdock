package backup

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// Every AAD this package seals with is one a master key re-key finds: it has the shape of one
// registered column (and only that one), and the column rebuilds the same AAD from the row's key
// parts. A new seal site fails here until its column is registered in secretbox.
func TestEveryExistingSealSiteRegisters(t *testing.T) {
	for _, c := range []struct {
		aad, table, column string
		parts              []string
	}{
		{legacyAAD, "backup_target", "secret", nil},
		{targetSecretAAD(7), "backup_targets", "secret", []string{"7"}},
	} {
		col, ok := secretbox.MatchColumn(c.aad)
		if !ok || col.Table != c.table || col.Column != c.column {
			t.Errorf("%q: matched %s.%s (%v), want %s.%s", c.aad, col.Table, col.Column, ok, c.table, c.column)
			continue
		}
		if got := col.AAD(c.parts); got != c.aad {
			t.Errorf("%s.%s rebuilds %q from %v, the site builds %q", c.table, c.column, got, c.parts, c.aad)
		}
	}
}
