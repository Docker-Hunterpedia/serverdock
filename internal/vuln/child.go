package vuln

import (
	"context"
	"errors"
	"io"
	"io/fs"

	"github.com/Docker-Hunterpedia/serverdock/internal/child"
)

// ChildArg is the argument of the process that reads the list.
const ChildArg = "vuln-read-child"

// ChildMain is that process.
func ChildMain(stdin io.Reader, stdout io.Writer) int {
	return child.Serve(stdin, stdout, func(t Task) Answer {
		a, err := Run(t)
		if err != nil {
			// Only fixed words leave the child: an error may name a path or quote the file.
			a = Answer{Findings: []Finding{}, Error: ErrFormat.Error()}
			for _, known := range []error{ErrTooBig, ErrRelease} {
				if errors.Is(err, known) {
					a.Error = known.Error()
				}
			}
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
				a.Error = "a file could not be read"
			}
		}
		return a
	})
}

// Read runs the check in a child.
func Read(ctx context.Context, t Task) (Answer, error) {
	var a Answer
	if err := child.Run(ctx, ChildArg, t, &a, MaxAnswer); err != nil {
		return Answer{}, err
	}
	if a.Error != "" {
		return Answer{}, errors.New(a.Error)
	}
	return a, nil
}
