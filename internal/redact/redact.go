// Package redact keeps secrets out of audit rows and logs. In M1 it knows the
// values of the current call's `sd:"secret"` input fields; M3b adds the secret
// store's known values.
package redact

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// Placeholder replaces a secret.
const Placeholder = "[redacted]"

// Tag names used in `sd:"..."` struct tags.
const (
	TagSecret = "secret" // value is redacted everywhere it would be recorded
	TagAudit  = "audit"  // a free-form field explicitly safe to record
)

// Redactor replaces known secret values in free text.
type Redactor struct {
	values []string
	first  *[256]bool // the first bytes of the values (read-only after New)
	// sorted is the values in byte order, for longest: a project can have thousands of
	// them, too many to try one after another at every byte (plan 0047).
	sorted []string
	lines  bool // String is Lines (ForOutside)
}

// New returns a Redactor for the given secret values (empty ones are ignored).
func New(values ...string) *Redactor {
	r := &Redactor{}
	for _, v := range values {
		if v != "" {
			r.values = append(r.values, v)
		}
	}
	// Longest first, so a secret that contains another is replaced whole.
	sort.Slice(r.values, func(i, j int) bool { return len(r.values[i]) > len(r.values[j]) })
	r.first = new([256]bool)
	for _, v := range r.values {
		r.first[v[0]] = true
	}
	r.sorted = slices.Clone(r.values)
	slices.Sort(r.sorted)
	return r
}

// Longest is the length of the longest value, 0 with none: no match reaches further.
func (r *Redactor) Longest() int {
	if r == nil || len(r.values) == 0 {
		return 0
	}
	return len(r.values[0])
}

// ForInput returns a Redactor holding every string value found in in's
// `sd:"secret"` fields (strings, string slices, and string-valued maps).
func ForInput(in any) *Redactor { return New(secretValues(reflect.ValueOf(in))...) }

// String replaces every known secret value in s. At each position the longest
// matching value wins, and what has been replaced is never scanned again.
func (r *Redactor) String(s string) string {
	if r == nil || len(r.values) == 0 {
		return s
	}
	if r.lines {
		return r.Lines(s)
	}
	out, _ := r.scan(s, len(s))
	return out
}

// Lines is String for a text of several lines that are taken apart again: a value that
// reaches over several lines leaves a placeholder on each, so the line breaks stay. A value
// that begins inside another and ends after it is removed with it.
func (r *Redactor) Lines(s string) string {
	if r == nil || len(r.values) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		v := ""
		if r.first[s[i]] {
			v = r.longest(s[i:])
		}
		if v == "" {
			i++
			continue
		}
		end := i + len(v)
		for j := i + 1; j < end; j++ {
			if r.first[s[j]] {
				end = max(end, j+len(r.longest(s[j:])))
			}
		}
		b.WriteString(s[last:i])
		b.WriteString(Placeholder)
		for range strings.Count(s[i:end], "\n") {
			b.WriteString("\n" + Placeholder)
		}
		i, last = end, end
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// scan redacts s from its start. It stops at the first position at or after limit
// that is not inside a match, and returns the redacted text and how many bytes of
// s it consumed. A match that begins before limit is replaced whole, even when it
// ends after limit. The bytes from consumed on are untouched, so a streaming
// caller can keep them and see them again with the next chunk.
func (r *Redactor) scan(s string, limit int) (string, int) {
	var b strings.Builder
	i, last := 0, 0
	replaced := false
	for i < limit {
		if !r.first[s[i]] {
			i++
			continue
		}
		matched := r.longest(s[i:])
		if matched == "" {
			i++
			continue
		}
		if !replaced {
			// The first match: the result is about as long as the input, so it is made
			// once instead of grown by doubling (a megabyte of log would otherwise cost
			// about three).
			replaced = true
			b.Grow(len(s) + len(Placeholder))
		}
		b.WriteString(s[last:i])
		b.WriteString(Placeholder)
		i += len(matched)
		last = i
	}
	if i > limit {
		i = max(i, last)
	} else {
		i = limit
	}
	if !replaced {
		return s[:i], i // nothing to hide: the text itself, not a copy of it
	}
	b.WriteString(s[last:i])
	return b.String(), i
}

// longest is the longest value that s starts with, "" for none. Every value that is a
// prefix of q and not greater than p (the greatest value not after q) is a prefix of p too,
// so q can be cut to what it shares with p and looked up again: each step is a binary
// search, and q gets shorter.
func (r *Redactor) longest(s string) string {
	q := s[:min(len(s), len(r.values[0]))]
	for q != "" {
		i, found := slices.BinarySearch(r.sorted, q)
		if found {
			return q
		}
		if i == 0 {
			break
		}
		p := r.sorted[i-1]
		if strings.HasPrefix(q, p) {
			return p
		}
		n := 0
		for n < len(p) && n < len(q) && p[n] == q[n] {
			n++
		}
		q = q[:n]
	}
	return ""
}

// Err returns err's text with secrets removed ("" for nil).
func (r *Redactor) Err(err error) string {
	if err == nil {
		return ""
	}
	return r.String(err.Error())
}

var (
	marshalerType     = reflect.TypeFor[json.Marshaler]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
)

// maxDepth bounds the walk (cyclic pointers, absurdly nested input).
const maxDepth = 32

// secretValues collects every value held by an sd:"secret" field anywhere in v:
// through pointers and interfaces, slices and arrays, map values, nested and
// embedded structs (exported or not).
// minListSecret is the shortest element of a tagged list that is searched for in texts, as
// policy.MinSecretLen is for a secret variable.
const minListSecret = 8

func secretValues(v reflect.Value) []string { return walkSecrets(v, 0) }

func walkSecrets(v reflect.Value, depth int) []string {
	if depth > maxDepth {
		return nil
	}
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil
	}
	var out []string
	switch v.Kind() {
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.Tag.Get("sd") == TagSecret {
				vals := stringsIn(v.Field(i), 0)
				if f.Type.Kind() == reflect.Slice {
					// The arguments of a command: hiding a "run" or a "." everywhere in an error
					// text would only make it unreadable. The recorded input hides them all.
					vals = slices.DeleteFunc(vals, func(s string) bool { return len(s) < minListSecret })
				}
				out = append(out, vals...)
				continue
			}
			out = append(out, walkSecrets(v.Field(i), depth+1)...)
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return nil
		}
		for i := 0; i < v.Len(); i++ {
			out = append(out, walkSecrets(v.Index(i), depth+1)...)
		}
	case reflect.Map:
		it := v.MapRange()
		for it.Next() {
			out = append(out, walkSecrets(it.Value(), depth+1)...)
		}
	}
	return out
}

