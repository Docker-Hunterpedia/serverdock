package movein

import (
	"slices"
	"strings"
	"testing"
)

func TestReplaceHostsReplacesWholeNamesOnly(t *testing.T) {
	renames := map[string]string{"shop-db-a1b2c3": "db", "shop-cache-9z": "cache", "db": "other", "same": "same"}
	for in, want := range map[string]string{
		"postgres://shop:pw@shop-db-a1b2c3:5432/shop": "postgres://shop:pw@db:5432/shop",
		"shop-db-a1b2c3":                       "db",
		"shop-db-a1b2c3,shop-cache-9z":         "db,cache",
		"HOST=shop-db-a1b2c3;PORT=1":           "HOST=db;PORT=1",
		"shop-db-a1b2c3.example.com":           "shop-db-a1b2c3.example.com",
		"my-shop-db-a1b2c3":                    "my-shop-db-a1b2c3",
		"shop-db-a1b2c3_2":                     "shop-db-a1b2c3_2",
		"redis://shop-db-a1b2c3@shop-cache-9z": "redis://shop-db-a1b2c3@cache",
		"redis://u:shop-db-a1b2c3@example.com": "redis://u:shop-db-a1b2c3@example.com",
		"nothing here: é ü":                    "nothing here: é ü",
		"same":                                 "same",
		"":                                     "",
		"a=shop-db-a1b2c3 b=shop-db-a1b2c3 c=shop-db-a1b2c33x": "a=db b=db c=shop-db-a1b2c33x",
	} {
		if got, _ := ReplaceHosts(in, renames); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	_, names := ReplaceHosts("shop-db-a1b2c3 shop-cache-9z shop-db-a1b2c3", renames)
	if !slices.Equal(names, []string{"shop-cache-9z", "shop-db-a1b2c3"}) {
		t.Error(names)
	}
}

func FuzzReplaceHosts(f *testing.F) {
	f.Add("postgres://u:p@old:5432", "old")
	f.Fuzz(func(t *testing.T, value, name string) {
		got, replaced := ReplaceHosts(value, map[string]string{name: "new"})
		if len(replaced) == 0 && got != value {
			t.Fatalf("%q changed to %q without a name", value, got)
		}
		if !strings.Contains(value, name) && got != value {
			t.Fatalf("%q changed without holding %q", value, name)
		}
	})
}
