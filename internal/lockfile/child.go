package lockfile

import (
	"context"
	"io"

	"github.com/Docker-Hunterpedia/serverdock/internal/child"
)

// ChildArg is the argument of the process that reads the lock files.
const ChildArg = "lock-read-child"

const maxAnswer = 2 << 20

// ChildMain is that process.
func ChildMain(stdin io.Reader, stdout io.Writer) int { return child.Serve(stdin, stdout, Run) }

// ReadInChild reads the files in a child.
func ReadInChild(ctx context.Context, t Task) (Answer, error) {
	var a Answer
	err := child.Run(ctx, ChildArg, t, &a, maxAnswer)
	return a, err
}
