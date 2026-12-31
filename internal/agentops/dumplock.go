package agentops

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A dump that gave up on a locked table (plan 0067): how it is known, and which table.

// lockQueryTimeout bounds the one question after such a dump.
const lockQueryTimeout = 30 * time.Second

// gaveUpOnALock says that a failed dump ended because a table stayed locked: it ran at least
// as long as it waits for a lock, and its error says so. Both, because a table's name can
// hold any text.
func gaveUpOnALock(d DumpSpec, ran time.Duration, stderr string) bool {
	if d.LockWaitS < 1 || ran < time.Duration(d.LockWaitS)*time.Second {
		return false
	}
	switch d.Engine {
	case "postgres":
		return strings.Contains(stderr, "statement timeout") && strings.Contains(stderr, "LOCK TABLE")
	case "mysql":
		return strings.Contains(stderr, "(1205)") || strings.Contains(stderr, "error: 1205") || strings.Contains(stderr, "Error 1205")
	}
	return false
}

// lockedSentence asks the database which tables are locked now and says it. The lock may be
// gone by then, or be another one: the words are "is locked", not "was the cause".
func (h *handlers) lockedSentence(ctx context.Context, a BackupArgs) string {
	const advice = " Look for a migration or a transaction that was left open, then run the backup again."
	schema, table, n, ok := h.lockedTable(ctx, a)
	if !ok {
		return "A table was locked." + advice
	}
	s := fmt.Sprintf("Table %s (schema %s) is locked", quoteTable(table), quoteTable(schema))
	if n > 1 {
		s += fmt.Sprintf(", and %d more", n-1)
	}
	return s + "." + advice
}

func (h *handlers) lockedTable(ctx context.Context, a BackupArgs) (schema, table string, n int64, ok bool) {
	if len(a.Dump.LockCmd) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, lockQueryTimeout)
	defer cancel()
	id, err := h.Docker.ExecCreate(ctx, a.Container, a.Dump.LockCmd, a.Dump.Env)
	if err != nil {
		return
	}
	var out, stderr stderrTail
	if code, err := h.Docker.ExecStart(ctx, id, &out, &stderr); err != nil || code != 0 {
		return
	}
	var row []json.RawMessage
	if json.Unmarshal([]byte(strings.TrimSpace(out.String())), &row) != nil || len(row) != 3 ||
		json.Unmarshal(row[0], &schema) != nil || json.Unmarshal(row[1], &table) != nil || json.Unmarshal(row[2], &n) != nil || table == "" || n < 1 {
		return "", "", 0, false
	}
	return schema, table, n, true
}

// maxQuotedName is how many bytes of a schema's or table's name are said.
const maxQuotedName = 64

// quoteTable makes a name, which is data of the app, safe to say in an error and an alert:
// letters with their vowel marks, digits, _ $ - and spaces stay, everything else is "?" (a dot too, so that no chat
// program makes a link of it), cut between characters.
func quoteTable(name string) string {
	var b strings.Builder
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.In(r, unicode.Mn, unicode.Mc) && !strings.ContainsRune("_$- ", r) {
			r = '?'
		}
		if b.Len()+utf8.RuneLen(r) > maxQuotedName {
			break
		}
		b.WriteRune(r)
	}
	return `"` + b.String() + `"`
}
