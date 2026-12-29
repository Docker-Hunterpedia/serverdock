package dockerapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// maxRefLen bounds an image reference (Docker's own limit is 255 plus a tag).
const maxRefLen = 255 + 1 + 128

// validRef is the client's own syntax gate for a reference or image id that
// goes into a request path or query: printable ASCII from the reference
// alphabet only. The full grammar and the registry-host rules belong to the
// policy package.
func validRef(ref string) bool {
	if ref == "" || len(ref) > maxRefLen || strings.Contains(ref, "..") || strings.Contains(ref, "//") {
		return false
	}
	for i := 0; i < len(ref); i++ {
		c := ref[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.' || c == '_' || c == '-' || c == ':' || c == '/' || c == '@':
		default:
			return false
		}
	}
	return ref[0] != '/' && ref[0] != '-'
}

// validPullRef is validRef plus the rule that a pull names exactly one image: a
// ref with no tag and no digest makes the daemon pull every tag of the
// repository. The last path segment must carry ":tag" (a registry port such as
// 127.0.0.1:5000/app is not a tag) or the ref must end in "@sha256:<64 hex>".
// Policy normalises bare names to ":latest" in step 5; the client does not
// depend on that.
func validPullRef(ref string) bool {
	if !validRef(ref) {
		return false
	}
	if strings.Contains(ref, "@") {
		return endsWithDigest(ref) && strings.Count(ref, "@") == 1
	}
	last := ref[strings.LastIndex(ref, "/")+1:]
	_, tag, ok := strings.Cut(last, ":")
	return ok && tag != "" && !strings.Contains(tag, ":")
}

// ValidPullRef reports whether ref is acceptable to ImagePull (see validPullRef).
func ValidPullRef(ref string) bool { return validPullRef(ref) }

// PullProgress is the running total of one pull, built from Docker's per-layer
// lines. Layer ids are tracked up to maxLayers.
type PullProgress struct {
	Layers     int
	LayersDone int
	Bytes      int64
	BytesTotal int64
	Status     string // the latest status line, cleaned and capped at 256 bytes
}

const maxLayers = 512

type layerState struct {
	current, total int64
	done           bool
}

// ImagePull pulls ref and reports progress through onProgress (called on the
// goroutine of the caller, once per Docker line; the caller rate-limits). It
// returns when Docker ends the stream. A stream that reports an error (an
// `error` or `errorDetail` line) fails the pull; "no space left on device"
// matches ErrDiskFull. The call is bounded by ctx only (pulls are long); the
// caller adds its own stall watch by cancelling ctx. ref must carry a tag or a
// sha256 digest (see validPullRef). A stream that ends without a terminal
// status line is an error, not a success. The terminal lines accepted are exactly
// the two that begin "Status: Downloaded newer image for " or "Status: Image is
// up to date for " (a "Digest:" line alone is not enough). The caller must still
// run ImageInspect after a pull, to learn the image id and to prove the image is
// there before reporting success.
func (c *Client) ImagePull(ctx context.Context, ref string, onProgress func(PullProgress)) error {
	return c.ImagePullAuth(ctx, ref, "", onProgress)
}

// MaxRegistryAuth bounds the X-Registry-Auth value ImagePullAuth accepts.
const MaxRegistryAuth = 4 << 10

// validRegistryAuth reports whether auth is base64url text (padded or not) of
// at most MaxRegistryAuth bytes: the only form that is safe in a header.
func validRegistryAuth(auth string) bool {
	if auth == "" || len(auth) > MaxRegistryAuth {
		return false
	}
	for i := 0; i < len(auth); i++ {
		c := auth[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '=':
		default:
			return false
		}
	}
	return true
}

// ValidRegistryAuth reports whether auth is acceptable as an ImagePullAuth value.
func ValidRegistryAuth(auth string) bool { return validRegistryAuth(auth) }

