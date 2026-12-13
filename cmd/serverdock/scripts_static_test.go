package main

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// Static checks of the shell scripts (plan 0009 step 7): they run without Docker.

const (
	// 500 lines and 28 KiB: the hub installer was 400 and 20 KiB; agent mode (plan 0032: the slim
	// agent manifest check, its download and the hand-over) adds about 120 lines. The stamped script is
	// embedded in the serverdock binary (about +8 KB gzip, inside the plan's +20 KB).
	installShMaxLines = 500
	installShMaxBytes = 28 << 10

	// dockerKeySHA256 pins build/docker.asc: Docker's public apt signing key, fetched from
	// https://download.docker.com/linux/debian/gpg (the ubuntu/gpg file is byte for byte the same).
	// Changing the key means changing this line in a reviewed commit.
	dockerKeySHA256 = "1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570"
	// dockerKeyFingerprint is the fingerprint Docker publishes for its release key (also in ci.yml).
	dockerKeyFingerprint = "9DC858229FC7DD38854AE2D88D81803C0EBFCD88"
)

// bashisms are constructs that are not POSIX sh (dash would run some of them, busybox others).
var bashisms = []struct{ name, re string }{
	{"[[ ]]", `\[\[`}, {"local", `(?m)^\s*local\s`}, {"source", `(?m)^\s*source\s`},
	{"echo -e/-n", `\becho\s+-[en]`}, {"read -p/-s/-a", `\bread\s+(-[a-z]*[psa])`}, {"&>", `&>`}, {"<<<", `<<<`}, {"process substitution", `<\(|>\(`},
	{"$'..'", `\$'`}, {"${//}", `\$\{[A-Za-z_]+(//|/|\^|,|:[0-9])`}, {"$RANDOM", `\$RANDOM`}, {"(( ))", `(?m)^\s*\(\(`}, {"== in [", `\[[^\]]*==`},
	{"arrays", `\b[A-Za-z_]+=\(`}, {"declare/typeset", `\b(declare|typeset)\s`}, {"let", `(?m)^\s*let\s`}, {"|&", `\|&`}, {"pushd", `\b(pushd|popd)\b`},
	{"eval", `\beval\b`}, {"select", `(?m)^\s*select\s`}, {"[ -a ]", `\s-a\s+\S+\s*\]`}, {"bash", `\bbash\b`},
}

func scriptsUnderTest(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"install.sh": string(readRepoFile(t, "build/install.sh")),
		"wrapper":    wrapperScript,
		"stamped":    string(stampWith(t, releasetest.NewKey(t), releasetest.NewKey(t), "0.1.0")),
	}
}

func TestScriptsArePOSIXAndWithinSize(t *testing.T) {
	scripts := scriptsUnderTest(t)
	for name, s := range scripts {
		if !strings.HasPrefix(s, "#!/bin/sh\n") {
			t.Errorf("%s: the first line must be #!/bin/sh", name)
		}
		// Strip comments before looking for constructs, so a comment may name them.
		code := regexp.MustCompile(`(?m)^\s*#.*$`).ReplaceAllString(s, "")
		for _, b := range bashisms {
			if regexp.MustCompile(b.re).MatchString(code) {
				t.Errorf("%s: not POSIX sh: %s", name, b.name)
			}
		}
	}
	// Sizes: install.sh at most 500 lines and 28 KiB (stamped, with two real-size keys); the wrapper 80 lines.
	for _, n := range []string{"install.sh", "stamped"} {
		if l := strings.Count(scripts[n], "\n"); l > installShMaxLines {
			t.Errorf("%s has %d lines, the limit is %d", n, l, installShMaxLines)
		}
		if len(scripts[n]) > installShMaxBytes {
			t.Errorf("%s is %d bytes, the limit is %d", n, len(scripts[n]), installShMaxBytes)
		}
	}
	if l := strings.Count(scripts["wrapper"], "\n"); l > 80 {
		t.Errorf("the wrapper has %d lines, the limit is 80", l)
	}
	t.Logf("sizes: install.sh %d lines %d bytes; stamped %d bytes; wrapper %d lines %d bytes",
		strings.Count(scripts["install.sh"], "\n"), len(scripts["install.sh"]), len(scripts["stamped"]), strings.Count(scripts["wrapper"], "\n"), len(scripts["wrapper"]))
	// One call to main, last, and nothing but definitions and assignments before it.
	if !strings.HasSuffix(scripts["install.sh"], "\nmain \"$@\" END-OF-INSTALL-SH\n") || strings.Count(scripts["install.sh"], "\nmain ") != 1 {
		t.Error("install.sh must end with the one call to main")
	}
}

