package build

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

type entry struct {
	name, body, link string
	typ              byte
}

func tarOf(es ...entry) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range es {
		if e.typ == 0 {
			e.typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Linkname: e.link}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		_ = tw.WriteHeader(h)
		_, _ = tw.Write([]byte(e.body))
	}
	_ = tw.Close()
	return b.Bytes()
}

func TestTheAnswerOfTheReadIsOnePlainFile(t *testing.T) {
	big := strings.Repeat("a", MaxConfigBytes+1)
	out := entry{name: "out/", typ: tar.TypeDir}
	for name, c := range map[string]struct {
		es    []entry
		data  string
		found bool
		bad   string
	}{
		"missing":          {es: nil},
		"only the folder":  {es: []entry{out}},
		"the file":         {es: []entry{out, {name: "out/serverdock.toml", body: "F"}}, data: "F", found: true},
		"a folder":         {es: []entry{out, {name: "out/a", body: "1"}, {name: "out/b", body: "2"}}, bad: "not a plain file"},
		"a sub folder":     {es: []entry{out, {name: "out/serverdock.toml/", typ: tar.TypeDir}}, bad: "not a plain file"},
		"a link":           {es: []entry{{name: "out/serverdock.toml", typ: tar.TypeSymlink, link: "/etc/passwd"}}, bad: "not a plain file"},
		"twice":            {es: []entry{{name: "out/serverdock.toml", body: "a"}, {name: "out/serverdock.toml", body: "b"}}, bad: "not a plain file"},
		"over the maximum": {es: []entry{{name: "out/serverdock.toml", body: big}}, bad: "over 64 KiB"},
		"at the maximum":   {es: []entry{{name: "out/serverdock.toml", body: big[1:]}}, data: big[1:], found: true},
	} {
		data, found, err := configFromOutput(tarOf(c.es...), "serverdock.toml")
		if c.bad != "" {
			if err == nil || !strings.Contains(err.Error(), c.bad) {
				t.Errorf("%s: %v", name, err)
			}
		} else if err != nil || found != c.found || string(data) != c.data {
			t.Errorf("%s: %v %v %d bytes", name, err, found, len(data))
		}
	}
}

type bytesSource struct {
	b   []byte
	err error
}

func (s bytesSource) Open(context.Context) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s.b)), s.err
}

func TestTheFileInAnUpload(t *testing.T) {
	for name, c := range map[string]struct {
		es    []entry
		data  string
		found bool
		bad   string
	}{
		"missing":         {es: []entry{{name: "other", body: "x"}}},
		"found":           {es: []entry{{name: "ops/", typ: tar.TypeDir}, {name: "ops/c.toml", body: "F"}}, data: "F", found: true},
		"dot slash":       {es: []entry{{name: "./ops/c.toml", body: "F"}}, data: "F", found: true},
		"a link":          {es: []entry{{name: "ops/c.toml", typ: tar.TypeSymlink, link: "x"}}, bad: "not a plain file"},
		"a linked folder": {es: []entry{{name: "ops", typ: tar.TypeSymlink, link: "x"}}, bad: "link or a file"},
		"a folder":        {es: []entry{{name: "ops/c.toml/", typ: tar.TypeDir}}, bad: "not a plain file"},
		"too large":       {es: []entry{{name: "ops/c.toml", body: strings.Repeat("a", MaxConfigBytes+1)}}, bad: "over 64 KiB"},
	} {
		data, found, err := configFromSource(context.Background(), bytesSource{b: tarOf(c.es...)}, "ops/c.toml")
		if c.bad != "" {
			if err == nil || !strings.Contains(err.Error(), c.bad) {
				t.Errorf("%s: %v", name, err)
			}
		} else if err != nil || found != c.found || string(data) != c.data {
			t.Errorf("%s: %v %v %q", name, err, found, data)
		}
	}
	if _, _, err := configFromSource(context.Background(), bytesSource{err: errors.New("gone")}, "c.toml"); err == nil {
		t.Error("an upload that cannot be opened")
	}
	if _, _, err := configFromSource(context.Background(), bytesSource{b: []byte("not a tar, but long enough to be read as a header of one: " + strings.Repeat("x", 600))}, "c.toml"); err == nil {
		t.Error("a broken tar")
	}
}

