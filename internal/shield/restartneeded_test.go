package shield

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

const (
	ubuntuRelease = "ID=ubuntu\nID_LIKE=debian\n"
	debianRelease = "ID=debian\n"
)

func restartFS(osrel string, extra map[string]string) *mapFS {
	f := map[string]string{"/etc/os-release": osrel}
	for k, v := range extra {
		f[k] = v
	}
	return &mapFS{files: f, uid: map[string]uint32{}}
}

func restartRow(t *testing.T, m *mapFS, inContainer bool) HostCheck {
	t.Helper()
	got := NewHostChecks(HostChecksDeps{FS: m, InContainer: inContainer}).Get(context.Background())
	if len(got) != 5 {
		t.Fatalf("want five rows, got %d", len(got))
	}
	return got[2]
}

func TestHostChecksRowOrderAndGuide(t *testing.T) {
	got := NewHostChecks(HostChecksDeps{FS: emptyFS{}}).Get(context.Background())
	var ids []string
	for _, c := range got {
		ids = append(ids, c.ID)
		wantGuide := c.ID == CheckUpdates || c.ID == CheckRestart
		if (c.Guide == GuideURL) != wantGuide || (c.Guide != "" && !wantGuide) {
			t.Errorf("%s: guide %q", c.ID, c.Guide)
		}
		if c.ID == CheckRestart && c.Docs != DocsURL+"#restart-needed" {
			t.Errorf("docs %q", c.Docs)
		}
	}
	if strings.Join(ids, ",") != "ssh-password,updates,restart-needed,open-ports,firewall" {
		t.Fatalf("%v", ids)
	}
	if !strings.HasPrefix(GuideURL, "https://") {
		t.Fatal("guide is not https")
	}
}

func TestRestartRowTexts(t *testing.T) {
	var pk strings.Builder
	pk.WriteString("linux-image-6.8.0-51-generic\nlibc6\nsystemd\nb\nc\nd\ne\n")
	c := restartRow(t, restartFS(ubuntuRelease, map[string]string{checks.RebootFlagPath: "x", checks.RebootPkgsPath: pk.String()}), false)
	if c.State != "warning" || !strings.Contains(c.Detail, "linux-image-6.8.0-51-generic, libc6, systemd, b, c and 2 more.") || !strings.Contains(c.Detail, "Restart when it suits you") {
		t.Errorf("list: %+v", c)
	}
	if c.Command != "sudo reboot" || strings.Contains(c.Detail, "sudo") {
		t.Errorf("command: %+v", c)
	}
	c = restartRow(t, restartFS(ubuntuRelease, map[string]string{checks.RebootFlagPath: "x"}), false)
	if c.State != "warning" || !strings.Contains(c.Detail, "(the list of packages could not be read)") {
		t.Errorf("no list: %+v", c)
	}
	k := map[string]string{"/proc/sys/kernel/osrelease": "6.8.0-51-generic\n", "/boot/vmlinuz-6.8.0-51-generic": "x", "/boot/vmlinuz-6.8.0-52-generic": "x"}
	c = restartRow(t, restartFS(debianRelease, k), false)
	if c.State != "warning" || !strings.Contains(c.Detail, "Restart needed: a newer kernel, 6.8.0-52-generic, is installed, but the server still runs 6.8.0-51-generic.") {
		t.Errorf("kernel only: %+v", c)
	}
	k[checks.RebootFlagPath] = "x"
	k[checks.RebootPkgsPath] = "libc6\n"
	c = restartRow(t, restartFS(ubuntuRelease, k), false)
	if !strings.Contains(c.Detail, "libc6.") || !strings.Contains(c.Detail, "A newer kernel, 6.8.0-52-generic, is installed (running 6.8.0-51-generic).") {
		t.Errorf("both: %+v", c)
	}
	c = restartRow(t, restartFS(ubuntuRelease, nil), false)
	if c.State != "ok" || !strings.HasSuffix(c.Detail, "no installed package asked for one.") {
		t.Errorf("ubuntu off, no kernel: %+v", c)
	}
	if c.Command != "" {
		t.Errorf("an ok row has no command: %+v", c)
	}
	c = restartRow(t, restartFS(ubuntuRelease, map[string]string{"/proc/sys/kernel/osrelease": "6.8.0-51-generic", "/boot/vmlinuz-6.8.0-51-generic": "x"}), false)
	if c.State != "ok" || !strings.Contains(c.Detail, "the running kernel is the newest installed.") {
		t.Errorf("ubuntu off: %+v", c)
	}
	c = restartRow(t, restartFS(debianRelease, map[string]string{"/proc/sys/kernel/osrelease": "6.1.0-28-amd64", "/boot/vmlinuz-6.1.0-28-amd64": "x"}), false)
	if c.State != "ok" || !strings.Contains(c.Detail, "Debian does not mark every other update") {
		t.Errorf("debian off: %+v", c)
	}
	// Unknown is never ok.
	for name, row := range map[string]HostCheck{
		"debian no signal": restartRow(t, restartFS(debianRelease, nil), false),
		"fedora":           restartRow(t, restartFS("ID=fedora\n", nil), false),
		"container":        restartRow(t, restartFS(ubuntuRelease, nil), true),
	} {
		if row.State != "unknown" || !strings.HasPrefix(row.Detail, "Not checked on this system") {
			t.Errorf("%s: %+v", name, row)
		}
	}
}