// stringsIn returns every scalar under v as text (a tagged secret may be a
// string, a number, a list, a map or a whole struct).
func stringsIn(v reflect.Value, depth int) []string {
	if depth > maxDepth {
		return nil
	}
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil
	}
	switch v.Kind() {
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return []string{string(v.Bytes())}
		}
		var out []string
		for i := 0; i < v.Len(); i++ {
			out = append(out, stringsIn(v.Index(i), depth+1)...)
		}
		return out
	case reflect.Map:
		var out []string
		it := v.MapRange()
		for it.Next() {
			out = append(out, stringsIn(it.Value(), depth+1)...)
		}
		return out
	case reflect.Struct:
		var out []string
		for i := 0; i < v.NumField(); i++ {
			out = append(out, stringsIn(v.Field(i), depth+1)...)
		}
		return out
	}
	return []string{fmt.Sprint(leaf(v))}
}

// leaf returns a scalar's Go value without Value.Interface, which panics for
// values reached through unexported fields.
func leaf(v reflect.Value) any {
	switch v.Kind() {
	case reflect.String:
		return v.String()
	case reflect.Bool:
		return v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint()
	case reflect.Float32, reflect.Float64:
		return v.Float()
	}
	return nil
}

// ArgsJSON renders an action input for the audit row: secret fields become
// "[redacted]", everything else is recorded as the input's JSON would show it.
func ArgsJSON(in any) (string, error) {
	b, err := json.Marshal(scrub(reflect.ValueOf(in)))
	return string(b), err
}

func scrub(v reflect.Value) any { return scrubAt(v, 0) }

func scrubAt(v reflect.Value, depth int) any {
	if depth > maxDepth {
		return nil
	}
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return nil
	}
	switch v.Kind() {
	case reflect.Struct:
		// A type that encodes itself (time.Time, ...) is opaque: record it as it
		// would be marshalled.
		if v.CanInterface() && (v.Type().Implements(marshalerType) || v.Type().Implements(textMarshalerType)) {
			return v.Interface()
		}
		out := map[string]any{}
		scrubStruct(out, v, depth)
		return out
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			return v.Bytes() // encoded as base64 by encoding/json, like the input itself
		}
		if v.Kind() == reflect.Slice && v.IsNil() {
			return nil
		}
		out := make([]any, v.Len())
		for i := range out {
			out[i] = scrubAt(v.Index(i), depth+1)
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		out := map[string]any{}
		it := v.MapRange()
		for it.Next() {
			out[fmt.Sprint(leaf(it.Key()))] = scrubAt(it.Value(), depth+1)
		}
		return out
	}
	return leaf(v)
}

// scrubStruct adds v's fields to out, flattening embedded structs the way
// encoding/json does (an embedded struct without a json name contributes its
// fields directly, exported or not).
func scrubStruct(out map[string]any, v reflect.Value, depth int) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" && f.Tag.Get("sd") != TagSecret {
			fv := v.Field(i)
			for fv.Kind() == reflect.Pointer && !fv.IsNil() {
				fv = fv.Elem()
			}
			if fv.Kind() == reflect.Struct {
				scrubStruct(out, fv, depth+1)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		name := f.Name
		if tag != "" {
			name = tag
		}
		if f.Tag.Get("sd") == TagSecret {
			out[name] = Placeholder
			continue
		}
		out[name] = scrubAt(v.Field(i), depth+1)
	}
}

// Plus is r with values hidden as they are too, with no other written forms of them.
func (r *Redactor) Plus(values ...string) *Redactor {
	if len(values) == 0 {
		return r
	}
	if r == nil {
		return New(values...)
	}
	out := New(append(slices.Clone(r.values), values...)...)
	out.lines = r.lines
	return out
}
