package release_test

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

const stampScript = "FLOOR='@@FLOOR@@'\nK1='@@KEY_CURRENT@@'\nK2='@@KEY_NEXT@@'\n"

func TestStampInstaller(t *testing.T) {
	k1, k2 := releasetest.NewKey(t), releasetest.NewKey(t)
	out, err := release.StampInstaller([]byte(stampScript), k1.PublicPEM, k2.PublicPEM, "0.1.0")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "@@") || !strings.Contains(s, "FLOOR='0.1.0'") || strings.Count(s, "BEGIN PUBLIC KEY") != 2 || strings.Contains(s, "END PUBLIC KEY-----\n'") {
		t.Fatalf("unexpected stamp:\n%s", s)
	}
	ph := []byte(release.PlaceholderMarker + ": none yet")
	for name, c := range map[string]struct {
		script, cur, next []byte
		floor             string
	}{
		"placeholder current": {[]byte(stampScript), ph, k2.PublicPEM, "0.1.0"},
		"placeholder next":    {[]byte(stampScript), k1.PublicPEM, ph, "0.1.0"},
		"both placeholders":   {[]byte(stampScript), ph, ph, "0.1.0"},
		"same key twice":      {[]byte(stampScript), k1.PublicPEM, k1.PublicPEM, "0.1.0"},
		"damaged key":         {[]byte(stampScript), []byte("junk"), k2.PublicPEM, "0.1.0"},
		"pre-release floor":   {[]byte(stampScript), k1.PublicPEM, k2.PublicPEM, "0.1.0-rc.1"},
		"bad floor":           {[]byte(stampScript), k1.PublicPEM, k2.PublicPEM, "v0.1"},
		"missing place":       {[]byte("FLOOR='@@FLOOR@@'\nK1='@@KEY_CURRENT@@'\n"), k1.PublicPEM, k2.PublicPEM, "0.1.0"},
		"place twice":         {[]byte(stampScript + "X='@@FLOOR@@'\n"), k1.PublicPEM, k2.PublicPEM, "0.1.0"},
		"stray @@":            {[]byte(stampScript + "# @@OTHER@@\n"), k1.PublicPEM, k2.PublicPEM, "0.1.0"},
	} {
		if got, err := release.StampInstaller(c.script, c.cur, c.next, c.floor); err == nil || got != nil {
			t.Errorf("%s: stamping must be refused", name)
		}
	}
}

func TestKeyFilesAreTheEmbeddedOnes(t *testing.T) {
	cur, next, err := release.KeyFiles()
	if err != nil {
		t.Fatal(err)
	}
	ks, err := release.NewKeySet(cur, next)
	if err != nil {
		t.Fatal(err)
	}
	emb, _ := release.EmbeddedKeys()
	if strings.Join(ks.IDs(), ",") != strings.Join(emb.IDs(), ",") || len(ks.Placeholders) != len(emb.Placeholders) {
		t.Fatal("KeyFiles and EmbeddedKeys differ")
	}
}
