//go:build integration

package targets

// Real servers and file systems (plan 0042, "Tests"): OpenSSH in a container (key with the
// shown authorized_keys line, password, changed host key, a stalled connection, a full
// disk) and a folder on its own file system, mounted and not. Containers and mounts are this
// test's own ("sd-ta-") and are removed.

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

const sftpImage = "atmoz/sftp:alpine"

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

// openssh starts an OpenSSH server with the user "backup" and a 4 MB folder "small" beside
// "upload", and returns its port.
func openssh(t *testing.T, name, authorized, password string) int {
	t.Helper()
	_ = exec.Command("docker", "rm", "-f", name).Run()
	dir := t.TempDir()
	pub := filepath.Join(dir, "key.pub")
	if err := os.WriteFile(pub, []byte(authorized+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	docker(t, "run", "-d", "--name", name, "-p", "127.0.0.1::22", "-v", pub+":/home/backup/.ssh/keys/key.pub:ro",
		"--tmpfs", "/home/backup/small:size=4m,mode=0755,uid=1001", sftpImage, "backup:"+password+":1001::upload")
	_, port, _ := strings.Cut(docker(t, "port", name, "22/tcp"), ":")
	port, _, _ = strings.Cut(port, "\n")
	p, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(port)
	}
	return p
}

func probeWhenUp(t *testing.T, port int) ssh.PublicKey {
	t.Helper()
	for range 60 {
		k, err := Probe(context.Background(), plainDial(false), "127.0.0.1", port)
		if err == nil {
			return k
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatal("the SFTP server did not start")
	return nil
}

func TestOpenSSH(t *testing.T) {
	ctx := context.Background()
	private, line, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	const password = "sd-ta-password-canary"
	port := openssh(t, "sd-ta-sftp", line, password)
	cfg := agentops.SFTPTarget{Host: "127.0.0.1", Port: port, User: "backup", Folder: "upload", HostKey: HostKeyText(probeWhenUp(t, port)), PrivateKey: agentops.Hide(private)}
	data := make([]byte, 20<<20+5)
	_, _ = rand.Read(data)
	whole := func(s *SFTP) {
		t.Helper()
		put(t, s, key, data)
		r, size, err := s.GetObject(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		_ = r.Close()
		if err != nil || string(got) != string(data) || size != int64(len(data)) {
			t.Fatal("read back:", len(got), err)
		}
		if err := s.DeleteObject(ctx, key); err != nil {
			t.Fatal(err)
		}
		if found, err := s.HeadObject(ctx, key); found || err != nil {
			t.Fatal("after delete:", found, err)
		}
	}
	whole(newSFTP(t, cfg)) // the key, with the line exactly as it is shown
	pw := cfg
	pw.PrivateKey, pw.Password = agentops.Hidden[string]{}, agentops.Hide(password)
	whole(newSFTP(t, pw))

	// A full disk: the error says so in our words, and the partial file goes.
	small := cfg
	small.Folder = "small"
	s := newSFTP(t, small)
	up, err := s.NewUpload(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	_, err = up.Write(data)
	if err == nil {
		err = up.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal("full disk:", err)
	}
	up.Abort()
	if out := docker(t, "exec", "sd-ta-sftp", "find", "/home/backup/small", "-type", "f", "!", "-name", markerName); out != "" {
		t.Error("left:", out)
	}

	// A server that stops answering (paused) is given up.
	s = newSFTP(t, cfg)
	s.stall = 2 * time.Second
	up, err = s.NewUpload(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	docker(t, "pause", "sd-ta-sftp")
	start := time.Now()
	_, err = up.Write(data)
	if err == nil {
		err = up.Close()
	}
	docker(t, "unpause", "sd-ta-sftp")
	if err == nil || time.Since(start) > 30*time.Second {
		t.Fatal("stall:", err, time.Since(start))
	}
	up.Abort()
	if out := docker(t, "exec", "sd-ta-sftp", "find", "/home/backup/upload", "-type", "f", "!", "-name", markerName); out != "" {
		t.Error("left:", out)
	}

	// A new server at the same address has another host key: nothing is sent.
	port = openssh(t, "sd-ta-sftp", line, password)
	probeWhenUp(t, port)
	cfg.Port = port
	if _, err := newSFTP(t, cfg).NewUpload(ctx, key); !errors.Is(err, ErrHostKey) {
		t.Fatal("changed host key:", err)
	}
}

// A disk that really fills up while a copy is written.
func TestLocalReallyFull(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sd-ta-full")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=4m,mode=0700", "tmpfs", dir).CombinedOutput(); err != nil {
		t.Skipf("cannot mount here: %s", out)
	}
	t.Cleanup(func() { _ = exec.Command("umount", dir).Run() })
	marker, err := Mark(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLocal(dir, marker, allowDir)
	l.free = func(*os.File) (uint64, error) { return 1 << 40, nil } // past the check before
	up, err := l.NewUpload(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	_, err = up.Write(make([]byte, 8<<20))
	if err == nil {
		err = up.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
	up.Abort()
	if f := walk(dir); f != nil {
		t.Error("left:", f)
	}
}

func TestLocalOnItsOwnFileSystem(t *testing.T) {
	ctx := context.Background()
	mount := filepath.Join(t.TempDir(), "sd-ta-disk")
	if err := os.Mkdir(mount, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mount", "-t", "tmpfs", "-o", "size=1100m,mode=0700", "tmpfs", mount).CombinedOutput(); err != nil {
		t.Skipf("cannot mount here: %s", out)
	}
	mounted := true
	t.Cleanup(func() {
		if mounted {
			_ = exec.Command("umount", mount).Run()
		}
	})
	dir := filepath.Join(mount, "copies")
	marker, err := Mark(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	l := NewLocal(dir, marker, allowDir)
	put(t, l, key, []byte("copy"))
	if out, err := exec.Command("umount", mount).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	mounted = false
	for _, prepare := range []func() error{func() error { return nil }, func() error { return os.MkdirAll(dir, 0o700) }} {
		if err := prepare(); err != nil {
			t.Fatal(err)
		}
		if found, err := l.HeadObject(ctx, key); found || err == nil {
			t.Error("not mounted: head said", found, err)
		}
		if _, err := l.NewUpload(ctx, key); err == nil {
			t.Error("a copy was written to the disk underneath")
		}
	}
	if f := walk(dir); f != nil {
		t.Error("on the disk underneath:", f)
	}
}

// OpenSSH that asks only by keyboard-interactive (through PAM, so the Debian image, where
// "backup" is a system account), over several connections.
func TestOpenSSHInteractiveOnly(t *testing.T) {
	const password = "sd-ta-kbd-canary"
	name := "sd-ta-kbd"
	_ = exec.Command("docker", "rm", "-f", name).Run()
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	docker(t, "run", "-d", "--name", name, "-p", "127.0.0.1::22", "--entrypoint", "/bin/sh", "atmoz/sftp:latest", "-c",
		"sed -i '1i PasswordAuthentication no\\nKbdInteractiveAuthentication yes\\nChallengeResponseAuthentication yes\\nUsePAM yes' /etc/ssh/sshd_config && exec /entrypoint sdta:"+password+":1001::upload")
	_, port, _ := strings.Cut(docker(t, "port", name, "22/tcp"), ":")
	port, _, _ = strings.Cut(port, "\n")
	p, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(port)
	}
	key1 := probeWhenUp(t, p)
	cfg := agentops.SFTPTarget{Host: "127.0.0.1", Port: p, User: "sdta", Folder: "upload", HostKey: HostKeyText(key1), Password: agentops.Hide(password)}
	s := newSFTP(t, cfg)
	for i := range 3 {
		put(t, s, strings.Replace(key, "0011", strconv.Itoa(i), 1), []byte("copy"))
		s.kill()
	}
	if out := docker(t, "logs", name); !strings.Contains(out, "keyboard-interactive/pam") || strings.Contains(out, "Accepted password") {
		t.Error("signed in another way:", out)
	}
}
