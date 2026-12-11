package audit

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

// Problem is one place where a chain fails verification.
type Problem struct {
	Line   int    `json:"line"`
	Seq    uint64 `json:"seq,omitempty"`
	Reason string `json:"reason"`
}

func (p Problem) String() string {
	if p.Seq > 0 {
		return fmt.Sprintf("line %d (seq %d): %s", p.Line, p.Seq, p.Reason)
	}
	return fmt.Sprintf("line %d: %s", p.Line, p.Reason)
}

// Report is the outcome of verifying a chain.
type Report struct {
	// Rows counts every non-blank line read.
	Rows int `json:"rows"`
	// FirstSeq is the Seq of the first record.
	FirstSeq uint64 `json:"first_seq,omitempty"`
	// Anchor is the prev_hash of the first record when WithAnchoredStart
	// accepted a chain whose oldest rows are no longer present: the hash of
	// a record outside the input, taken on trust. It is empty otherwise.
	Anchor string `json:"anchor,omitempty"`
	// HeadSeq and HeadHash name the newest record.
	HeadSeq  uint64 `json:"head_seq,omitempty"`
	HeadHash string `json:"head_hash,omitempty"`
	// Problems lists every break found. OK reports whether it is empty.
	Problems []Problem `json:"problems,omitempty"`
}

// OK reports whether the chain verified without problems.
func (r Report) OK() bool { return len(r.Problems) == 0 }

// Verify checks the chain stored at path offline: every hash, every sequence
// number and every link between records. It returns an error only when the
// file cannot be read; a broken chain is reported through Report.Problems.
func Verify(path string) (Report, error) {
	f, err := os.Open(path)
	if err != nil {
		return Report{}, fmt.Errorf("audit: open journal: %w", err)
	}
	defer f.Close()
	return VerifyReader(path, f)
}

// VerifyReader checks a chain read from r. name only labels problems.
func VerifyReader(name string, r io.Reader) (Report, error) {
	return verifyReader(name, r, newOptions(nil))
}

func verifyReader(_ string, r io.Reader, opts options) (Report, error) {
	var report Report
	var prevSeq uint64
	var prevHash string
	var started bool
	lineNo := 0
	err := readLines(r, func(line []byte) error {
		lineNo++
		report.Rows++
		obj, seq, prev, stored, err := decodeRow(line, opts.hashField)
		if err != nil {
			report.Problems = append(report.Problems, Problem{Line: lineNo, Reason: err.Error()})
			return nil
		}
		if got, herr := hashObjectField(cloneObject(obj), opts.hashField); herr != nil {
			report.Problems = append(report.Problems, Problem{Line: lineNo, Seq: seq, Reason: "cannot hash record: " + herr.Error()})
		} else if got != stored {
			report.Problems = append(report.Problems, Problem{Line: lineNo, Seq: seq, Reason: "hash mismatch: record was edited after it was written"})
		}
		switch {
		case !started:
			started = true
			report.FirstSeq = seq
			if opts.anchored && prev != "" {
				// The oldest rows were rotated or pruned away: the row this
				// one links to is taken on trust and reported.
				report.Anchor = prev
				break
			}
			if seq != 1 {
				report.Problems = append(report.Problems, Problem{Line: lineNo, Seq: seq, Reason: "chain does not start at seq 1"})
			}
			if prev != "" {
				report.Problems = append(report.Problems, Problem{Line: lineNo, Seq: seq, Reason: "first record carries a prev_hash"})
			}
		default:
			if prev != prevHash {
				report.Problems = append(report.Problems, Problem{Line: lineNo, Seq: seq, Reason: fmt.Sprintf("prev_hash does not match seq %d: records were removed, inserted or reordered", prevSeq)})
			}
			if seq != prevSeq+1 {
				report.Problems = append(report.Problems, Problem{Line: lineNo, Seq: seq, Reason: fmt.Sprintf("seq %d follows seq %d", seq, prevSeq)})
			}
		}
		// Continue from the record as written so one edited or missing record
		// is reported once, not once per following record.
		prevSeq, prevHash = seq, stored
		report.HeadSeq, report.HeadHash = seq, stored
		return nil
	})
	if err != nil {
		return Report{}, err
	}
	return report, nil
}

func decodeRow(line []byte, hashField string) (obj map[string]any, seq uint64, prev, stored string, err error) {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if derr := dec.Decode(&obj); derr != nil {
		return nil, 0, "", "", fmt.Errorf("malformed record: %v", derr)
	}
	if obj == nil {
		return nil, 0, "", "", errors.New("record is not a JSON object")
	}
	n, ok := obj[fieldSeq].(json.Number)
	if !ok {
		return nil, 0, "", "", errors.New("record has no seq")
	}
	seq, ierr := strconv.ParseUint(string(n), 10, 64)
	if ierr != nil {
		return nil, 0, "", "", fmt.Errorf("record seq %q is not a positive integer", n)
	}
	prev, _ = obj[fieldPrevHash].(string)
	stored, _ = obj[hashField].(string)
	if stored == "" {
		return nil, seq, prev, "", errors.New("record has no " + hashField)
	}
	return obj, seq, prev, stored, nil
}

// cloneObject copies the top level so hashing can drop the hash member
// without changing what the caller still needs.
func cloneObject(obj map[string]any) map[string]any {
	out := make(map[string]any, len(obj))
	for k, v := range obj {
		out[k] = v
	}
	return out
}