// authScrubber returns a function that removes everything derived from auth
// from a text: the header value (with and without padding), its decoded JSON,
// the password and tokens in it, the decoded "auth" field (user:pass) and its
// standard base64, each in the forms of secretForms. It never returns the auth
// itself.
func authScrubber(auth string) func(string) string {
	if auth == "" {
		return func(s string) string { return s }
	}
	vals := []string{auth, strings.TrimRight(auth, "=")}
	if raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(auth, "=")); err == nil {
		vals = append(vals, string(raw))
		var cred struct {
			Username      string `json:"username"`
			Password      string `json:"password"`
			IdentityToken string `json:"identitytoken"`
			RegistryToken string `json:"registrytoken"`
			Auth          string `json:"auth"`
		}
		if json.Unmarshal(raw, &cred) == nil {
			vals = append(vals, cred.Password, cred.IdentityToken, cred.RegistryToken, cred.Auth)
			if cred.Password != "" {
				up := cred.Username + ":" + cred.Password
				vals = append(vals, up, base64.StdEncoding.EncodeToString([]byte(up)), base64.RawStdEncoding.EncodeToString([]byte(up)),
					base64.URLEncoding.EncodeToString([]byte(up)))
			}
			if cred.Auth != "" {
				for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
					if d, err := enc.DecodeString(cred.Auth); err == nil {
						vals = append(vals, string(d))
						if _, pw, ok := strings.Cut(string(d), ":"); ok {
							vals = append(vals, pw)
						}
						break
					}
				}
			}
		}
	}
	return scrubberFor(vals)
}

// ImagePullAuth is ImagePull with an optional X-Registry-Auth value (base64url
// of the credential JSON; "" sends no header). The header goes on the one pull
// request only. It is never echoed: it, its decoded form and the password in it
// are removed by value from every error text. A pull of an image that needs no
// credential must pass "".
func (c *Client) ImagePullAuth(ctx context.Context, ref, auth string, onProgress func(PullProgress)) (err error) {
	if !validPullRef(ref) {
		return errors.New("dockerapi: image reference needs a tag or a sha256 digest")
	}
	var hdr map[string]string
	scrub := authScrubber(auth)
	if auth != "" {
		if !validRegistryAuth(auth) {
			return errors.New("dockerapi: invalid registry auth value")
		}
		hdr = map[string]string{"X-Registry-Auth": auth}
		defer func() { err = scrubError(err, scrub) }()
	}
	resp, err := c.streamWith(ctx, http.MethodPost, "/images/create?fromImage="+url.QueryEscape(ref), nil, hdr, scrub)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	layers := map[string]*layerState{}
	var p PullProgress
	var sawStatus bool
	lines := newJSONLines(resp.Body)
	for {
		line, err := lines.next()
		if errors.Is(err, io.EOF) {
			if sawStatus {
				return nil
			}
			return errors.New("dockerapi: pull: the stream ended without a completion status")
		}
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("dockerapi: pull: %w", err)
		}
		var m struct {
			Status         string                    `json:"status"`
			ID             string                    `json:"id"`
			Error          string                    `json:"error"`
			ErrorDetail    *struct{ Message string } `json:"errorDetail"`
			ProgressDetail *struct {
				Current int64 `json:"current"`
				Total   int64 `json:"total"`
			} `json:"progressDetail"`
		}
		if err := json.Unmarshal(line, &m); err != nil {
			return fmt.Errorf("dockerapi: pull: bad progress line: %w", err)
		}
		if m.Error != "" || m.ErrorDetail != nil {
			msg := m.Error
			if m.ErrorDetail != nil && m.ErrorDetail.Message != "" {
				msg = m.ErrorDetail.Message
			}
			msg = scrub(msg)
			if isNoSpace(msg) {
				return fmt.Errorf("%w: %s", ErrDiskFull, agent.CleanText(msg, maxErrMsg))
			}
			return &PullError{Msg: agent.CleanText(msg, maxErrMsg)}
		}
		p.Status = agent.CleanText(scrub(m.Status), maxErrMsg)
		switch {
		case strings.HasPrefix(m.Status, "Status: Downloaded newer image for "),
			strings.HasPrefix(m.Status, "Status: Image is up to date for "):
			sawStatus = true
		}
		// Only lines for a layer id (not the "Pulling from" or "Digest" lines).
		if m.ID != "" && len(m.ID) <= 80 && isLayerStatus(m.Status) {
			l := layers[m.ID]
			if l == nil && len(layers) < maxLayers {
				l = &layerState{}
				layers[m.ID] = l
			}
			if l != nil {
				switch m.Status {
				case "Downloading":
					// Bytes come from Downloading lines only; a total never shrinks.
					if m.ProgressDetail != nil && m.ProgressDetail.Total > 0 {
						l.total = max(l.total, m.ProgressDetail.Total)
						l.current = min(max(m.ProgressDetail.Current, l.current, 0), l.total)
					}
				case "Download complete", "Pull complete", "Already exists":
					l.current = l.total
					if m.Status != "Download complete" {
						l.done = true
					}
				}
			}
		}
		p.Layers, p.LayersDone, p.Bytes, p.BytesTotal = 0, 0, 0, 0
		for _, l := range layers {
			p.Layers++
			if l.done {
				p.LayersDone++
			}
			p.Bytes += l.current
			p.BytesTotal += l.total
		}
		if onProgress != nil {
			onProgress(p)
		}
	}
}

