package audit

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCanonicalJSON(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"sorts members", `{"b":1,"a":2}`, `{"a":2,"b":1}`},
		{"nested members", `{"z":{"b":true,"a":null},"a":[3,2,1]}`, `{"a":[3,2,1],"z":{"a":null,"b":true}}`},
		{"integer stays integer", `{"n":1.0}`, `{"n":1}`},
		{"zero is unsigned", `{"n":-0.0}`, `{"n":0}`},
		{"large number uses exponent", `{"n":1e21}`, `{"n":1e+21}`},
		{"small number uses exponent", `{"n":0.0000001}`, `{"n":1e-7}`},
		{"string escapes controls", `{"s":"a\nb\t\"c\"\\"}`, `{"s":"a\nb\t\"c\"\\"}`},
		{"unicode is not escaped", `{"s":"café"}`, `{"s":"café"}`},
		{"top level array", `[true,false,null]`, `[true,false,null]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := CanonicalJSON([]byte(tt.in))
			if err != nil {
				t.Fatalf("CanonicalJSON: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCanonicalJSONRejectsBadInput(t *testing.T) {
	for _, in := range []string{``, `{`, `{} {}`, `1e999`} {
		if _, err := CanonicalJSON([]byte(in)); err == nil {
			t.Fatalf("CanonicalJSON(%q) accepted bad input", in)
		}
	}
}

func TestHashRecordCoversEveryField(t *testing.T) {
	base := Record{Seq: 1, At: time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC), Actor: "a", Subject: "s", Action: "act", Detail: json.RawMessage(`{"k":1}`)}
	h1, err := HashRecord(base)
	if err != nil {
		t.Fatalf("HashRecord: %v", err)
	}
	same, err := HashRecord(base)
	if err != nil {
		t.Fatalf("HashRecord: %v", err)
	}
	if h1 != same {
		t.Fatalf("hash is not deterministic")
	}
	changed := base
	changed.Actor = "b"
	h2, err := HashRecord(changed)
	if err != nil {
		t.Fatalf("HashRecord: %v", err)
	}
	if h1 == h2 {
		t.Fatalf("actor is not covered by the hash")
	}
	reordered := base
	reordered.Detail = json.RawMessage(`{ "k" : 1 }`)
	h3, err := HashRecord(reordered)
	if err != nil {
		t.Fatalf("HashRecord: %v", err)
	}
	if h1 != h3 {
		t.Fatalf("detail formatting changed the hash: %s vs %s", h1, h3)
	}
}

func TestHashRecordRejectsInvalid(t *testing.T) {
	if _, err := HashRecord(Record{}); err == nil {
		t.Fatal("record without action accepted")
	}
	if _, err := HashRecord(Record{Action: "a", Detail: json.RawMessage(`{`)}); err == nil {
		t.Fatal("record with invalid detail accepted")
	}
}

func TestChainAppendsAndVerifies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "audit.jsonl")
	chain, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ctx := context.Background()
	var got []Record
	for i := 0; i < 3; i++ {
		rec, err := chain.Append(ctx, Record{Actor: "actor", Subject: "subject", Action: "write", Detail: json.RawMessage(`{"i":` + string(rune('0'+i)) + `}`)})
		if err != nil {
			t.Fatalf("Append: %v", err)
		}
		got = append(got, rec)
	}
	for i, rec := range got {
		if rec.Seq != uint64(i+1) {
			t.Fatalf("record %d seq = %d", i, rec.Seq)
		}
		if rec.At.IsZero() || rec.At.Location() != time.UTC {
			t.Fatalf("record %d time = %v", i, rec.At)
		}
		if i == 0 && rec.PrevHash != "" {
			t.Fatalf("first record prev hash = %q", rec.PrevHash)
		}
		if i > 0 && rec.PrevHash != got[i-1].Hash {
			t.Fatalf("record %d prev hash does not link", i)
		}
		if rec.Hash == "" {
			t.Fatalf("record %d has no hash", i)
		}
	}
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !report.OK() || report.Rows != 3 || report.HeadSeq != 3 || report.HeadHash != got[2].Hash {
		t.Fatalf("report = %+v", report)
	}
}

func TestChainAcceptsExplicitTime(t *testing.T) {
	chain, err := NewChain(NewFileSink(filepath.Join(t.TempDir(), "a.jsonl")))
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	at := time.Date(2026, 5, 6, 7, 8, 9, 0, time.FixedZone("x", 3600))
	rec, err := chain.Append(context.Background(), Record{At: at, Action: "a"})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if !rec.At.Equal(at) || rec.At.Location() != time.UTC {
		t.Fatalf("time = %v, want %v in UTC", rec.At, at)
	}
}

func TestChainConcurrentAppendsKeepTheChainIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	chain, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const writers, each = 8, 5
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if _, err := chain.Append(context.Background(), Record{Action: "a"}); err != nil {
					t.Errorf("Append: %v", err)
				}
			}
		}()
	}
	wg.Wait()
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !report.OK() || report.Rows != writers*each || report.HeadSeq != writers*each {
		t.Fatalf("report = %+v", report)
	}
}

func TestNewChainRejectsNilSink(t *testing.T) {
	if _, err := NewChain(nil); err == nil {
		t.Fatal("nil sink accepted")
	}
}

func TestNilChainMethods(t *testing.T) {
	var c *Chain
	if _, err := c.Append(context.Background(), Record{Action: "a"}); err == nil {
		t.Fatal("nil chain append accepted")
	}
	if _, err := c.Head(context.Background()); err == nil {
		t.Fatal("nil chain head accepted")
	}
	var s *FileSink
	if err := s.Append(context.Background(), Record{}); err == nil {
		t.Fatal("nil sink append accepted")
	}
	if _, err := s.Head(context.Background()); err == nil {
		t.Fatal("nil sink head accepted")
	}
	if err := NewFileSink("").Append(context.Background(), Record{}); err == nil {
		t.Fatal("sink without path accepted")
	}
}

func TestChainHeadEmpty(t *testing.T) {
	sink := NewFileSink(filepath.Join(t.TempDir(), "audit.jsonl"))
	if _, err := sink.Head(context.Background()); err != ErrEmpty {
		t.Fatalf("Head on empty sink = %v", err)
	}
}

func TestVerifyCatchesTamperedMiddleRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeChain(t, path, 3)
	lines := readFileLines(t, path)
	var rec Record
	if err := json.Unmarshal([]byte(lines[1]), &rec); err != nil {
		t.Fatalf("decode: %v", err)
	}
	rec.Actor = "tampered"
	edited, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	lines[1] = string(edited)
	writeFileLines(t, path, lines)

	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if report.OK() {
		t.Fatal("tampered middle record verified")
	}
	if !hasProblem(report, 2, "hash mismatch") {
		t.Fatalf("problems = %+v", report.Problems)
	}
}

func TestVerifyCatchesDroppedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeChain(t, path, 3)
	lines := readFileLines(t, path)
	writeFileLines(t, path, []string{lines[0], lines[2]})
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !hasProblem(report, 2, "prev_hash does not match") || !hasProblem(report, 2, "follows seq") {
		t.Fatalf("problems = %+v", report.Problems)
	}
}

func TestVerifyCatchesBadGenesis(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	chain, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	rec, err := chain.Append(context.Background(), Record{Action: "a"})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	rec.Seq = 2
	rec.PrevHash = "other"
	hash, err := HashRecord(rec)
	if err != nil {
		t.Fatalf("HashRecord: %v", err)
	}
	rec.Hash = hash
	data, _ := json.Marshal(rec)
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !hasProblem(report, 1, "does not start at seq 1") || !hasProblem(report, 1, "carries a prev_hash") {
		t.Fatalf("problems = %+v", report.Problems)
	}
}

func TestVerifyReportsMalformedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	lines := []string{
		`not json`,
		`[]`,
		`{"seq":1}`,
		`{"seq":"x","hash":"h"}`,
		`{"seq":1,"hash":""}`,
	}
	writeFileLines(t, path, lines)
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if report.Rows != len(lines) || len(report.Problems) != len(lines) {
		t.Fatalf("report = %+v", report)
	}
	for _, p := range report.Problems {
		if p.Reason == "" {
			t.Fatalf("empty reason: %+v", p)
		}
	}
}

func TestProblemString(t *testing.T) {
	if got := (Problem{Line: 3, Seq: 9, Reason: "why"}).String(); !strings.Contains(got, "seq 9") || !strings.Contains(got, "line 3") {
		t.Fatalf("String = %q", got)
	}
	if got := (Problem{Line: 3, Reason: "why"}).String(); !strings.Contains(got, "line 3") {
		t.Fatalf("String = %q", got)
	}
}

func TestVerifyReaderUnreadableError(t *testing.T) {
	if _, err := Verify(filepath.Join(t.TempDir(), "missing.jsonl")); err == nil {
		t.Fatal("Verify on missing file succeeded")
	}
	if _, err := VerifyReader("x", errReader{}); err == nil {
		t.Fatal("VerifyReader did not surface a read error")
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, os.ErrPermission }

func writeChain(t *testing.T, path string, n int) {
	t.Helper()
	chain, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for i := 0; i < n; i++ {
		if _, err := chain.Append(context.Background(), Record{Actor: "actor", Subject: "subject", Action: "write"}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
}

func readFileLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func writeFileLines(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func hasProblem(report Report, line int, contains string) bool {
	for _, p := range report.Problems {
		if p.Line == line && strings.Contains(p.Reason, contains) {
			return true
		}
	}
	return false
}

func TestCanonicalStringAndOrderingEdges(t *testing.T) {
	in := `{"s":"a\b\f\r\u0001","k":1,"ka":2,"k😀":3,"ké":4}`
	got, err := CanonicalJSON([]byte(in))
	if err != nil {
		t.Fatalf("CanonicalJSON: %v", err)
	}
	if !strings.Contains(string(got), `\b\f\r\u0001`) {
		t.Fatalf("control escapes missing: %s", got)
	}
	// "k" sorts before "ka", and a BMP character sorts before a surrogate pair.
	if !strings.Contains(string(got), `"k":1,"ka":2,"ké":4,"k😀":3`) {
		t.Fatalf("member order = %s", got)
	}
}

func TestAppendCanonicalRejectsUnknownType(t *testing.T) {
	if _, err := appendCanonical(nil, struct{}{}); err == nil {
		t.Fatal("unsupported value accepted")
	}
}

func TestCanonicalNumberRejectsNonFinite(t *testing.T) {
	for _, n := range []string{"NaN", "Infinity", "-Infinity", "abc"} {
		if _, err := canonicalNumber(json.Number(n)); err == nil {
			t.Fatalf("number %q accepted", n)
		}
	}
}

type failingSink struct {
	headErr   error
	appendErr error
	rec       Record
	empty     bool
}

func (s *failingSink) Head(context.Context) (Record, error) {
	if s.headErr != nil {
		return Record{}, s.headErr
	}
	if s.empty {
		return Record{}, ErrEmpty
	}
	return s.rec, nil
}

func (s *failingSink) Append(_ context.Context, rec Record) error {
	if s.appendErr != nil {
		return s.appendErr
	}
	s.rec = rec
	return nil
}

func TestChainSurfacesSinkErrors(t *testing.T) {
	headFail := &failingSink{headErr: os.ErrPermission}
	chain, err := NewChain(headFail)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	if _, err := chain.Append(context.Background(), Record{Action: "a"}); err == nil {
		t.Fatal("head error was swallowed")
	}

	appendFail := &failingSink{empty: true, appendErr: os.ErrPermission}
	chain, err = NewChain(appendFail)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	if _, err := chain.Append(context.Background(), Record{Action: "a"}); err == nil {
		t.Fatal("append error was swallowed")
	}

	chain, err = NewChain(&failingSink{empty: true})
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	if _, err := chain.Append(context.Background(), Record{}); err == nil {
		t.Fatal("invalid record accepted")
	}
	if _, err := chain.Head(context.Background()); err != ErrEmpty {
		t.Fatalf("Head on empty chain = %v", err)
	}
}

func TestFileSinkErrorsAndEmptyFile(t *testing.T) {
	dir := t.TempDir()
	// A parent that is a file makes directory creation fail.
	parentFile := filepath.Join(dir, "parent")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := NewFileSink(filepath.Join(parentFile, "audit.jsonl")).Append(context.Background(), Record{Action: "a"}); err == nil {
		t.Fatal("append under a file parent succeeded")
	}
	// A path that is a directory makes opening fail.
	if err := NewFileSink(dir).Append(context.Background(), Record{Action: "a"}); err == nil {
		t.Fatal("append to a directory succeeded")
	}
	// An existing empty file is an empty chain.
	empty := filepath.Join(dir, "empty.jsonl")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := NewFileSink(empty).Head(context.Background()); err != ErrEmpty {
		t.Fatalf("Head on empty file = %v", err)
	}
	// A malformed line is surfaced, not skipped.
	bad := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(bad, []byte("not json\n"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := NewFileSink(bad).Head(context.Background()); err == nil {
		t.Fatal("malformed journal line was accepted")
	}
}

func TestVerifySkipsBlankLinesAndAcceptsNoTrailingNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	chain, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := chain.Append(context.Background(), Record{Action: "a"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	data = append([]byte("\n  \n"), data...)
	data = append(data, []byte("\n\n")...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !report.OK() || report.Rows != 1 {
		t.Fatalf("report = %+v", report)
	}
}

func TestVerifyDecodeRowNull(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeFileLines(t, path, []string{"null"})
	report, err := Verify(path)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if !hasProblem(report, 1, "not a JSON object") {
		t.Fatalf("problems = %+v", report.Problems)
	}
}
