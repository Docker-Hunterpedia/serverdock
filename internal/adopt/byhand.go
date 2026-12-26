package adopt

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Plan 0044, D (SHOULD 5): the commands that bring an old app back by hand, kept in a file
// beside the database. The page that shows them is of no use when ServerDock does not start,
// and a restored archive from before the adoption knows nothing of the stopped old app. The
// file holds names only. It is written before the first stop and removed when the adoption is
// closed or given back.

const (
	byHandDir = "adoptions"
	// byHandMax bounds what is read back: 20 containers of two short lines each fit easily.
	byHandMax = 16 << 10
)

func byHandPath(data string, adoption int64) string {
	return filepath.Join(data, byHandDir, strconv.FormatInt(adoption, 10)+".txt")
}

// writeByHand writes the file of an adoption, whole or not at all, and on disk when it
// returns. commands are in start order.
func writeByHand(data string, adoption int64, source, project string, commands []string) error {
	dir := filepath.Join(data, byHandDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	text := fmt.Sprintf("Adoption %d: %s into project %s.\nIf ServerDock does not work, these commands bring the old app back, in this order.\nStop the containers of the new project first, so that the two never run at once.\n\n%s\n",
		adoption, agent.CleanText(source, 128), agent.CleanText(project, 64), strings.Join(commands, "\n"))
	f, err := os.CreateTemp(dir, "new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // after the rename there is nothing to remove
	_, err = f.WriteString(text)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), byHandPath(data, adoption))
	}
	if err == nil {
		err = store.SyncDir(dir)
	}
	if err == nil {
		err = store.SyncDir(data)
	}
	return err
}

// RemoveByHand removes an adoption's file. A file that is not there is fine.
func RemoveByHand(data string, adoption int64) error {
	if err := os.Remove(byHandPath(data, adoption)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// PrintByHand writes every adoption's file in data to w, for `serverdock state restore`.
// Nothing there: nothing is written.
func PrintByHand(w io.Writer, data string) error {
	files, err := filepath.Glob(filepath.Join(data, byHandDir, "*.txt"))
	if err != nil {
		return err
	}
	slices.Sort(files)
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(f, byHandMax))
		f.Close()
		if err != nil {
			return err
		}
		fmt.Fprintln(w, "\nAn app was being adopted, or was adopted and not closed. Its old containers may be stopped:")
		for _, line := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
			fmt.Fprintln(w, "  "+agent.CleanText(line, 400))
		}
	}
	return nil
}
