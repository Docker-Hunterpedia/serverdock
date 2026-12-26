package build

// A folder of a repository without a Dockerfile (plan 0043, C; proven by C1, see
// static_integration_test.go): ServerDock's own constant Dockerfile copies the folder, as
// the named context "src", into an empty image.

const (
	staticDockerfile = "FROM scratch\nCOPY --from=src / /site/\n"
	staticSrcDir     = "/tmp/sd-src" // in the BuildKit container
	// StaticImageDir is the folder of the built image that holds the site.
	StaticImageDir = "/site"
)

// staticPrepareArgv writes the constant Dockerfile into the builder. No user text is in it.
func staticPrepareArgv() []string {
	return []string{"sh", "-c", "mkdir -p " + staticSrcDir + " && printf '%s' '" + staticDockerfile + "' > " + staticSrcDir + "/Dockerfile"}
}
