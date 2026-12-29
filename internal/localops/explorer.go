package localops

// The data explorer (plan 0047, C). What keeps it read only is the database: both ops work
// through an account that may read and nothing else (explorer_account makes it, as the
// administrator). Every statement is a constant of this package; a name of a schema, table or
// key reaches the database only as a value that the database quotes itself. Rows, keys and
// values are other people's data: no error of these ops holds a word of the database's.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

const (
	// explorerWait is the limit outside the database, whose own is 10 seconds.
	explorerWait = 15 * time.Second
	// accountWait is how long making and removing the account are waited for: every statement
	// there has a limit of the database's own, which ends first.
	accountWait = 4 * time.Minute
	// explorerOutput bounds what of a client program is kept.
	explorerOutput = 4 << 20

	explorerStopped  = "stopped after 10 seconds"
	explorerCut      = "stopped after 15 seconds"
	explorerUnread   = "the database cannot read this table: use your own client"
	explorerLoading  = "the database is still loading its data, try again"
	explorerNoAnswer = "the database did not answer the question"
	explorerNotRead  = "the database does not let the read-only account read this"
	explorerWrites   = "reading this view makes the app's code write, which the explorer never allows"
)

type limited struct {
	b   bytes.Buffer // not embedded: io.Copy would use its ReadFrom and pass the limit
	cut bool
}

func (l *limited) Write(p []byte) (int, error) {
	if room := explorerOutput - l.b.Len(); len(p) > room {
		l.b.Write(p[:max(room, 0)])
		l.cut = true
	} else {
		l.b.Write(p)
	}
	return len(p), nil
}

func (l *limited) String() string { return l.b.String() }

type clientRun struct {
	out, errText string
	code         int
	cut          bool // there was more output than is kept
}

// An exec's environment entry holds at most dockerapi.MaxExecArg bytes, so a script travels
// in up to five of them, which the client reads as its input (sqlDoc).
const (
	sqlPart  = dockerapi.MaxExecArg - 16
	sqlParts = 5
	// sqlDoc gives the script to the client as its input. A here-document, so that the client
	// is the exec's own process: a client below a shell, when both are ended and the shell
	// goes first, passes to the container's process 1, and PostgreSQL takes the death of
	// such a child for a crash and restarts itself.
	sqlDoc = " <<SDEOF\n$SD_SQL$SD_SQL1$SD_SQL2$SD_SQL3$SD_SQL4\nSDEOF"
)

// splitScript puts the script of env into its parts. A part ends between two characters: the
// environment goes to Docker as JSON. false: it is too long.
func splitScript(env []string) ([]string, bool) {
	out := make([]string, 0, len(env)+sqlParts)
	for _, e := range env {
		script, ok := strings.CutPrefix(e, "SD_SQL=")
		if !ok {
			out = append(out, e)
			continue
		}
		for i := 0; ; i++ {
			n := min(len(script), sqlPart)
			for n < len(script) && n > 0 && !utf8.RuneStart(script[n]) {
				n--
			}
			if i == sqlParts {
				break
			}
			name := "SD_SQL"
			if i > 0 {
				name += strconv.Itoa(i)
			}
			// Every part is set, also an empty one: a variable of that name that the container
			// has of its own never becomes part of the script.
			out = append(out, name+"="+script[:n])
			script = script[n:]
		}
		if script != "" {
			return nil, false
		}
	}
	return out, true
}

// unhurried marks a context whose client programs make or remove the account: they may
// take accountWait, and are never ended. Their scripts have processes below a shell, which
// ending would hand to the container's process 1 (see sqlDoc), and each of their statements
// ends by itself.
type unhurried struct{}

// client runs a database's own client program in its container, marked, so that it can be
// ended: closing the stream of an exec leaves the program running (marker.go).
func (h *handlers) client(ctx context.Context, container string, argv, env []string) (clientRun, error) {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	env, fits := splitScript(env)
	if !fits {
		return clientRun{}, opErr(agent.CodeConflict, "too long to ask about")
	}
	wait, account := explorerWait, ctx.Value(unhurried{}) != nil
	if account {
		wait = accountWait
	}
	run, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	exec, err := h.Docker.ExecCreate(run, container, argv, append(env, MarkerEnv+"="+id))
	if err != nil {
		return clientRun{}, dockerErr(run, err)
	}
	started := time.Now()
	var o, e limited
	code, err := h.Docker.ExecStart(run, exec, &o, &e)
	if err != nil {
		if !account {
			EndMarked(ctx, h.Docker, container, id, exec, time.Since(started))
		}
		if run.Err() != nil {
			return clientRun{}, opErr(agent.CodeTimeout, explorerCut)
		}
		return clientRun{}, dockerErr(ctx, err)
	}
	return clientRun{out: o.String(), errText: e.String(), code: code, cut: o.cut}, nil
}

