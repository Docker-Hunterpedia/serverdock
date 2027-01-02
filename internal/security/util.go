package security

import (
	"fmt"
	"net/http"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/child"
)

var errMemory = child.ErrMemory

func sprintf(format, a string) string { return fmt.Sprintf(format, a) }

func httpTime(s string) (time.Time, error) { return http.ParseTime(s) }

// cut cleans a text from outside: one line, no controls, at most max characters.
func cut(s string, max int) string { return agent.CleanText(s, max) }
