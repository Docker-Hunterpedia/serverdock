package localops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// redisReads are all the account may do (Redis 7 and later): no command writes, and none
// answers more than it is asked for, but for a single large element.
var redisReads = []string{"+scan", "+type", "+pttl", "+strlen", "+getrange", "+hlen", "+hscan", "+llen", "+lrange",
	"+scard", "+sscan", "+zcard", "+zrange", "+xlen", "+xrange", "+memory|usage", "+ping"}

// redisClient reads the commands from its input, one a line. --csv quotes every byte, so that
// a value of any bytes is one token.
const redisClient = `exec redis-cli --no-auth-warning --csv --user "$SD_USER"` + sqlDoc

const (
	redisBatch      = 19 << 10 // of the script's parts; one command of the longest key fits
	redisScanCount  = 100
	redisScanRounds = 20
	redisStream     = 20       // entries of a stream: one command each
	redisMeanMax    = 64 << 10 // a collection with a larger mean element shows its counts only
	redisNameShown  = 512
	redisKeysAsked  = 10               // keys whose type and time to live are asked together
	redisReadWait   = 15 * time.Second // for the whole read, which is many client programs
)

func (h *handlers) redisAccount(ctx context.Context, a agentops.ExplorerAccountArgs) error {
	argv := []string{"redis-cli", "--no-auth-warning", "ACL"}
	if a.Enable {
		sum := sha256.Sum256([]byte(a.Password.Get()))
		argv = append(argv, "SETUSER", ReaderAccount, "reset", "on", "#"+hex.EncodeToString(sum[:]), "~*")
		argv = append(argv, redisReads...)
	} else {
		argv = append(argv, "DELUSER", ReaderAccount)
	}
	run, err := h.client(ctx, a.Container, argv, []string{"REDISCLI_AUTH=" + a.AdminPassword.Get()})
	if err != nil {
		return err
	}
	out := strings.TrimSpace(run.out)
	switch {
	case run.code == 0 && (a.Enable && out == "OK" || !a.Enable && (out == "0" || out == "1")) && !strings.Contains(run.errText, "AUTH failed"):
		return nil
	case strings.Contains(out, "memory|usage") || strings.Contains(out, "unknown command 'ACL'"):
		return opErr(agent.CodeConflict, "the data explorer needs Redis 7 or later")
	}
	return opErr(agent.CodeConflict, "the database did not change the read-only account")
}

// word writes any bytes as one quoted argument of a line of redis-cli's input.
func word(b []byte) string {
	const digits = "0123456789abcdef"
	var s strings.Builder
	s.Grow(len(b)*4 + 2)
	s.WriteByte('"')
	for _, c := range b {
		s.WriteString(`\x`)
		s.WriteByte(digits[c>>4])
		s.WriteByte(digits[c&15])
	}
	s.WriteByte('"')
	return s.String()
}

// csvLine reads one reply of redis-cli --csv: quoted strings, numbers and NULL, separated by
// commas. A nil is nil.
func csvLine(line string) ([][]byte, bool) {
	out := [][]byte{}
	for i := 0; i < len(line); {
		if line[i] != '"' {
			end := strings.IndexByte(line[i:], ',')
			if end < 0 {
				end = len(line) - i
			}
			if t := line[i : i+end]; t == "NULL" {
				out = append(out, nil)
			} else {
				out = append(out, []byte(t))
			}
			i += end + 1
			continue
		}
		v := []byte{}
		i++
		for ; i < len(line) && line[i] != '"'; i++ {
			c := line[i]
			if c == '\\' && i+1 < len(line) {
				i++
				switch c = line[i]; c {
				case 'n':
					c = '\n'
				case 'r':
					c = '\r'
				case 't':
					c = '\t'
				case 'a':
					c = '\a'
				case 'b':
					c = '\b'
				case 'x':
					if i+2 >= len(line) {
						return nil, false
					}
					n, err := strconv.ParseUint(line[i+1:i+3], 16, 8)
					if err != nil {
						return nil, false
					}
					c, i = byte(n), i+2
				}
			}
			v = append(v, c)
		}
		if i >= len(line) {
			return nil, false
		}
		out = append(out, v)
		i++ // the closing quote
		if i < len(line) && line[i] == ',' {
			i++
		}
	}
	return out, true
}