// ... episodes

type seen struct{ opened, closed []Transition }

func (s *seen) notify(_ context.Context, t Transition) {
	if t.Opened {
		s.opened = append(s.opened, t)
	} else {
		s.closed = append(s.closed, t)
	}
}

func restartRig(t *testing.T) (*rig, *seen) {
	t.Helper()
	r := newRig(t)
	s := &seen{}
	r.eps = NewEpisodes(context.Background(), EpisodesDeps{Store: r.st, Audit: r.aud, Now: r.clk.now, Notify: s.notify})
	return r, s
}

func TestRestartNeededAlertsOncePerEpisode(t *testing.T) {
	r, s := restartRig(t)
	ctx := context.Background()
	m := restartFS(ubuntuRelease, map[string]string{checks.RebootFlagPath: "x", checks.RebootPkgsPath: "libc6\n"})
	hc := NewHostChecks(HostChecksDeps{FS: m, Now: r.clk.now})
	d := Deps{Checks: hc, Episodes: r.eps, Now: r.clk.now}
	status(ctx, d)
	status(ctx, d)
	if len(s.opened) != 1 || !s.opened[0].Episode.Quiet || s.opened[0].Episode.Key != CheckRestart || s.opened[0].Episode.Title != "Restart needed: warning" {
		t.Fatalf("%+v", s.opened)
	}
	// Unknown neither opens nor closes.
	delete(m.files, "/etc/os-release")
	r.clk.add(2 * HostChecksTTL)
	status(ctx, d)
	r.clk.add(2 * time.Hour)
	status(ctx, d)
	if len(s.closed) != 0 || len(r.eps.Open()) != 1 {
		t.Fatalf("closed by unknown: %+v", s.closed)
	}
	// OK for an hour closes it; a new flag opens a second episode.
	m.files["/etc/os-release"] = ubuntuRelease
	delete(m.files, checks.RebootFlagPath)
	r.clk.add(2 * HostChecksTTL)
	status(ctx, d)
	r.clk.add(EpisodeQuiet + time.Minute)
	status(ctx, d)
	if len(s.closed) != 1 {
		t.Fatalf("not closed: %+v", r.eps.Open())
	}
	m.files[checks.RebootFlagPath] = "x"
	r.clk.add(2 * HostChecksTTL)
	status(ctx, d)
	if len(s.opened) != 2 {
		t.Fatalf("second episode: %d", len(s.opened))
	}
}

func TestOtherHostChecksStayLoud(t *testing.T) {
	r, s := restartRig(t)
	m := &mapFS{files: map[string]string{checks.SSHDConfigPath: "PasswordAuthentication yes\n"}, uid: map[string]uint32{}}
	status(context.Background(), Deps{Checks: NewHostChecks(HostChecksDeps{FS: m, Now: r.clk.now}), Episodes: r.eps, Now: r.clk.now})
	var got bool
	for _, o := range s.opened {
		if o.Episode.Key == CheckSSHPassword {
			got = true
			if o.Episode.Quiet {
				t.Fatal("ssh must stay loud")
			}
		}
	}
	if !got {
		t.Fatal("no ssh episode")
	}
}

func TestObserveRestartNeededOnlyThatRow(t *testing.T) {
	r, s := restartRig(t)
	ctx := context.Background()
	// ssh is bad and the flag is set: only the restart episode may open.
	m := restartFS(ubuntuRelease, map[string]string{checks.RebootFlagPath: "x", checks.SSHDConfigPath: "PasswordAuthentication yes\n"})
	hc := NewHostChecks(HostChecksDeps{FS: m, Now: r.clk.now})
	hc.ObserveRestartNeeded(ctx, r.eps)
	hc.ObserveRestartNeeded(ctx, r.eps)
	if len(s.opened) != 1 || s.opened[0].Episode.Key != CheckRestart || !s.opened[0].Episode.Quiet {
		t.Fatalf("%+v", s.opened)
	}
	hc.ObserveRestartNeeded(ctx, nil) // no episodes: a no-op
}
