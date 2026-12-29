//go:build integration

package backup

import (
	"bufio"
	"bytes"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/loadfile"
)

// filtered is what the job hands the loading program.
func filtered(t *testing.T, kind string, dump []byte, w *bytes.Buffer) (loadfile.Text, error) {
	t.Helper()
	if kind == loadfile.MySQLSQL {
		return loadfile.MySQLText(bufio.NewReader(bytes.NewReader(dump)), w)
	}
	return loadfile.PostgresText(bufio.NewReader(bytes.NewReader(dump)), w)
}