// redisAsk sends the commands as the reader and returns one reply each. noAccount: the
// database refused the account.
func (h *handlers) redisAsk(ctx context.Context, a agentops.ExplorerReadArgs, commands []string) (replies [][][]byte, noAccount bool, err error) {
	for len(commands) > 0 {
		n, size := 0, 0
		for n < len(commands) && (n == 0 || size+len(commands[n]) < redisBatch) {
			size += len(commands[n]) + 1
			n++
		}
		run, err := h.client(ctx, a.Container, []string{"sh", "-c", redisClient},
			[]string{"SD_USER=" + ReaderAccount, "REDISCLI_AUTH=" + a.Password.Get(), "SD_SQL=" + strings.Join(commands[:n], "\n")})
		if err != nil {
			return nil, false, err
		}
		all := run.errText
		if strings.Contains(all, "AUTH failed") || strings.Contains(all, "WRONGPASS") {
			return nil, true, nil
		}
		if run.cut {
			return nil, false, opErr(agent.CodeConflict, "too large to show")
		}
		lines := strings.Split(strings.TrimSuffix(run.out, "\n"), "\n")
		if run.code != 0 && len(lines) != n || len(lines) != n {
			return nil, false, opErr(agent.CodeConflict, explorerNoAnswer)
		}
		for _, line := range lines {
			if strings.HasPrefix(line, "ERROR,") && strings.Contains(line, "LOADING") {
				return nil, false, opErr(agent.CodeConflict, explorerLoading)
			}
			if strings.HasPrefix(line, "ERROR,") {
				if strings.Contains(line, "NOAUTH") || strings.Contains(line, "NOPERM") {
					return nil, true, nil
				}
				return nil, false, opErr(agent.CodeConflict, explorerNoAnswer)
			}
			reply, ok := csvLine(line)
			if !ok {
				return nil, false, unreadableAnswer()
			}
			replies = append(replies, reply)
		}
		commands = commands[n:]
	}
	return replies, false, nil
}

func number(reply [][]byte) int64 {
	if len(reply) != 1 {
		return 0
	}
	n, _ := strconv.ParseInt(string(reply[0]), 10, 64)
	return n
}

func text(reply [][]byte) string {
	if len(reply) != 1 {
		return ""
	}
	return string(reply[0])
}

// plainText reports whether b can be shown as it is.
func plainText(b []byte) bool {
	return utf8.Valid(b) && !slices.ContainsFunc([]rune(string(b)), func(r rune) bool {
		return r != '\n' && r != '\t' && r != '\r' && unicode.IsControl(r)
	})
}

// redisCell is a value: its first characters, or for bytes that are no text the first 32 in
// hexadecimal. size is the whole value's.
func redisCell(b []byte, size int64) *agentops.ExplorerCell {
	whole := b
	// A cut by bytes may have split the last character.
	for i := 0; i < utf8.UTFMax-1 && int64(len(b)) < size && !utf8.Valid(b) && len(b) > 0; i++ {
		b = b[:len(b)-1]
	}
	if !plainText(b) {
		return &agentops.ExplorerCell{Kind: agentops.CellBinary, Text: hex.EncodeToString(whole[:min(32, len(whole))]), Size: size, Cut: size > 32}
	}
	r := []rune(string(b))
	cut := int64(len(b)) < size
	if len(r) > agentops.ExplorerCellChars {
		r, cut = r[:agentops.ExplorerCellChars], true
	}
	return &agentops.ExplorerCell{Kind: agentops.CellText, Text: string(r), Size: size, Cut: cut}
}

