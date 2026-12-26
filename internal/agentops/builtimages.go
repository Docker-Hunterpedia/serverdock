package agentops

import (
	"regexp"
	"sync"
)

// The requests of image_in and built_images_remove (plan 0045).

// ImageInArgs is the request of image_in: the name the image gets on this server.
type ImageInArgs struct {
	Ref string `json:"ref"`
}

var builtRefRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^serverdock\.invalid/s[1-9][0-9]{0,17}:b[1-9][0-9]{0,17}$`)
})

// Check refuses every name but ServerDock's own for a built image.
func (a ImageInArgs) Check() error {
	if !builtRefRe().MatchString(a.Ref) {
		return errArgs
	}
	return nil
}

// BuiltImagesRemoveArgs is the request of built_images_remove: the built images of one
// service with a build number below Below go, except those in Keep (image ids). Below is the
// number of the service's oldest build that has not ended, otherwise its next number; Keep
// holds the images of queued and running deploys too. The panel reads both in one read
// transaction.
type BuiltImagesRemoveArgs struct {
	Service int64    `json:"service"`
	Below   int64    `json:"below"`
	Keep    []string `json:"keep,omitempty"`
}

// maxKeepImages is above the most versions a service keeps.
const maxKeepImages = 32

// Check refuses a request without a service or a bound, or with a keep list that is not
// image ids.
func (a BuiltImagesRemoveArgs) Check() error {
	if a.Service <= 0 || a.Below <= 0 || len(a.Keep) > maxKeepImages {
		return errArgs
	}
	for _, id := range a.Keep {
		if !imageIDRe().MatchString(id) {
			return errArgs
		}
	}
	return nil
}