func isLayerStatus(s string) bool {
	switch s {
	case "Pulling fs layer", "Waiting", "Downloading", "Verifying Checksum", "Download complete",
		"Extracting", "Pull complete", "Already exists":
		return true
	}
	return false
}

// ImageInfo is what the deploy path needs from an inspected image. Label
// values are never returned; ReservedLabelKeys lists the label keys that start
// with "serverdock." so the policy can refuse a spoofing image.
type ImageInfo struct {
	ID string
	// OS and Architecture are Docker's words for what the image runs on (cleaned).
	OS, Architecture string
	RepoDigests      []string // at most maxImageList, each cleaned and capped
	ExposedPorts     []string // "8080/tcp", sorted, same bounds
	Volumes          []string // sorted, same bounds
	// VolumesAltered is true when Volumes is not exactly what the image declares (the list or
	// an entry was cut or cleaned).
	VolumesAltered    bool
	ReservedLabelKeys []string // sorted, same bounds
	// HasReservedLabel is true if the image has any serverdock.* or io.serverdock.* label,
	// computed before ReservedLabelKeys is capped: a policy decision must not
	// depend on the cap.
	HasReservedLabel bool
	// Version is the value of the one label org.opencontainers.image.version (cleaned,
	// at most 64 bytes), for the auto-update major-version check (plan 0021 D10). No
	// other label value is returned.
	Version string
	// Railpack: the image was built by Railpack, whose entrypoint is a shell that takes one
	// string (plan 0045): a command for it has to replace the entrypoint.
	Railpack bool
	// Engines is the version an image of a database engine says it carries, by engine: the
	// variable or label the official image sets (engineEnv), cleaned, at most 32 bytes (plan
	// 0042, D). Nothing else of the image's environment is returned.
	Engines map[string]string
	// Runtimes is what a language image says it runs, by runtime (runtimeEnv), as Engines.
	// It is not part of any agent message.
	Runtimes map[string]string
}

// engineEnv is the variable of an official database image that names what it runs.
var engineEnv = map[string]string{"PG_MAJOR": "postgres", "MYSQL_VERSION": "mysql", "REDIS_VERSION": "redis", "MONGO_VERSION": "mongodb"}