func TestConfigPaths(t *testing.T) {
	for _, p := range []string{"serverdock.toml", "ops/c.toml", "a/b2"} {
		if err := ValidConfigPath(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, p := range []string{"", "/a", "../a", "a/", "a.", "a_", "-a", "a b", "a[b]"} {
		if ValidConfigPath(p) == nil {
			t.Errorf("%q is taken", p)
		}
	}
	if g := configGlob("serverdock.toml"); g != "serverdock.tom[l]" {
		t.Error(g)
	}
}

const sha40 = "0123456789abcdef0123456789abcdef01234567"

func configRig(file []entry) (*fakeDocker, *Builder) {
	f := &fakeDocker{getent: "140.82.112.3 STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"),
		configTar: tarOf(file...), configLog: "#1 [context src] https://github.com/acme/app.git#main\n#1 0.5 " + sha40 + "\trefs/heads/main\n"}
	return f, newTestBuilder(f, netpolicy.Policy{})
}

// buildArgvs are the argument lists of the image build and of the read of the file.
func buildArgvs(f *fakeDocker) (image, read []string) {
	for _, a := range f.execs {
		if i := slices.Index(a, "--output"); a[0] == "buildctl" && i > 0 {
			if a[i+1] == "type=tar" {
				read = a
			} else {
				image = a
			}
		}
	}
	return image, read
}

func TestTheConfigIsReadBeforeTheBuild(t *testing.T) {
	f, b := configRig([]entry{{name: "out/serverdock.toml", body: "version = 1"}})
	r := req(t)
	r.Commit = ""
	var got string
	r.Config = &ConfigStep{Path: "serverdock.toml", Use: func(data []byte, found bool, q *Request) error {
		if image, _ := buildArgvs(f); image != nil {
			t.Error("the build started before the file was checked")
		}
		got = string(data)
		if q.Commit != sha40 || !found {
			t.Errorf("commit %q found %v", q.Commit, found)
		}
		q.Dockerfile = "docker/Dockerfile"
		return nil
	}}
	var stages []string
	res, err := b.Run(context.Background(), r, NewLogBuffer(nil), func(s string) { stages = append(stages, s) })
	if err != nil {
		t.Fatal(err)
	}
	image, read := buildArgvs(f)
	if got != "version = 1" || res.Commit != sha40 || strings.Join(stages, ",") != "builder,precheck,config,build,load" {
		t.Fatalf("%q %q %v", got, res.Commit, stages)
	}
	if !slices.Contains(read, "context:src=https://github.com/acme/app.git#main") || !slices.Contains(read, "build-arg:CONFIG_GLOB=serverdock.tom[l]") {
		t.Errorf("read %v", read)
	}
	// File and code from the same commit.
	if !slices.ContainsFunc(image, func(a string) bool { return strings.HasPrefix(a, "context=") && strings.HasSuffix(a, "#"+sha40) }) ||
		!slices.Contains(image, "filename=docker/Dockerfile") {
		t.Errorf("image %v", image)
	}
}

func TestABadConfigBuildsNothing(t *testing.T) {
	file := []entry{{name: "out/serverdock.toml", body: "x"}}
	for name, c := range map[string]struct {
		set  func(f *fakeDocker, r *Request)
		want string
	}{
		"refused by the caller": {func(_ *fakeDocker, r *Request) {
			r.Config.Use = func([]byte, bool, *Request) error { return errors.New("serverdock.toml line 3: no") }
		}, "line 3"},
		"buildctl fails": {func(f *fakeDocker, _ *Request) { f.configCode = 1 }, "could not be read from the repository"},
		"a folder": {func(f *fakeDocker, _ *Request) {
			f.configTar = tarOf(entry{name: "out/a", body: "1"})
		}, "not a plain file"},
		"too much output":       {func(f *fakeDocker, _ *Request) { f.configTar = make([]byte, maxConfigOutput+1) }, "over 64 KiB"},
		"the commit is unknown": {func(f *fakeDocker, _ *Request) { f.configLog = "#1 [context src] x\n" }, "commit"},
		"a bad path":            {func(_ *fakeDocker, r *Request) { r.Config.Path = "../x" }, "path"},
		"a setting that cannot be built": {func(_ *fakeDocker, r *Request) {
			r.Config.Use = func(_ []byte, _ bool, q *Request) error { q.Dockerfile = "../x"; return nil }
		}, "cannot be built"},
	} {
		f, b := configRig(file)
		r := req(t)
		r.Commit = ""
		r.Config = &ConfigStep{Path: "serverdock.toml"}
		c.set(f, &r)
		_, err := b.Run(context.Background(), r, NewLogBuffer(nil), nil)
		var bf *Failure
		if !errors.As(err, &bf) || bf.Code != CodeConfig || !strings.Contains(bf.Msg, c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if image, _ := buildArgvs(f); image != nil {
			t.Errorf("%s: built %v", name, image)
		}
	}
}

// The same reader serves a preview's Compose file, and does not call it serverdock.toml.
func TestReadRepoFileNamesNoConfigFile(t *testing.T) {
	for want, set := range map[string]func(*fakeDocker){
		"the file is over 64 KiB": func(f *fakeDocker) { f.configTar = make([]byte, maxConfigOutput+1) },
		"the file is not a plain file (a folder, or a link that does not lead to a file)": func(f *fakeDocker) { f.configTar = tarOf(entry{name: "out/a", body: "1"}) },
	} {
		f, b := configRig(nil)
		set(f)
		_, _, err := b.ReadRepoFile(context.Background(), req(t), "compose.yaml", NewLogBuffer(nil))
		if err == nil || err.Error() != want {
			t.Errorf("%v, want %q", err, want)
		}
	}
}

func TestAMissingFileBuildsAsBefore(t *testing.T) {
	f, b := configRig(nil)
	r := req(t)
	found := true
	r.Config = &ConfigStep{Path: "serverdock.toml", Use: func(_ []byte, ok bool, _ *Request) error { found = ok; return nil }}
	if _, err := b.Run(context.Background(), r, NewLogBuffer(nil), nil); err != nil {
		t.Fatal(err)
	}
	if image, _ := buildArgvs(f); image == nil || found {
		t.Fatalf("image %v found %v", image, found)
	}
}

func uploadRequest(src Source) Request {
	return Request{Source: src, Dockerfile: "Dockerfile", ContextDir: "app", Tag: "serverdock.invalid/s7:b3"}
}

func TestAnUploadIsFedToTarAndBuiltFromThere(t *testing.T) {
	f, b := configRig(nil)
	plain := tarOf(entry{name: "app/serverdock.toml", body: "version = 1"}, entry{name: "app/Dockerfile", body: "FROM scratch"})
	r := uploadRequest(bytesSource{b: plain})
	var got string
	r.Config = &ConfigStep{Path: "app/serverdock.toml", Use: func(d []byte, _ bool, _ *Request) error { got = string(d); return nil }}
	var stages []string
	if _, err := b.Run(context.Background(), r, NewLogBuffer(nil), func(s string) { stages = append(stages, s) }); err != nil {
		t.Fatal(err)
	}
	if got != "version = 1" || !bytes.Equal(f.stdin, plain) || strings.Join(stages, ",") != "builder,config,build,load" {
		t.Fatalf("%q %d %v", got, len(f.stdin), stages)
	}
	image, read := buildArgvs(f)
	if read != nil || !slices.Contains(image, "context=/tmp/sd-upload/app") || !slices.Contains(image, "dockerfile=/tmp/sd-upload/app") {
		t.Errorf("%v %v", read, image)
	}
	var seq []string
	for _, a := range f.execs {
		seq = append(seq, a[0])
		if a[0] == "getent" {
			t.Error("there is no repository host to check")
		}
	}
	// Emptied, filled, built, removed.
	if i := slices.Index(seq, "tar"); i < 1 || seq[i-1] != "sh" || !slices.Contains(seq[i:], "rm") {
		t.Errorf("%v", seq)
	}
}

func TestAnUploadThatCannotBeUnpackedIsNotBuilt(t *testing.T) {
	for name, set := range map[string]func(*fakeDocker, *Request){
		"tar fails":      func(f *fakeDocker, _ *Request) { f.tarCode = 2 },
		"cannot be read": func(_ *fakeDocker, r *Request) { r.Source = bytesSource{err: errors.New("gone")} },
	} {
		f, b := configRig(nil)
		r := uploadRequest(bytesSource{b: tarOf()})
		set(f, &r)
		_, err := b.Run(context.Background(), r, NewLogBuffer(nil), nil)
		var bf *Failure
		if !errors.As(err, &bf) || bf.Code != CodeBuild {
			t.Errorf("%s: %v", name, err)
		}
		if image, _ := buildArgvs(f); image != nil {
			t.Errorf("%s: built", name)
		}
	}
}

func TestAnUploadRequestNamesNoRepository(t *testing.T) {
	r := uploadRequest(bytesSource{})
	if _, err := r.Argv(); err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(*Request){
		"a repository": func(r *Request) { r.Repo = Repo{URL: "https://github.com/a/b"} },
		"a branch":     func(r *Request) { r.Ref = "main" },
		"a commit":     func(r *Request) { r.Commit = sha40 },
		"a token":      func(r *Request) { r.Username, r.Token = "u", "t" },
		"a bad folder": func(r *Request) { r.ContextDir = "../x" },
	} {
		q := r
		set(&q)
		if _, err := q.Argv(); err == nil {
			t.Error(name)
		}
	}
}

// Arguments and secrets of the file reach buildctl as options and environment, never as a
// value in the argument list, and are blanked in the log.
func TestBuildArgumentsAndSecrets(t *testing.T) {
	const secret = "npm-SECRET-value-123"
	f, b := configRig([]entry{{name: "out/serverdock.toml", body: "x"}})
	f.buildOut = "#5 0.1 the token is " + secret + " ok\n"
	r := req(t)
	r.Commit = sha40
	r.Config = &ConfigStep{Path: "serverdock.toml", Use: func(_ []byte, _ bool, q *Request) error {
		q.BuildArgs = map[string]string{"B": "2", "A": "1"}
		q.BuildSecrets = []BuildSecret{{Name: "NPM_TOKEN", Value: secret}, {Name: "PATH", Value: "other-value-9999"}}
		return nil
	}}
	log := NewLogBuffer(nil)
	if _, err := b.Run(context.Background(), r, log, nil); err != nil {
		t.Fatal(err)
	}
	image, read := buildArgvs(f)
	line := strings.Join(image, " ")
	if !strings.Contains(line, "--opt build-arg:A=1 --opt build-arg:B=2 --secret id=NPM_TOKEN,env=SD_BUILD_SECRET_1 --secret id=PATH,env=SD_BUILD_SECRET_2") ||
		strings.Contains(line, secret) || strings.Contains(strings.Join(read, " "), "build-arg:A") {
		t.Fatalf("%s", line)
	}
	for i, a := range f.execs {
		env := strings.Join(f.envs[i], " ")
		isImage := a[0] == "buildctl" && slices.Equal(a, image)
		if isImage != strings.Contains(env, "SD_BUILD_SECRET_1="+secret) {
			t.Errorf("env of %v", a)
		}
	}
	if text, _ := log.Text(); strings.Contains(text, secret) || !strings.Contains(text, "the token is [redacted] ok") {
		t.Errorf("%s", text)
	}
}

func TestALogThatCannotBeBlankedIsNotKept(t *testing.T) {
	for name, secret := range map[string]string{"short": "pw1", "lines": "first-line-value\nsecond-line-value"} {
		f, b := configRig([]entry{{name: "out/serverdock.toml", body: "x"}})
		f.buildOut, f.buildCode = "#5 0.1 pw1 first-line-value\n#5 0.2 second-line-value\n", 1
		r := req(t)
		r.Commit = sha40
		r.Config = &ConfigStep{Path: "serverdock.toml", Use: func(_ []byte, _ bool, q *Request) error {
			q.BuildSecrets = []BuildSecret{{Name: "X", Value: secret}}
			return nil
		}}
		log := NewLogBuffer(nil)
		_, err := b.Run(context.Background(), r, log, nil)
		text, _ := log.Text()
		all := text + " " + err.Error() + " " + strings.Join(log.Tail(20), " ")
		if strings.Contains(all, "line-value") || strings.Contains(all, "pw1 ") || !strings.Contains(text, "not kept") {
			t.Errorf("%s: %s", name, all)
		}
	}
}

func TestTheMostArgumentsAndSecretsFitOneExec(t *testing.T) {
	r := req(t)
	r.Username, r.Token = "x-access-token", "ghs_SECRETSECRETSECRET123"
	r.BuildArgs = map[string]string{}
	for i := range MaxBuildArgs {
		r.BuildArgs["ARG"+strconv.Itoa(i)] = strings.Repeat("v", MaxBuildArgBytes-5)
	}
	for i := range MaxBuildSecrets {
		r.BuildSecrets = append(r.BuildSecrets, BuildSecret{Name: "S" + strconv.Itoa(i), Value: strings.Repeat("s", MaxBuildArgBytes)})
	}
	for name, q := range map[string]Request{"git": r, "upload": {Source: bytesSource{}, Dockerfile: "Dockerfile", Tag: r.Tag, BuildArgs: r.BuildArgs, BuildSecrets: r.BuildSecrets}} {
		argv, err := q.Argv()
		if err != nil || len(argv) > dockerapi.MaxExecArgs || len(q.Env()) > dockerapi.MaxExecEnv {
			t.Fatal(name, err, len(argv), len(q.Env()))
		}
		for _, a := range append(argv, q.Env()...) {
			if len(a) > dockerapi.MaxExecArg {
				t.Errorf("%s: an argument of %d bytes", name, len(a))
			}
		}
	}
	for name, set := range map[string]func(*Request){
		"17 arguments": func(q *Request) { q.BuildArgs = maps.Clone(r.BuildArgs); q.BuildArgs["ONE_MORE"] = "" },
		"7 secrets":    func(q *Request) { q.BuildSecrets = append(slices.Clone(r.BuildSecrets), BuildSecret{Name: "Z"}) },
		"BUILDKIT":     func(q *Request) { q.BuildArgs = map[string]string{"BuildKit_Syntax": "x"} },
		"a long value": func(q *Request) { q.BuildArgs = map[string]string{"A": strings.Repeat("v", MaxBuildArgBytes)} },
		"a long secret": func(q *Request) {
			q.BuildSecrets = []BuildSecret{{Name: "A", Value: strings.Repeat("v", MaxBuildArgBytes+1)}}
		},
		"the git secret": func(q *Request) { q.BuildSecrets = []BuildSecret{{Name: "GIT_AUTH_TOKEN", Value: "x"}} },
		"a comma":        func(q *Request) { q.BuildSecrets = []BuildSecret{{Name: "A,src=/etc/passwd", Value: "x"}} },
	} {
		q := r
		set(&q)
		if _, err := q.Argv(); err == nil {
			t.Error(name)
		}
	}
}

// A tag as the branch gives no commit to pin: without a file it builds as it did before
// (systems S1). With one it is refused, in TestABadConfigBuildsNothing.
func TestATagWithoutAFileBuildsUnpinned(t *testing.T) {
	f, b := configRig(nil)
	f.configLog = "#1 [context src] x\n"
	r := req(t)
	r.Commit = ""
	r.Config = &ConfigStep{Path: "serverdock.toml"}
	res, err := b.Run(context.Background(), r, NewLogBuffer(nil), nil)
	if err != nil || res.Commit != "" {
		t.Fatalf("%v %q", err, res.Commit)
	}
}

// A fetch that failed is not said to be the file's fault (systems nit 6).
func TestAFailedFetchIsNotBlamedOnTheFile(t *testing.T) {
	f, b := configRig(nil)
	f.configCode, f.configLog = 1, "ERROR: failed to solve: failed to fetch remote https://github.com/acme/app.git: exit status 128\n"
	r := req(t)
	r.Config = &ConfigStep{Path: "serverdock.toml"}
	_, err := b.Run(context.Background(), r, NewLogBuffer(nil), nil)
	var bf *Failure
	if !errors.As(err, &bf) || bf.Code != CodeBuild || strings.Contains(bf.Msg, "could not be read") {
		t.Fatalf("%v", err)
	}
}
