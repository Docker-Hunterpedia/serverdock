package hostjob

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// The result of a job (plan 0062 D5): data and output in a file of their own beside the
// record, so that last.json stays small. It is written before the end state.

const (
	// maxResultPart bounds the data and the output of a result file, each as it is encoded.
	maxResultPart = 128 << 10
	// maxRecordAnswer bounds the answer of host_record.
	maxRecordAnswer = 384 << 10
)

// JobResult is one result file.
type JobResult struct {
	Format int             `json:"format"`
	Data   json.RawMessage `json:"data,omitempty"`
	Output []string        `json:"output,omitempty"`
}

func resultFile(id string) string { return "r-" + id + ".json" }

// newest are the last lines that fit in maxResultPart once encoded.
func newest(lines []string) []string {
	size, from := 0, len(lines)
	for from > 0 {
		b, err := json.Marshal(lines[from-1])
		if err != nil || size+len(b)+1 > maxResultPart {
			break
		}
		size, from = size+len(b)+1, from-1
	}
	return lines[from:]
}

// WriteResult writes what a job found and said.
func (w Writer) WriteResult(id string, data json.RawMessage, output []string) error {
	// Measured as it is written: encoding turns "<" and the like into six bytes each.
	var encoded []byte
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		encoded = b
	}
	if !ValidID(id) || len(encoded) > maxResultPart {
		return errors.New("not a result that can be kept")
	}
	return w.write(resultFile(id), JobResult{Format: recordFormat, Data: data, Output: newest(output)})
}

// ReadResult reads the result of a job; a job without one is an error.
func ReadResult(fsys hostbase.FS, dir, id string, uid, gid uint32) (JobResult, error) {
	var r JobResult
	if !ValidID(id) {
		return r, errors.New("not a request id")
	}
	if err := readLimited(fsys, dir, resultFile(id), uid, gid, 2*maxResultPart+1024, &r); err != nil {
		return JobResult{}, err
	}
	if r.Format != recordFormat {
		return JobResult{}, errors.New("not a result of this format")
	}
	return r, nil
}

// pruneResults removes the results of jobs that left the record, and what a killed helper
// left half written: it runs under the run lock, so nothing is being written.
func (w Writer) pruneResults(r *Record) {
	half, _ := filepath.Glob(filepath.Join(w.Dir, ".r-*.tmp"))
	for _, f := range half {
		_ = os.Remove(f)
	}
	files, _ := filepath.Glob(filepath.Join(w.Dir, "r-*.json"))
	for _, f := range files {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(f), "r-"), ".json")
		if _, _, ok := r.Find(id); !ok {
			_ = os.Remove(f)
		}
	}
}

// RequestHash stands for a job and its values in the record.
func RequestHash(job string, values map[string]string) string {
	h := sha256.New()
	h.Write([]byte(job))
	for _, k := range slices.Sorted(maps.Keys(values)) {
		h.Write([]byte("\x00" + k + "\x00" + values[k]))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// Repeat says whether this id is in the record. The same job with the same values: the
// record is the answer and nothing starts. Anything else under that id is refused.
func (w Writer) Repeat(id, job string, values map[string]string) (Entry, bool, error) {
	e, _, ok := w.load().Find(id)
	switch {
	case !ok:
		return Entry{}, false, nil
	case e.Job != job || e.Hash != RequestHash(job, values):
		return e, true, &Refusal{ReasonBadRequest}
	}
	return e, true, nil
}
