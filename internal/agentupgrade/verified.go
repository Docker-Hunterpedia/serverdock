package agentupgrade

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// writeVerified copies r into path (new file, never through a link), reading at most size+1
// bytes, and checks the size and SHA-256 against the manifest.
func writeVerified(r io.Reader, path string, bf release.File) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o700)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(r, bf.Size+1))
	if err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if n != bf.Size || hex.EncodeToString(h.Sum(nil)) != bf.SHA256 {
		return fmt.Errorf("the file does not match the manifest")
	}
	return nil
}
