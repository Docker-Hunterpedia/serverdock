package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/targets"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// backupDirs builds the folders a local backup target may be (plan 0042): the default one
// and those below a --backup-root, judged by the rules of bind roots. A root that fails them
// is left out until the next start and shown: a disk that is not mounted at boot must not
// take every site offline. Roots that contradict each other refuse the start: a nested pair,
// and one that contains a bind root or lies in one (a container could then reach the copies).
func backupDirs(cfg serverConfig, docker *dockerapi.Client, binds *policy.BindRules) (targets.Dirs, error) {
	d := targets.Dirs{Data: cfg.Data}
	if len(cfg.BackupRoots) == 0 && len(cfg.AllowedFolders) == 0 {
		return d, nil
	}
	judge := func(roots ...string) (*policy.BindRules, error) {
		return policy.NewBindRules(bindConfigFor(roots, cfg.Data, cfg.DockerSocket, cfg.ControlSocket, cfg.DebugSocket, docker))
	}
	var good, all []string
	for i, root := range cfg.BackupRoots {
		root = filepath.Clean(root)
		if _, err := judge(root); err != nil {
			// A nested pair is refused now, not at the first start that finds the disk.
			for j, other := range cfg.BackupRoots {
				if other = filepath.Clean(other); j != i && other != root && (inside(root, other) || inside(other, root)) {
					return d, fmt.Errorf("--backup-root %s and %s are nested: use roots that do not contain each other", root, other)
				}
			}
			reason := err.Error()
			if inner := errors.Unwrap(err); inner != nil {
				reason = inner.Error() // without the "bind root" in front
			}
			d.Unusable = append(d.Unusable, targets.UnusableRoot{Root: root, Reason: reason})
			all = append(all, root)
			continue
		}
		good = append(good, root)
	}
	if len(good) > 0 {
		rules, err := judge(good...)
		if err != nil {
			return d, fmt.Errorf("--backup-root: %w", err)
		}
		d.Rules = rules
		all = append(all, rules.Roots()...)
	}
	for _, a := range all {
		for _, b := range binds.AllRoots() {
			if inside(a, b) || inside(b, a) {
				return d, fmt.Errorf("--backup-root %s and --bind-root %s must not contain each other", a, b)
			}
		}
	}
	// The folders allowed in the dashboard (plan 0049 D10) join them. None of them ever
	// refuses the start: one that fails a check is left out, with the reason.
	for _, f := range cfg.AllowedFolders {
		if slices.ContainsFunc(all, func(a string) bool { return inside(f, a) }) {
			continue // a --backup-root holds it already
		}
		reason := ""
		for _, other := range append(slices.Clone(all), binds.AllRoots()...) {
			if inside(f, other) || inside(other, f) {
				reason = "it holds or lies in " + other + ", which is used otherwise"
				break
			}
		}
		if reason == "" {
			if _, err := judge(f); err != nil {
				reason = err.Error()
				if inner := errors.Unwrap(err); inner != nil {
					reason = inner.Error()
				}
			}
		}
		if reason != "" {
			d.Unusable = append(d.Unusable, targets.UnusableRoot{Root: f, Reason: reason})
			continue
		}
		good, all = append(good, f), append(all, f)
		rules, err := judge(good...)
		if err != nil { // it was judged alone a moment ago
			good = good[:len(good)-1]
			d.Unusable = append(d.Unusable, targets.UnusableRoot{Root: f, Reason: err.Error()})
			continue
		}
		d.Rules = rules
	}
	return d, nil
}

// folderProblem is why an allowed folder is not used since the start, or "".
func folderProblem(d targets.Dirs) func(string) string {
	return func(folder string) string {
		for _, u := range d.Unusable {
			if u.Root == folder {
				// A disk that is mounted now is still out: the start judged it.
				return agent.CleanText(u.Reason, 300) + ". After putting it right (mounting the disk, for one), restart ServerDock."
			}
		}
		if slices.ContainsFunc(d.Roots(), func(r string) bool { return inside(folder, r) }) {
			return ""
		}
		return "ServerDock was not restarted since the folder was allowed: restart ServerDock to use it."
	}
}

// folderInUse says a backup target that is not removed is in the folder or below it.
func folderInUse(st *store.Store) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, folder string) (bool, error) {
		rows, err := st.R.QueryContext(ctx, `SELECT settings_json FROM backup_targets WHERE kind = 'local' AND removed_at IS NULL`)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			var set struct {
				Dir string `json:"dir"`
			}
			if err := rows.Scan(&raw); err != nil {
				return false, err
			}
			if err := json.Unmarshal([]byte(raw), &set); err != nil {
				return false, err
			}
			if set.Dir != "" && inside(set.Dir, folder) {
				return true, nil
			}
		}
		return false, rows.Err()
	}
}

// backupRootAttention is the Overview's line for the backup roots that are left out: one for
// all of them, because the panel keys a line by its code.
func backupRootAttention(roots []targets.UnusableRoot) []housekeeping.AttentionOut {
	if len(roots) == 0 {
		return nil
	}
	var each []string
	for _, u := range roots {
		each = append(each, agent.CleanText(u.Root+" ("+u.Reason+")", 400))
	}
	return []housekeeping.AttentionOut{{Code: "backup_root", Severity: "warning", Link: "/settings/backups/storage",
		Text: "Backups to these folders do not work, because they could not be used when ServerDock started: " + strings.Join(each, "; ") +
			". Mount the disk or correct the folder, then restart ServerDock. Your apps are not affected."}}
}

// bindRootAttention is the same for the bind roots.
func bindRootAttention(roots []policy.UnusableRoot) []housekeeping.AttentionOut {
	if len(roots) == 0 {
		return nil
	}
	var each []string
	for _, u := range roots {
		each = append(each, agent.CleanText(u.Root+" ("+u.Reason+")", 400))
	}
	return []housekeeping.AttentionOut{{Code: "bind_root", Severity: "warning", Link: "/services",
		Text: "Apps that use a folder in these bind roots may be down and cannot be deployed, because the roots could not be used when ServerDock started: " +
			strings.Join(each, "; ") + ". Mount the disk or correct the folder, then restart ServerDock."}}
}

func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// s3Dialer is the outbound-URL rule for S3 targets (plan 0002 rule 10, plan 0008
// D11): every dial is judged on the address actually being dialed (so DNS rebinding
// and redirects cannot get around it). Without allow_private the address must be
// public and not this host's own nor a network it reaches (the same view as
// domains.check, read just before each dial). With allow_private (a LAN MinIO, set by
// an admin and audited) a private address is allowed, but loopback, link-local
// (cloud metadata included), unspecified and multicast never are.
func s3Dialer(st *store.Store, docker networkLister) func(allowPrivate bool) stream.DialFunc {
	env := checkEnv(st, docker)
	return func(allowPrivate bool) stream.DialFunc {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			var control func(network, address string, c syscall.RawConn) error
			if allowPrivate {
				control = privateControl
			} else {
				e, err := env(ctx)
				if err != nil {
					return nil, errors.New("this host's addresses cannot be read, so the S3 endpoint cannot be checked")
				}
				control = e.Policy.Control
			}
			d := &net.Dialer{Timeout: 15 * time.Second, Control: control}
			return d.DialContext(ctx, network, addr)
		}
	}
}

// privateControl allows any unicast address except loopback, link-local and the
// unspecified address.
func privateControl(network, address string, _ syscall.RawConn) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return netpolicy.ErrNotPublic
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return netpolicy.ErrNotPublic
	}
	a := netpolicy.Normalise(ap.Addr())
	if a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() {
		return netpolicy.ErrNotPublic
	}
	return nil
}
