package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/dashboard/skin"
)

func TestRunWritesThenChecksClean(t *testing.T) {
	out := filepath.Join(t.TempDir(), "skin.schema.json")
	var stderr bytes.Buffer
	if code := run([]string{"-out", out}, &stderr); code != 0 {
		t.Fatalf("write: exit %d, stderr %q", code, stderr.String())
	}
	want, err := skin.SchemaJSON()
	if err != nil {
		t.Fatal(err)
	}
	have, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(have, want) {
		t.Fatal("written file differs from SchemaJSON")
	}
	if code := run([]string{"-check", "-out", out}, &stderr); code != 0 {
		t.Fatalf("check on fresh file: exit %d, stderr %q", code, stderr.String())
	}
}

func TestRunCheckReportsStaleFile(t *testing.T) {
	out := filepath.Join(t.TempDir(), "skin.schema.json")
	if err := os.WriteFile(out, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{"-check", "-out", out}, &stderr); code != 1 {
		t.Fatalf("check on stale file: exit %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "is stale") {
		t.Fatalf("stderr %q does not say the file is stale", stderr.String())
	}
}

func TestRunErrors(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "missing", "skin.schema.json")
	cases := map[string][]string{
		"unknown flag":       {"-nope"},
		"check missing file": {"-check", "-out", missingDir},
		"write missing dir":  {"-out", missingDir},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(args, &stderr); code != 2 {
				t.Fatalf("exit %d, want 2 (stderr %q)", code, stderr.String())
			}
		})
	}
}

func TestRunReportsSchemaError(t *testing.T) {
	orig := schemaJSON
	t.Cleanup(func() { schemaJSON = orig })
	schemaJSON = func() ([]byte, error) { return nil, errors.New("boom") }
	var stderr bytes.Buffer
	if code := run([]string{"-out", filepath.Join(t.TempDir(), "x.json")}, &stderr); code != 2 {
		t.Fatalf("exit %d, want 2 (stderr %q)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Fatalf("stderr %q does not carry the schema error", stderr.String())
	}
}
