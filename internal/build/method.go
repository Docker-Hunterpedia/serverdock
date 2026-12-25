package build

// Method is how a service is built (plan 0045): builds.method and git_sources.method.
type Method string

// The methods. Only the Dockerfile one builds today; Railpack is track 45-D.
const (
	MethodDockerfile Method = "dockerfile"
	MethodRailpack   Method = "railpack"
)

// Place is where a build runs (plan 0045): Server is "" for this server, Arch the
// processor the image is built for. Track 45-C chooses it.
type Place struct {
	Server string
	Arch   string
}