// writeScripts puts the scripts in a temp directory for the tools.
func writeScripts(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	for name, s := range scriptsUnderTest(t) {
		p := filepath.Join(dir, name+".sh")
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	return paths
}

func TestScriptsPassShellcheckAndDash(t *testing.T) {
	paths := writeScripts(t)
	sc := requireTool(t, "shellcheck")
	for _, p := range paths {
		if out, err := runCmd(t, sc, "--shell=sh", "--severity=style", p); err != nil {
			t.Errorf("shellcheck %s:\n%s", filepath.Base(p), out)
		}
	}
	dash := requireTool(t, "dash")
	for _, p := range paths {
		if out, err := runCmd(t, dash, "-n", p); err != nil {
			t.Errorf("dash -n %s:\n%s", filepath.Base(p), out)
		}
	}
}

// pgpFingerprint computes the v4 fingerprint of the first public key packet of an armoured key.
func pgpFingerprint(t *testing.T, armored []byte) string {
	t.Helper()
	var b64 strings.Builder
	in := false
	for _, l := range strings.Split(string(armored), "\n") {
		l = strings.TrimRight(l, "\r")
		switch {
		case strings.HasPrefix(l, "-----BEGIN PGP PUBLIC KEY BLOCK"):
			in = true
		case !in:
		case l == "" && b64.Len() == 0: // end of the armour headers
		case strings.HasPrefix(l, "="), strings.HasPrefix(l, "-----END"):
			in = false
		default:
			b64.WriteString(l)
		}
	}
	raw, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) < 3 || raw[0]&0x80 == 0 {
		t.Fatal("not an OpenPGP packet")
	}
	var tag, hl, bl int
	if raw[0]&0x40 != 0 {
		t.Fatal("expected an old-format packet header for the primary key")
	}
	tag = int(raw[0]>>2) & 0xf
	switch raw[0] & 3 {
	case 0:
		hl, bl = 2, int(raw[1])
	case 1:
		hl, bl = 3, int(raw[1])<<8|int(raw[2])
	case 2:
		hl, bl = 5, int(raw[1])<<24|int(raw[2])<<16|int(raw[3])<<8|int(raw[4])
	default:
		t.Fatal("indeterminate packet length")
	}
	if tag != 6 || raw[hl] != 4 || hl+bl > len(raw) {
		t.Fatalf("the first packet is not a v4 public key (tag %d)", tag)
	}
	body := raw[hl : hl+bl]
	h := sha1.New()
	h.Write([]byte{0x99, byte(bl >> 8), byte(bl)})
	h.Write(body)
	return strings.ToUpper(hex.EncodeToString(h.Sum(nil)))
}

func TestDockerKeyPinnedAndFingerprint(t *testing.T) {
	asc := readRepoFile(t, "build/docker.asc")
	if got := sha256hex(asc); got != dockerKeySHA256 {
		t.Fatalf("build/docker.asc has SHA-256 %s, the pinned value is %s. A change to Docker's key needs a reviewed change of the pin.", got, dockerKeySHA256)
	}
	if got := pgpFingerprint(t, asc); got != dockerKeyFingerprint {
		t.Fatalf("the key's fingerprint is %s, Docker publishes %s", got, dockerKeyFingerprint)
	}
	if !strings.HasPrefix(string(asc), "-----BEGIN PGP PUBLIC KEY BLOCK-----\n") || len(asc) > 65536 {
		t.Fatal("docker.asc must be one armoured key under 64 KiB (install.sh refuses a larger one)")
	}
	// In CI gpg confirms it independently (SERVERDOCK_SCRIPT_TOOLS makes a missing gpg a failure).
	gpg := requireTool(t, "gpg")
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "docker.asc")
	os.WriteFile(p, asc, 0o644)
	out, err := runCmdEnv(t, []string{"GNUPGHOME=" + home}, gpg, "--show-keys", "--with-colons", "--with-fingerprint", p)
	if err != nil {
		t.Fatalf("gpg: %v\n%s", err, out)
	}
	if !regexp.MustCompile(`(?m)^fpr:+` + dockerKeyFingerprint + `:`).MatchString(out) {
		t.Fatalf("gpg does not show the fingerprint %s:\n%s", dockerKeyFingerprint, out)
	}
}

func TestScriptStampedKeysEqualRepositoryKeys(t *testing.T) {
	script := readRepoFile(t, "build/install.sh")
	cur, next, err := release.KeyFiles()
	if err != nil {
		t.Fatal(err)
	}
	ks, err := release.EmbeddedKeys()
	if err != nil {
		t.Fatal(err)
	}
	stamped, err := release.StampInstaller(script, cur, next, "0.1.0")
	if len(ks.Placeholders) > 0 {
		// The repository still holds placeholders: stamping must fail closed, and say why.
		if err == nil || stamped != nil {
			t.Fatal("stamping with placeholder keys must be refused")
		}
		t.Logf("the committed keys are placeholders (maintainer action); stamping refused as it must: %v", err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	// Real keys: every PEM block in the stamped script is a repository key, in order.
	blocks := regexp.MustCompile(`(?s)-----BEGIN PUBLIC KEY-----.*?-----END PUBLIC KEY-----`).FindAllString(string(stamped), -1)
	if len(blocks) != 2 {
		t.Fatalf("the stamped script holds %d keys, want 2", len(blocks))
	}
	for i, b := range blocks {
		pub, err := release.ParsePublicKey([]byte(b))
		if err != nil {
			t.Fatal(err)
		}
		if id, _ := release.KeyID(pub); id != ks.Keys[i].ID {
			t.Errorf("key %d: stamped id %s, repository id %s", i, id, ks.Keys[i].ID)
		}
	}
}
