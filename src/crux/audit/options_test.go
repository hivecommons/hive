package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// sealForeign chains an arbitrary JSON object the way a writer with its own
// row shape would: seq, prev_hash and the hash under field.
func sealForeign(t *testing.T, field, object string, seq uint64, prev string) (string, string) {
	t.Helper()
	obj, err := decodeObject([]byte(object))
	if err != nil {
		t.Fatalf("decode %s: %v", object, err)
	}
	obj[fieldSeq] = json.Number(strconv.FormatUint(seq, 10))
	if prev != "" {
		obj[fieldPrevHash] = prev
	}
	h, err := hashObjectField(cloneObject(obj), field)
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	obj[field] = h
	line, err := json.Marshal(obj)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(line), h
}

func foreignChain(t *testing.T, field string, objects ...string) (lines, hashes []string) {
	t.Helper()
	prev := ""
	for i, o := range objects {
		line, h := sealForeign(t, field, o, uint64(i+1), prev)
		lines = append(lines, line)
		hashes = append(hashes, h)
		prev = h
	}
	return lines, hashes
}

func verifyLines(t *testing.T, lines []string, opts ...Option) Report {
	t.Helper()
	r, err := VerifyReaderWith("x", strings.NewReader(strings.Join(lines, "\n")+"\n"), opts...)
	if err != nil {
		t.Fatalf("VerifyReaderWith: %v", err)
	}
	return r
}

func TestVerifyWithHashFieldReadsForeignRows(t *testing.T) {
	lines, hashes := foreignChain(t, "row_hash",
		`{"ts":"2026-01-01T00:00:00Z","kind":"grant","extra":{"n":1.5,"tags":["a","b"]}}`,
		`{"ts":"2026-01-01T00:00:01Z","kind":"revoke","at":17}`,
		`{"anything":null}`,
	)
	r := verifyLines(t, lines, WithHashField("row_hash"))
	if !r.OK() {
		t.Fatalf("foreign chain reported problems: %+v", r.Problems)
	}
	if r.Rows != 3 || r.FirstSeq != 1 || r.HeadSeq != 3 || r.HeadHash != hashes[2] || r.Anchor != "" {
		t.Fatalf("report = %+v", r)
	}

	// The default contract still looks for "hash".
	def := verifyLines(t, lines)
	if def.OK() || !hasProblem(def, 1, "record has no hash") {
		t.Fatalf("default verification accepted row_hash rows: %+v", def.Problems)
	}

	// A member Record does not know about is still covered by the hash.
	tampered := append([]string(nil), lines...)
	tampered[0] = strings.Replace(tampered[0], `"tags":["a","b"]`, `"tags":["a","c"]`, 1)
	if tampered[0] == lines[0] {
		t.Fatal("test did not change the row")
	}
	tr := verifyLines(t, tampered, WithHashField("row_hash"))
	if !hasProblem(tr, 1, "hash mismatch") {
		t.Fatalf("edit of an unknown member went undetected: %+v", tr.Problems)
	}

	missing := verifyLines(t, []string{`{"seq":1,"hash":"h"}`}, WithHashField("row_hash"))
	if !hasProblem(missing, 1, "record has no row_hash") {
		t.Fatalf("problems = %+v", missing.Problems)
	}
}

func TestVerifyWithAnchoredStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeChain(t, path, 3)
	lines := readFileLines(t, path)
	var first Record
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("decode: %v", err)
	}
	rotated := lines[1:]

	def := verifyLines(t, rotated)
	if !hasProblem(def, 1, "does not start at seq 1") || !hasProblem(def, 1, "carries a prev_hash") || def.Anchor != "" {
		t.Fatalf("default verification accepted an anchored start: %+v", def)
	}

	r := verifyLines(t, rotated, WithAnchoredStart())
	if !r.OK() {
		t.Fatalf("rotated chain reported problems: %+v", r.Problems)
	}
	if r.FirstSeq != 2 || r.HeadSeq != 3 || r.Anchor != first.Hash {
		t.Fatalf("report = %+v, want anchor %s", r, first.Hash)
	}

	// The genesis chain still verifies, with no anchor.
	if g := verifyLines(t, lines, WithAnchoredStart()); !g.OK() || g.Anchor != "" {
		t.Fatalf("genesis chain: %+v", g)
	}

	// A first row without prev_hash must still be the genesis row.
	line, _ := sealForeign(t, fieldHash, `{"action":"a"}`, 5, "")
	if bad := verifyLines(t, []string{line}, WithAnchoredStart()); !hasProblem(bad, 1, "does not start at seq 1") {
		t.Fatalf("problems = %+v", bad.Problems)
	}

	// Links after the anchor are still checked.
	broken := []string{rotated[0], lines[0]}
	if b := verifyLines(t, broken, WithAnchoredStart()); !hasProblem(b, 2, "prev_hash does not match") {
		t.Fatalf("problems = %+v", b.Problems)
	}
}

func TestVerifyWithFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	writeChain(t, path, 2)
	r, err := VerifyWith(path, nil, WithHashField(""))
	if err != nil || !r.OK() || r.HeadSeq != 2 {
		t.Fatalf("VerifyWith = %+v, %v", r, err)
	}
	if _, err := VerifyWith(filepath.Join(t.TempDir(), "missing.jsonl")); err == nil {
		t.Fatal("VerifyWith on missing file succeeded")
	}
}

func TestFileSinkWithHashFieldExtendsForeignChain(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	lines, hashes := foreignChain(t, "row_hash",
		`{"ts":"t1","kind":"grant"}`,
		`{"ts":"t2","kind":"revoke","at":"not a timestamp","extra":[1,2]}`,
	)
	writeFileLines(t, path, lines)

	chain, err := NewChain(NewFileSinkWith(path, WithHashField("row_hash")))
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	head, err := chain.Head(ctx)
	if err != nil {
		t.Fatalf("Head: %v", err)
	}
	if head.Seq != 2 || head.Hash != hashes[1] {
		t.Fatalf("head = %+v, want seq 2 hash %s", head, hashes[1])
	}
	rec, err := chain.Append(ctx, Record{Actor: "a", Subject: "s", Action: "act"})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if rec.Seq != 3 || rec.PrevHash != hashes[1] {
		t.Fatalf("appended = %+v", rec)
	}
	all := readFileLines(t, path)
	if len(all) != 3 {
		t.Fatalf("lines = %d", len(all))
	}
	obj, err := decodeObject([]byte(all[2]))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := obj[fieldHash]; ok || obj["row_hash"] != rec.Hash {
		t.Fatalf("appended row does not carry row_hash: %s", all[2])
	}
	r, err := VerifyWith(path, WithHashField("row_hash"))
	if err != nil || !r.OK() || r.HeadSeq != 3 || r.HeadHash != rec.Hash {
		t.Fatalf("VerifyWith = %+v, %v", r, err)
	}
}

func TestFileSinkWithHashFieldHeadEdges(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	missing := NewFileSinkWith(filepath.Join(dir, "missing.jsonl"), WithHashField("row_hash"))
	if _, err := missing.Head(ctx); err != ErrEmpty {
		t.Fatalf("Head on missing file = %v", err)
	}
	// An empty chain starts at seq 1 and writes row_hash.
	chain, err := NewChain(missing)
	if err != nil {
		t.Fatalf("NewChain: %v", err)
	}
	if rec, err := chain.Append(ctx, Record{Action: "a"}); err != nil || rec.Seq != 1 || rec.PrevHash != "" {
		t.Fatalf("Append = %+v, %v", rec, err)
	}

	for name, line := range map[string]string{
		"blank only":  "",
		"malformed":   `{"seq":`,
		"no hash":     `{"seq":1,"hash":"h"}`,
		"bad seq":     `{"seq":-1,"row_hash":"h"}`,
		"seq missing": `{"row_hash":"h"}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "audit.jsonl")
			writeFileLines(t, path, []string{line})
			_, err := NewFileSinkWith(path, WithHashField("row_hash")).Head(ctx)
			if name == "blank only" {
				if err != ErrEmpty {
					t.Fatalf("Head = %v, want ErrEmpty", err)
				}
				return
			}
			if err == nil {
				t.Fatal("Head accepted a row it cannot chain from")
			}
		})
	}
}

func TestEncodeRecordDefaultIsUnchanged(t *testing.T) {
	rec := Record{Seq: 1, Action: "a", Hash: "h"}
	want, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	for _, field := range []string{"", fieldHash} {
		got, err := encodeRecord(rec, field)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("encodeRecord(%q) = %s, %v; want %s", field, got, err, want)
		}
	}
	if got := NewFileSinkWith("p").hashField; got != fieldHash {
		t.Fatalf("default hash field = %q", got)
	}
}