// lines are the whole lines of the output.
func (r clientRun) lines() []string {
	out := r.out
	if r.cut {
		out = out[:strings.LastIndexByte(out, '\n')+1]
	}
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

func unreadableAnswer() error {
	return opErr(agent.CodeConflict, "the database's answer could not be read")
}

func (h *handlers) explorerAccount(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ExplorerAccountArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	// The panel asks on a context that a browser cannot end. This one ends when ServerDock
	// stops, which must not wait for a database: what runs in the container goes on by itself.
	ctx = context.WithValue(ctx, unhurried{}, true)
	if _, err := h.container(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	var err error
	var res agentops.ExplorerAccountResult
	switch a.Engine {
	case "postgres":
		res, err = h.pgAccount(ctx, a)
	case "mysql":
		err = h.myAccount(ctx, a)
	case "redis":
		err = h.redisAccount(ctx, a)
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (h *handlers) explorerRead(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.ExplorerReadArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if _, err := h.container(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	res := agentops.ExplorerReadResult{Tables: []agentops.ExplorerTable{}, Columns: []agentops.ExplorerColumn{},
		Rows: [][]*agentops.ExplorerCell{}, Keys: []agentops.ExplorerKeyInfo{}}
	var err error
	switch a.Engine {
	case "postgres":
		err = h.pgRead(ctx, a, &res)
	case "mysql":
		err = h.myRead(ctx, a, &res)
	case "redis":
		err = h.redisRead(ctx, a, &res)
	}
	if err != nil {
		return nil, err
	}
	return res, nil
}

// flag reads the 0 and 1 the statements answer for yes and no.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	*f = string(b) == "1" || string(b) == "true"
	return nil
}

// sqlLine is a line of an object: a table of the list, the head of a rows answer or one of
// its columns. A row is a line of an array.
type sqlLine struct {
	Schema   string `json:"s"`
	Table    string `json:"t"`
	Kind     string `json:"k"`
	Estimate int64  `json:"n"`
	Foreign  flag   `json:"f"`
	Others   flag   `json:"o"`

	Head    flag `json:"head"`
	Columns int  `json:"columns"`
	Primary flag `json:"pk"`
	Rules   flag `json:"rls"`

	Column string `json:"c"`
	Type   string `json:"y"`
	Key    flag   `json:"p"`
}

// cell reads one value of a row: null, or [kind, text, size], and for text whether the
// database has more characters than were taken. Only the database can tell: size counts the
// bytes as it stores them, which need not be UTF-8.
func cell(raw json.RawMessage) (*agentops.ExplorerCell, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var parts []json.RawMessage
	c := &agentops.ExplorerCell{}
	if json.Unmarshal(raw, &parts) != nil || len(parts) < 3 || len(parts) > 4 || json.Unmarshal(parts[0], &c.Kind) != nil ||
		json.Unmarshal(parts[1], &c.Text) != nil || json.Unmarshal(parts[2], &c.Size) != nil {
		return nil, unreadableAnswer()
	}
	switch c.Kind {
	case agentops.CellText:
		var more flag
		if len(parts) != 4 || json.Unmarshal(parts[3], &more) != nil {
			return nil, unreadableAnswer()
		}
		c.Cut = bool(more)
	case agentops.CellBinary:
		c.Text = strings.ToLower(c.Text)
		c.Cut = c.Size > int64(len(c.Text)/2)
	}
	return c, nil
}

// rowsResult fills res from the lines of a rows question: the head, the columns, the rows.
// Without a head there is no such table.
func rowsResult(run clientRun, res *agentops.ExplorerReadResult) error {
	found, size := false, 0
	for _, line := range run.lines() {
		switch {
		case line == "":
		case strings.HasPrefix(line, "{"):
			var l sqlLine
			if json.Unmarshal([]byte(line), &l) != nil {
				return unreadableAnswer()
			}
			if l.Head {
				found, res.Estimate, res.NoPrimaryKey = true, l.Estimate, !bool(l.Primary)
				res.ColumnsLeft = max(0, l.Columns-agentops.ExplorerColumns)
				res.RowSecurity = bool(l.Rules)
			} else {
				res.Columns = append(res.Columns, agentops.ExplorerColumn{Name: l.Column, Type: l.Type, Key: bool(l.Key)})
			}
		default:
			if len(res.Rows) == agentops.ExplorerPage {
				res.More = true
				continue
			}
			var raws []json.RawMessage
			if json.Unmarshal([]byte(line), &raws) != nil {
				return unreadableAnswer()
			}
			row := make([]*agentops.ExplorerCell, len(raws))
			for i, raw := range raws {
				c, err := cell(raw)
				if err != nil {
					return err
				}
				row[i] = c
			}
			b, err := json.Marshal(row)
			if err != nil {
				return unreadableAnswer()
			}
			// One row always fits: 100 values of 1,024 characters, escaped, are below the
			// limit of the op's result.
			if size += len(b); size > agentops.ExplorerAnswerBytes && len(res.Rows) > 0 {
				res.CutShort, res.More = true, true
				return nil
			}
			res.Rows = append(res.Rows, row)
		}
	}
	if !found {
		return opErr(agent.CodeNotFound, "there is no such table")
	}
	// A broken view, say: never shown as an empty table.
	if len(res.Columns) == 0 {
		return opErr(agent.CodeConflict, "the read-only account can read no column of this")
	}
	if run.cut {
		res.CutShort, res.More = true, true
	}
	return nil
}

// tablesResult fills res from the lines of a list of tables.
func tablesResult(run clientRun, res *agentops.ExplorerReadResult, kinds map[string]string, open map[string]bool) error {
	for _, line := range run.lines() {
		if line == "" {
			continue
		}
		var l sqlLine
		if json.Unmarshal([]byte(line), &l) != nil {
			return unreadableAnswer()
		}
		if len(res.Tables) == agentops.ExplorerMaxTables {
			res.TablesCut = true
			break
		}
		t := agentops.ExplorerTable{Schema: l.Schema, Name: l.Table, Kind: kinds[l.Kind], Estimate: l.Estimate}
		switch {
		case !open[l.Kind] || bool(l.Foreign):
			t.Reason = agentops.NotOpenableForeign
		case bool(l.Others):
			t.Reason = agentops.NotOpenableOwner
		default:
			t.Openable = true
		}
		res.Tables = append(res.Tables, t)
	}
	return nil
}

// lostAccount is no refusal (agent.CodeConflict): ServerDock keeps its record of an account
// that may be there.
func lostAccount() error {
	return opErr(agent.CodeDocker, "the connection to the database was lost while the account was made")
}
