package speckit

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeSpecify(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary is POSIX-only")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "specify")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbe_ReportsPresentBinaryAndVersion(t *testing.T) {
	// The pinned release answers `version --json` with the version envelope
	// whose cli_version the probe reads (github/spec-kit
	// src/specify_cli/command_version.py).
	bin := writeFakeSpecify(t, `echo '{"cli_version":"1.4.9","runtime":{"python":"3.11"},"system":{"platform":"darwin"},"features":{}}'`)
	res, err := Probe(context.Background(), " "+bin+" ")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !res.Present || res.Version != "1.4.9" || res.Binary != bin {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestProbe_MissingBinaryIsNotPresent(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "definitely-not-here")
	res, err := Probe(context.Background(), missing)
	if err == nil {
		t.Fatal("expected error for missing binary")
	}
	if res.Present || res.Version != "" || res.Binary != missing {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(err.Error(), "specify version --json") {
		t.Fatalf("error should name the probe command: %v", err)
	}
}

func TestProbe_UnparseableVersionOutputFails(t *testing.T) {
	bin := writeFakeSpecify(t, `echo 'Spec Kit CLI 1.4.9 (text banner)'`)
	_, err := Probe(context.Background(), bin)
	if err == nil || !strings.Contains(err.Error(), "cli_version") {
		t.Fatalf("expected a parse error naming cli_version, got %v", err)
	}
}

func TestProbe_EmptyBinaryDefaultsToPATHName(t *testing.T) {
	bin := writeFakeSpecify(t, `echo '{"cli_version":"1.4.9"}'`)
	t.Setenv("PATH", filepath.Dir(bin))
	res, err := Probe(context.Background(), "")
	if err != nil {
		t.Fatalf("Probe with default name: %v", err)
	}
	if res.Binary != "specify" || res.Version != "1.4.9" {
		t.Fatalf("unexpected result: %+v", res)
	}
}