func whole(b []byte) *agentops.ExplorerCell { return redisCell(b, int64(len(b))) }

func keyInfo(key []byte) agentops.ExplorerKeyInfo {
	k := agentops.ExplorerKeyInfo{ID: key, Binary: !plainText(key)}
	name := string(key)
	if k.Binary {
		name = strconv.Quote(name)
	}
	if r := []rune(name); len(r) > redisNameShown {
		name = string(r[:redisNameShown]) + "…"
	}
	k.Name = name
	if len(key) > agentops.ExplorerMaxKey {
		k.ID = nil
	}
	return k
}

func (h *handlers) redisRead(ctx context.Context, a agentops.ExplorerReadArgs, res *agentops.ExplorerReadResult) error {
	ctx, cancel := context.WithTimeout(ctx, redisReadWait)
	defer cancel()
	if a.What == agentops.ExplorerKeys {
		return h.redisKeys(ctx, a, res)
	}
	return h.redisKey(ctx, a, res)
}

// redisKeys scans, at most 20 rounds, until a page of keys is found.
func (h *handlers) redisKeys(ctx context.Context, a agentops.ExplorerReadArgs, res *agentops.ExplorerReadResult) error {
	cursor := a.Cursor
	match := ""
	if p := a.Pattern.Get(); p != "" {
		match = " MATCH " + word([]byte(p))
	}
	keys := [][]byte{}
	for round := 0; round < redisScanRounds && len(keys) < agentops.ExplorerPage; round++ {
		replies, no, err := h.redisAsk(ctx, a, []string{"SCAN " + cursor + match + " COUNT " + strconv.Itoa(redisScanCount)})
		if err != nil || no {
			res.NoAccount = no
			return err
		}
		if len(replies[0]) == 0 {
			return unreadableAnswer()
		}
		cursor = string(replies[0][0])
		if _, err := strconv.ParseUint(cursor, 10, 64); err != nil {
			return unreadableAnswer()
		}
		for _, k := range replies[0][1:] {
			if k != nil {
				keys = append(keys, k)
			}
		}
		if cursor == "0" {
			break
		}
	}
	res.Cursor = cursor
	// First what fits in the answer: nothing is asked about a key that is not shown. A cursor
	// cannot stop in the middle, so a page that does not fit says that keys were left out.
	shown, size := []agentops.ExplorerKeyInfo{}, 0
	for _, k := range keys {
		info := keyInfo(k)
		if size += len(info.Name)*6 + len(info.ID)*4/3 + 64; size > agentops.ExplorerAnswerBytes {
			res.CutShort = true
			break
		}
		shown = append(shown, info)
	}
	for start := 0; start < len(shown); start += redisKeysAsked {
		group := shown[start:min(start+redisKeysAsked, len(shown))]
		commands := []string{}
		for _, info := range group {
			// A key too long to open is too long to ask about, too.
			if info.ID != nil {
				commands = append(commands, "TYPE "+word(info.ID), "PTTL "+word(info.ID))
			}
		}
		replies, no, err := h.redisAsk(ctx, a, commands)
		var oe *agent.OpError
		if errors.As(err, &oe) && oe.Code == agent.CodeTimeout && len(res.Keys) > 0 {
			res.CutShort = true
			return nil
		}
		if err != nil || no {
			res.NoAccount = no
			return err
		}
		i := 0
		for _, info := range group {
			if info.ID == nil {
				info.TTLMs = -1
			} else {
				info.Type, info.TTLMs = text(replies[i]), number(replies[i+1])
				i += 2
				if info.Type == "none" {
					continue // it expired between the two questions
				}
			}
			res.Keys = append(res.Keys, info)
		}
	}
	return nil
}

