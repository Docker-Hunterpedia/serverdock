package build

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
)

// What crosses between the panel and a builder (plan 0045): the request of build_run, and
// the check of the archive on its way to the server that runs it.

// RemoteArgs is what a builder is sent: one build, or the read of one file. Token and the
// secrets' values are secrets.
// An agent reads them strictly, so a builder one version older refuses a field it does not
// know: a new field needs a capability of its own, asked for before a build is placed there.
type RemoteArgs struct {
	Repo         string            `json:"repo"`
	Ref          string            `json:"ref"`
	Commit       string            `json:"commit,omitempty"`
	Dockerfile   string            `json:"dockerfile,omitempty"`
	ContextDir   string            `json:"context_dir,omitempty"`
	Folder       string            `json:"folder,omitempty"`
	Tag          string            `json:"tag"`
	Username     string            `json:"username,omitempty"`
	Token        string            `json:"token,omitempty"`
	BuildArgs    map[string]string `json:"build_args,omitempty"`
	BuildSecrets []BuildSecret     `json:"build_secrets,omitempty"`
	Preview      *Preview          `json:"preview,omitempty"`
	Method       Method            `json:"method,omitempty"` // "" is the Dockerfile
	SecretsHash  string            `json:"secrets_hash,omitempty"`
	// TimeoutS is the panel's limit on the build's time; 0: the builder's default.
	TimeoutS int `json:"timeout_s,omitempty"`
	// Read is the path of a file to read; nothing is built.
	Read string `json:"read,omitempty"`
}

// Remote is r as a builder is sent it. An upload is not built on a builder.
func Remote(r Request) (RemoteArgs, error) {
	if r.Source != nil {
		return RemoteArgs{}, errors.New("build: an uploaded folder cannot be built on a builder server")
	}
	var hash string
	if r.Method == MethodRailpack {
		hash = r.secretsHash()
	}
	return RemoteArgs{Method: r.Method, SecretsHash: hash, Repo: r.Repo.URL, Ref: r.Ref, Commit: r.Commit, Dockerfile: r.Dockerfile, ContextDir: r.ContextDir, Folder: r.Folder,
		Tag: r.Tag, Username: r.Username, Token: r.Token, BuildArgs: r.BuildArgs, BuildSecrets: slices.Clone(r.BuildSecrets), Preview: r.Preview, TimeoutS: r.TimeoutS}, nil
}

// Request is the build a builder was sent, checked.
func (a RemoteArgs) Request() (Request, error) {
	repo, err := ParseRepoURL(a.Repo)
	if err != nil {
		return Request{}, err
	}
	r := Request{Method: a.Method, SecretsHash: a.SecretsHash, Repo: repo, Ref: a.Ref, Commit: a.Commit, Dockerfile: a.Dockerfile, ContextDir: a.ContextDir, Folder: a.Folder,
		Tag: a.Tag, Username: a.Username, Token: a.Token, BuildArgs: a.BuildArgs, BuildSecrets: a.BuildSecrets, Preview: a.Preview, TimeoutS: a.TimeoutS}
	if err := r.Validate(); err != nil {
		return Request{}, err
	}
	if a.Read != "" {
		if err := ValidConfigPath(a.Read); err != nil {
			return Request{}, err
		}
	}
	return r, nil
}

// Secrets are the values of a that no log or error may hold.
func (a RemoteArgs) Secrets() []string {
	return Request{Username: a.Username, Token: a.Token, BuildSecrets: a.BuildSecrets}.Secrets()
}

// Relay is the panel's check of an archive that goes to another server: everything Load
// checks before Docker sees it, the layers unpacked, to dst. maxUnpacked bounds the
// unpacked bytes: what the TARGET has room for. It returns the two ids the target's Docker
// may give the image. Nothing an agent runs refers to it (ADR 0044).
func Relay(ctx context.Context, dst io.Writer, src io.Reader, tag, arch string, maxUnpacked int64) (ids []string, err error) {
	d, err := relay(ctx, dst, src, relayOptions{Tag: tag, Arch: arch, Unpack: UnpackLayer, MaxUnpacked: func() int64 { return maxUnpacked }})
	if err != nil {
		return nil, err
	}
	return []string{d.manifest, d.config}, nil
}

// UnpackRoom is what a relay to a server may bring onto its disk: what is free on Docker's
// disk there less the margin its own load keeps. free is -1 and total 0 when the server did
// not say: without the free space nothing is sent; without the size the margin is the largest
// one, which is never too little.
func UnpackRoom(free, total int64) (int64, error) {
	if free < 0 {
		return 0, ErrNoRoomKnown
	}
	margin := int64(maxDiskMargin)
	if total > 0 {
		margin = int64(diskMargin(uint64(total)))
	}
	if free <= margin {
		return 0, fmt.Errorf("%w: %.1f GB is free there, and a load keeps %.1f GB", ErrLoadDiskFull, float64(free)/(1<<30), float64(margin)/(1<<30))
	}
	// What a server says of its own disk is believed only up to what one image may need.
	return min(free-margin, unwatchedUnpacked), nil
}

// ErrNoRoomKnown is UnpackRoom for a server that did not say what is free on its disk.
var ErrNoRoomKnown = errors.New("the free space on the target's disk is unknown, so the image is not sent to it")
