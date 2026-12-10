package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux/effectledger"
)

func TestEntry(t *testing.T) {
	var out bytes.Buffer
	if err := entry(&out, t.TempDir()); err != nil {
		t.Fatalf("entry: %v", err)
	}
	want := "first=Unknown ambiguous=true outcome=Applied writes=1 seq=1 audit_ok=true\n"
	if out.String() != want {
		t.Fatalf("output = %q, want %q", out.String(), want)
	}
}

func TestEntrySurfacesOpenError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := entry(&bytes.Buffer{}, blocker); err == nil {
		t.Fatal("entry accepted a file as its directory")
	}
}

func TestEntrySurfacesAuditOpenError(t *testing.T) {
	dir := t.TempDir()
	// The ledger directory exists, but the audit path is a directory.
	if err := os.Mkdir(filepath.Join(dir, "audit.jsonl"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := entry(&bytes.Buffer{}, dir); err == nil || !strings.Contains(err.Error(), "audit") {
		t.Fatalf("entry error = %v", err)
	}
}

func TestReconcilerNotApplied(t *testing.T) {
	out, err := (serviceReconciler{service: newFakeService()}).Reconcile(context.Background(), effectledger.Effect{Payload: []byte("x")})
	if err != nil || out != effectledger.NotApplied {
		t.Fatalf("out=%v err=%v", out, err)
	}
}

func TestRun(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(&out, &errOut); code != 0 {
		t.Fatalf("run = %d, stderr = %q", code, errOut.String())
	}
	if !strings.Contains(out.String(), "outcome=Applied") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunTempDirFailure(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	t.Setenv("TMPDIR", blocker)
	var out, errOut bytes.Buffer
	if code := run(&out, &errOut); code != 1 || errOut.Len() == 0 {
		t.Fatalf("run = %d, stderr = %q", code, errOut.String())
	}
}

func TestMainReturnsOnSuccess(t *testing.T) {
	main()
}

func TestRunInSurfacesEntryError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	var out, errOut bytes.Buffer
	if code := runIn(&out, &errOut, blocker); code != 1 || errOut.Len() == 0 {
		t.Fatalf("runIn = %d, stderr = %q", code, errOut.String())
	}
}
