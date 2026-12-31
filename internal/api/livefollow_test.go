package api

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// The agent's reading of a followed container and the live route's, together: a line on one
// output that never ends holds back nothing of the other, and a secret across the places
// where that line is cut is not shown in part.
func TestLiveFollowWithALineThatNeverEnds(t *testing.T) {
	const value = "SECRET-XYZ-0123456789"
	// Colour codes: the line is as good as empty once cleaned, so what would show is its end.
	noise := func(n int) string { return strings.Repeat("\x1b[0m", n/4) + strings.Repeat("a", n%4) }
	for name, at := range map[string]int{
		"across the cut of the live reader": 64<<10 - 6,
		"across the cut of the agent":       65<<10 - 6,
	} {
		line := noise(at) + value + noise(64<<10)
		sock := filepath.Join(testbin.ShortDir(t), "d.sock")
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/_ping") {
				w.Header().Set("Api-Version", "1.47")
				return
			}
			if strings.HasSuffix(r.URL.Path, "/json") {
				_, _ = io.WriteString(w, `{"Id":"`+strings.Repeat("a", 64)+`","Config":{"Tty":false}}`)
				return
			}
			frame := func(stream byte, s string) {
				h := [8]byte{stream}
				binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
				_, _ = w.Write(append(h[:], s...))
			}
			frame(1, line[:16<<10])
			for i := range 300 {
				frame(2, "ERROR: the database is gone\n")
				// The long line goes on between the other output's lines, and never ends.
				if from := (i/60 + 1) * 16 << 10; i%60 == 0 && from < len(line) {
					frame(1, line[from:min(from+16<<10, len(line))])
				}
			}
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		})}
		go func() { _ = srv.Serve(ln) }()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(dockerapi.New(sock).Logs(ctx, strings.Repeat("a", 64), 100, pw))
		}()
		lines := make(chan string, 1024)
		rd := redact.New(value)
		go readLiveLines(ctx, pr, func(s string) string {
			return agent.CleanLogText(rd.String(strings.ReplaceAll(s, "\x1b[0m", "")), liveLineMax)
		}, lines)
		errs, long := 0, 0
		for errs < 300 || long < 1 {
			select {
			case got := <-lines:
				switch {
				case got == "ERROR: the database is gone":
					errs++
				case strings.Contains(got, "SECRET"):
					t.Fatalf("%s: a part of the value is shown: %.60q", name, got)
				default:
					long++
				}
			case <-ctx.Done():
				t.Fatalf("%s: %d of 300 lines of the other output, %d of the long one", name, errs, long)
			}
		}
		cancel()
		_ = pr.Close()
		_ = srv.Close()
	}
}
