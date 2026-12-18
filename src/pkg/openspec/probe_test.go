package openspec

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFakeOpenSpec(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary is POSIX-only")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "openspec")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbe_ReportsPresentBinaryAndVersion(t *testing.T) {
	// The pinned release answers `--version` with the bare version number
	// (verified against the v2.3.0 release binary).
	bin := writeFakeOpenSpec(t, `echo "2.3.0"`)
	res, err := Probe(context.Background(), " "+bin+" ")
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !res.Present || res.Version != "2.3.0" || res.Binary != bin {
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
	if !strings.Contains(err.Error(), "openspec --version") {
		t.Fatalf("error should name the probe command: %v", err)
	}
}

func TestProbe_NonZeroExitSurfacesStderr(t *testing.T) {
	bin := writeFakeOpenSpec(t, `echo "boom: no root" >&2; exit 3`)
	_, err := Probe(context.Background(), bin)
	if err == nil || !strings.Contains(err.Error(), "boom: no root") {
		t.Fatalf("expected stderr in error, got %v", err)
	}
}

func TestProbe_EmptyBinaryDefaultsToPATHName(t *testing.T) {
	bin := writeFakeOpenSpec(t, `echo 2.3.0`)
	t.Setenv("PATH", filepath.Dir(bin))
	res, err := Probe(context.Background(), "")
	if err != nil {
		t.Fatalf("Probe with default name: %v", err)
	}
	if res.Binary != "openspec" || res.Version != "2.3.0" {
		t.Fatalf("unexpected result: %+v", res)
	}
}