func (h *handlers) redisKey(ctx context.Context, a agentops.ExplorerReadArgs, res *agentops.ExplorerReadResult) error {
	k := word(a.Key.Get())
	ask := func(commands ...string) ([][][]byte, error) {
		replies, no, err := h.redisAsk(ctx, a, commands)
		res.NoAccount = res.NoAccount || no
		return replies, err
	}
	head, err := ask("TYPE "+k, "PTTL "+k, "MEMORY USAGE "+k+" SAMPLES 5")
	if err != nil || res.NoAccount {
		return err
	}
	v := &agentops.ExplorerValue{Type: text(head[0]), TTLMs: number(head[1]), Bytes: number(head[2]), Items: []agentops.ExplorerItem{}}
	if v.Type == "none" {
		return opErr(agent.CodeNotFound, "there is no such key")
	}
	res.Value = v
	if v.Type == "string" {
		got, err := ask("STRLEN "+k, "GETRANGE "+k+" 0 "+strconv.Itoa(4*agentops.ExplorerCellChars-1))
		if err != nil || res.NoAccount {
			return err
		}
		v.Bytes = number(got[0])
		v.Value = redisCell([]byte(text(got[1])), v.Bytes)
		return nil
	}
	last := strconv.Itoa(agentops.ExplorerPage - 1)
	count, list := map[string]string{"hash": "HLEN", "list": "LLEN", "set": "SCARD", "zset": "ZCARD", "stream": "XLEN"}[v.Type],
		map[string]string{"hash": "HSCAN " + k + " 0 COUNT 50", "list": "LRANGE " + k + " 0 " + last, "set": "SSCAN " + k + " 0 COUNT 50",
			"zset": "ZRANGE " + k + " 0 " + last + " WITHSCORES", "stream": "XRANGE " + k + " - + COUNT 1"}[v.Type]
	if count == "" {
		return nil // a type of a module: nothing is read of it
	}
	got, err := ask(count + " " + k)
	if err != nil || res.NoAccount {
		return err
	}
	v.Count = number(got[0])
	if v.Count > 0 && v.Bytes/v.Count > redisMeanMax {
		v.CountOnly = true
		return nil
	}
	size := 0
	add := func(name, value []byte) bool {
		if len(v.Items) == agentops.ExplorerPage {
			return false
		}
		item := agentops.ExplorerItem{Value: whole(value)}
		if name != nil {
			item.Name = whole(name)
			size += len(item.Name.Text) * 6
		}
		if size += len(item.Value.Text)*6 + 64; size > agentops.ExplorerAnswerBytes {
			res.CutShort = true
			return false
		}
		v.Items = append(v.Items, item)
		return true
	}
	if v.Type == "stream" {
		for range redisStream {
			got, err := ask(list)
			if err != nil || res.NoAccount {
				return err
			}
			entry := got[0]
			if len(entry) == 0 || len(entry[0]) == 0 {
				return nil
			}
			fields := []string{}
			for _, f := range entry[1:] {
				fields = append(fields, strconv.Quote(string(f)))
			}
			pairs := []string{}
			for i := 0; i+1 < len(fields); i += 2 {
				pairs = append(pairs, fields[i]+": "+fields[i+1])
			}
			if !add(entry[0], []byte(strings.Join(pairs, ", "))) {
				return nil
			}
			id := string(entry[0])
			if strings.Trim(id, "0123456789-") != "" {
				return unreadableAnswer()
			}
			list = "XRANGE " + k + " (" + id + " + COUNT 1"
		}
		return nil
	}
	got, err = ask(list)
	if err != nil || res.NoAccount {
		return err
	}
	items := got[0]
	switch v.Type {
	case "hash":
		for i := 1; i+1 < len(items); i += 2 { // after the cursor
			if !add(items[i], items[i+1]) {
				break
			}
		}
	case "zset":
		for i := 0; i+1 < len(items); i += 2 {
			if !add(items[i+1], items[i]) { // the score names the member
				break
			}
		}
	case "set":
		if len(items) > 0 {
			items = items[1:]
		}
		fallthrough
	default:
		for _, it := range items {
			if it == nil || !add(nil, it) {
				break
			}
		}
	}
	return nil
}
