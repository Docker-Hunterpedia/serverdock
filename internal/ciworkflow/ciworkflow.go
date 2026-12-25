// Package ciworkflow writes the GitHub Actions workflow that builds an app's image and
// asks ServerDock to deploy it (docs/plans/0045, 45-E). ServerDock writes nothing to
// GitHub: a person saves the file.
package ciworkflow

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
)

// The repository secrets the file reads. No value is ever in the file.
const (
	SecretURL    = "SERVERDOCK_HOOK_URL"
	SecretSecret = "SERVERDOCK_HOOK_SECRET"
)

// Checkout is the one foreign action, pinned to the commit of its release.
const (
	Checkout        = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
	CheckoutVersion = "v7.0.1"
)

// Params is what the file is written for. Arch is the processor of the app's server.
// Folder is the context in the repository; Dockerfile is the path inside it, as for Git apps.
type Params struct {
	Project, Service                  string
	Image, Branch, Dockerfile, Folder string
	Arch                              string
}

var (
	imageRe = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^ghcr\.io(/[a-z0-9]+([._-]+[a-z0-9]+)*){2,}$`)
	})
	wordRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9._/-]{1,200}$`) })
	nameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}$`) })
)

// Name is what the environment and the file of one app are called. Neither name holds a
// dot, so two apps never share one.
func Name(project, service string) string { return "serverdock-" + project + "." + service }

// File is where the workflow is saved.
func File(project, service string) string {
	return ".github/workflows/" + Name(project, service) + ".yml"
}

// CheckImage refuses everything but a repository of GitHub's registry, without tag or digest.
func CheckImage(image string) error {
	if len(image) > 200 || !imageRe().MatchString(image) {
		return errors.New("image must be ghcr.io/<owner>/<name> in lowercase, without a tag or digest")
	}
	return nil
}

// CheckBranch refuses a name that is not plain: nothing is quoted or escaped.
func CheckBranch(branch string) error {
	if !wordRe().MatchString(branch) || strings.HasPrefix(branch, "-") || strings.HasPrefix(branch, "/") || strings.Contains(branch, "..") {
		return errors.New("branch may hold only letters, digits and . _ / -")
	}
	return nil
}

// CheckPath refuses a path that is not plain or that leaves the repository.
func CheckPath(what, p string) error {
	if !wordRe().MatchString(p) || strings.HasPrefix(p, "-") || strings.HasPrefix(p, "/") {
		return fmt.Errorf("%s must be a path in the repository of letters, digits and . _ / -", what)
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == ".." {
			return fmt.Errorf("%s must not leave the repository", what)
		}
	}
	return nil
}

// Generate returns the workflow file.
func Generate(p Params) (string, error) {
	if !nameRe().MatchString(p.Project) || !nameRe().MatchString(p.Service) {
		return "", errors.New("the app's name cannot be written into a workflow")
	}
	runner := map[string]string{"amd64": "ubuntu-24.04", "arm64": "ubuntu-24.04-arm"}[p.Arch]
	if runner == "" {
		return "", errors.New("arch must be amd64 or arm64")
	}
	for _, err := range []error{CheckImage(p.Image), CheckBranch(p.Branch), CheckPath("dockerfile", p.Dockerfile), CheckPath("context", p.Folder)} {
		if err != nil {
			return "", err
		}
	}
	return strings.NewReplacer(
		"@NAME@", Name(p.Project, p.Service), "@APP@", p.Project+"/"+p.Service, "@BRANCH@", p.Branch, "@RUNNER@", runner,
		"@CHECKOUT@", Checkout, "@VERSION@", CheckoutVersion, "@IMAGE@", p.Image, "@DOCKERFILE@", path.Join(p.Folder, p.Dockerfile), "@CONTEXT@", p.Folder,
		"@URL@", SecretURL, "@SECRET@", SecretSecret,
	).Replace(workflow), nil
}

// workflow runs on a push of the deploy branch and on nothing else, so a pull request,
// from a fork or not, never starts it.
const workflow = `# Written by ServerDock for the app @APP@. ServerDock does not change this file.
# Keep both secrets in the environment "@NAME@" and limit it to the branch "@BRANCH@":
# without that limit, everyone who can push to the repository can deploy. With it, everyone
# who can push to that branch still can, and can read both secrets: protect the branch too.
name: ServerDock deploy @APP@
on:
  push:
    branches: ["@BRANCH@"]
permissions:
  contents: read
  packages: write
concurrency:
  group: @NAME@
  cancel-in-progress: true
jobs:
  deploy:
    runs-on: @RUNNER@ # the processor of the app's server
    timeout-minutes: 30
    environment: @NAME@ # holds both secrets
    steps:
      - uses: @CHECKOUT@ # @VERSION@
        with:
          persist-credentials: false
      - name: Build and push
        env:
          GH_TOKEN: ${{ github.token }}
          IMAGE: "@IMAGE@"
        run: |
          echo "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
          docker build -t "$IMAGE:$GITHUB_SHA" -f "@DOCKERFILE@" "@CONTEXT@"
          docker push "$IMAGE:$GITHUB_SHA"
          # the digest the registry gave
          ref=$(docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$IMAGE:$GITHUB_SHA" | grep -m1 -F "$IMAGE@sha256:")
          echo "IMAGE_REF=$ref" >> "$GITHUB_ENV"
      - name: Queue the deploy
        env:
          HOOK_URL: ${{ secrets.@URL@ }}
          HOOK_SECRET: ${{ secrets.@SECRET@ }}
        run: |
          : "${HOOK_URL:?add the secret @URL@ to the environment @NAME@}"
          : "${HOOK_SECRET:?add the secret @SECRET@ to the environment @NAME@}"
          # hide the panel's address in a public log
          h=${HOOK_URL#*://}; h=${h%%/*}
          echo "::add-mask::$h"
          echo "::add-mask::${h%:*}"
          body="{\"image\":\"$IMAGE_REF\",\"commit\":\"$GITHUB_SHA\"}"
          ts=$(date +%s)
          id="gh-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
          sig=$(printf '%s.%s.%s' "$ts" "$id" "$body" | openssl dgst -sha256 -hmac "$HOOK_SECRET" | sed 's/^.*= //')
          if ! answer=$(curl -sS --fail --max-time 30 --retry 3 -X POST "$HOOK_URL" \
            -H "Content-Type: application/json" -H "X-ServerDock-Timestamp: $ts" -H "X-ServerDock-Delivery: $id" \
            -H "X-ServerDock-Signature: sha256=$sig" --data-binary "$body"); then
            echo "ServerDock did not take the request. 401: wrong address or secret, or a wrong clock. 429: too many requests."
            exit 1
          fi
          # The job log may be public: nothing of a refusal is printed.
          echo "$answer" | jq -c '{accepted, ignored, status: .results[0].data.status, deploy: .results[0].data.deploy}'
          if ! echo "$answer" | jq -e '.accepted == 1 or .ignored == "already received"' > /dev/null; then
            echo "ServerDock refused the deploy: ServerDock shows the reason on the app's Builds page."
            exit 1
          fi
          echo "ServerDock has the request. The result is there."
`