// runtimeEnv is the same for an official language image (plan 0059, D8). It is apart from
// Engines, which also says that an image is a database.
var runtimeEnv = map[string]string{"NODE_VERSION": "nodejs", "PYTHON_VERSION": "python", "PHP_VERSION": "php", "RUBY_VERSION": "ruby", "GOLANG_VERSION": "go"}

// clickhouseLabel is what the ClickHouse image has instead.
const clickhouseLabel = "com.clickhouse.build.version"

const (
	maxImageList = 32  // entries kept per list
	maxImageText = 256 // bytes kept per entry
)

// ImageInspect inspects an image by reference or id.
func (c *Client) ImageInspect(ctx context.Context, ref string) (ImageInfo, error) {
	if !validRef(ref) {
		return ImageInfo{}, errors.New("dockerapi: invalid image reference")
	}
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/images/"+ref+"/json", nil)
	if err != nil {
		return ImageInfo{}, err
	}
	if err := statusErr("image inspect", st, body, http.StatusOK); err != nil {
		return ImageInfo{}, err
	}
	var r struct {
		ID           string
		RepoDigests  []string
		Os           string
		Architecture string
		Config       *struct {
			ExposedPorts map[string]json.RawMessage
			Volumes      map[string]json.RawMessage
			Labels       map[string]json.RawMessage
			Env          []string
			Entrypoint   []string
		}
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return ImageInfo{}, fmt.Errorf("dockerapi: image inspect: %w", err)
	}
	if !isImageID(r.ID) {
		return ImageInfo{}, errors.New("dockerapi: image inspect: bad image id")
	}
	info := ImageInfo{ID: r.ID, RepoDigests: capList(r.RepoDigests), OS: agent.CleanText(r.Os, 32), Architecture: agent.CleanText(r.Architecture, 32)}
	if r.Config != nil {
		info.ExposedPorts = capList(sortedKeys(r.Config.ExposedPorts))
		volumes := sortedKeys(r.Config.Volumes)
		info.Volumes = capList(volumes)
		info.VolumesAltered = !slices.Equal(info.Volumes, volumes)
		var reserved []string
		for k := range r.Config.Labels {
			if policy.IsReservedImageLabelKey(k) {
				reserved = append(reserved, k)
			}
		}
		sort.Strings(reserved)
		if raw, ok := r.Config.Labels["org.opencontainers.image.version"]; ok {
			var v string
			if json.Unmarshal(raw, &v) == nil {
				info.Version = agent.CleanText(v, 64)
			}
		}
		engines := map[string]string{}
		for _, kv := range r.Config.Env {
			name, value, _ := strings.Cut(kv, "=")
			if runtime, ok := runtimeEnv[name]; ok {
				if info.Runtimes == nil {
					info.Runtimes = map[string]string{}
				}
				info.Runtimes[runtime] = agent.CleanText(value, 32)
			}
			if engine, ok := engineEnv[name]; ok {
				engines[engine] = agent.CleanText(value, 32)
			}
		}
		if raw, ok := r.Config.Labels[clickhouseLabel]; ok {
			var v string
			if json.Unmarshal(raw, &v) == nil {
				engines["clickhouse"] = agent.CleanText(v, 32)
			}
		}
		if len(engines) > 0 {
			info.Engines = engines
		}
		info.Railpack = slices.Equal(r.Config.Entrypoint, []string{"/bin/bash", "-c"}) &&
			slices.ContainsFunc(r.Config.Env, func(e string) bool { return strings.HasPrefix(e, "RAILPACK_") })
		info.HasReservedLabel = len(reserved) > 0
		info.ReservedLabelKeys = capList(reserved)
	}
	return info, nil
}

// capList cleans each entry (it came from an image or a registry), caps its
// length and keeps at most maxImageList entries.
func capList(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(in), maxImageList))
	for _, v := range in {
		if len(out) == maxImageList {
			break
		}
		out = append(out, agent.CleanText(v, maxImageText))
	}
	return out
}

func sortedKeys(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
