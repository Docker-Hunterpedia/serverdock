package hub

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// A log stream that the agent closes ends with io.EOF; one that ends because the
// connection was lost does not, so that nothing takes what came for all of it.
func TestLogStreamEndOfALostConnection(t *testing.T) {
	for name, lost := range map[string]bool{"the agent closes the stream": false, "the connection is lost": true} {
		s, agentSide := pipeSession(t, name[4:9])
		got := make(chan error, 1)
		go func() {
			st, err := agentSide.AcceptStream()
			for err == nil {
				br := bufio.NewReader(st)
				line, _ := br.ReadString('\n')
				if strings.Contains(line, `"logs"`) {
					_, _ = io.WriteString(st, "half a li")
					if lost {
						<-got
						agentSide.Close()
					} else {
						st.Close()
					}
					return
				}
				st.Close() // the hello
				st, err = agentSide.AcceptStream()
			}
		}()
		rc, err := s.Logs(context.Background(), "web-1", 10)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 64)
		n, err := io.ReadAtLeast(rc, buf, len("half a li"))
		if err != nil || string(buf[:n]) != "half a li" {
			t.Fatalf("%s: %q %v", name, buf[:n], err)
		}
		if lost {
			got <- nil
		}
		_, err = io.ReadAll(rc)
		if lost != errors.Is(err, io.ErrUnexpectedEOF) || (!lost && err != nil) {
			t.Errorf("%s: the end is %v", name, err)
		}
		rc.Close()
	}
}
