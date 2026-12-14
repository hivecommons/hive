package auditchain

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/hivecommons/hive/crux/audit"
)

// cruxOptions are the crux/audit options that read this package's contract
// (hivecommons/hive#22904).
func cruxOptions() []audit.Option {
	return []audit.Option{audit.WithHashField(FieldRowHash), audit.WithAnchoredStart()}
}

func cruxVerify(t *testing.T, data []byte) audit.Report {
	t.Helper()
	r, err := audit.VerifyReaderWith("audit.jsonl", bytes.NewReader(data), cruxOptions()...)
	if err != nil {
		t.Fatalf("crux VerifyReaderWith: %v", err)
	}
	return r
}

func TestCruxAuditVerifiesAuditchainLog(t *testing.T) {
	lines := sealedLog(t,
		`{"ts":"2026-01-01T00:00:00Z","action":"grant","who":"a"}`,
		`{"ts":"2026-01-01T00:00:01Z","kind":"no action member","at":42,"extra":{"n":1.5,"s":"a<b"}}`,
		`{"anything":[true,null,"x"]}`,
	)
	data := join(lines)

	own := VerifyLines("audit.jsonl", data)
	r := cruxVerify(t, data)
	if !r.OK() {
		t.Fatalf("crux/audit reported problems on an auditchain log: %+v", r.Problems)
	}
	if r.Rows != 3 || r.FirstSeq != 1 || r.Anchor != "" {
		t.Fatalf("report = %+v", r)
	}
	if int64(r.HeadSeq) != own.Head.Seq || r.HeadHash != own.Head.Hash {
		t.Fatalf("crux head seq %d hash %s, auditchain head %+v", r.HeadSeq, r.HeadHash, own.Head)
	}

	// An edit auditchain detects, crux/audit detects too.
	edited := append([][]byte(nil), lines...)
	edited[1] = bytes.Replace(edited[1], []byte(`"a<b"`), []byte(`"a<c"`), 1)
	if bytes.Equal(edited[1], lines[1]) {
		t.Fatal("test did not change the row")
	}
	if cruxVerify(t, join(edited)).OK() {
		t.Fatal("crux/audit accepted an edited auditchain row")
	}
}

func TestCruxAuditVerifiesRotatedAuditchainLog(t *testing.T) {
	lines := sealedLog(t, `{"a":1}`, `{"a":2}`, `{"a":3}`)
	data := join(lines[1:])
	own := VerifyLines("", data)
	r := cruxVerify(t, data)
	if !r.OK() {
		t.Fatalf("crux/audit reported problems on a rotated auditchain log: %+v", r.Problems)
	}
	if r.FirstSeq != 2 || r.Anchor == "" || r.Anchor != own.Anchor {
		t.Fatalf("crux anchor %q at seq %d, auditchain anchor %q", r.Anchor, r.FirstSeq, own.Anchor)
	}
}

func TestCruxAuditChainExtendsAuditchainLog(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "audit.jsonl")
	lines := sealedLog(t, `{"ts":"t1","action":"a"}`, `{"ts":"t2","at":"not a timestamp"}`)
	if err := os.WriteFile(path, join(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	chain, err := audit.NewChain(audit.NewFileSinkWith(path, audit.WithHashField(FieldRowHash)))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := chain.Append(ctx, audit.Record{Actor: "hive", Subject: "s", Action: "act"})
	if err != nil {
		t.Fatalf("crux Append onto auditchain log: %v", err)
	}
	if rec.Seq != 3 {
		t.Fatalf("appended seq %d, want 3", rec.Seq)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	own := VerifyLines(path, data)
	if !own.OK() || own.Head.Seq != 3 || own.Head.Hash != rec.Hash {
		t.Fatalf("auditchain rejected a row crux/audit appended: %+v", own)
	}
	if r := cruxVerify(t, data); !r.OK() || r.HeadHash != rec.Hash {
		t.Fatalf("crux/audit report = %+v", r)
	}
}
