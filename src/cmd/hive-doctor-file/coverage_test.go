package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/doctor"
)

func TestRunRequiresRepo(t *testing.T) {
	var out, errw bytes.Buffer
	args := removeFlag(baseArgs(filepath.Join(t.TempDir(), "l.json")), "--repo")
	if code := run(args, &out, &errw, &fakeRunner{}); code != exitRefused {
		t.Fatalf("exit = %d, want %d", code, exitRefused)
	}
}

func TestRunRejectsUnknownFlag(t *testing.T) {
	var out, errw bytes.Buffer
	if code := run([]string{"--no-such-flag"}, &out, &errw, &fakeRunner{}); code != exitRefused {
		t.Fatalf("exit = %d, want %d", code, exitRefused)
	}
}

func TestRunNamesTheRefusalReasonForARefusedAction(t *testing.T) {
	var out, errw bytes.Buffer
	args := append(baseArgs(filepath.Join(t.TempDir(), "l.json")), "--action", string(doctor.ActionMerge))
	if code := run(args, &out, &errw, &fakeRunner{}); code != exitRefused {
		t.Fatalf("exit = %d, want %d", code, exitRefused)
	}
	if !strings.Contains(errw.String(), "refused because") {
		t.Errorf("stderr = %q, want the refusal reason", errw.String())
	}
}

func TestRunDryRunPrintsWithoutWriting(t *testing.T) {
	runner := &fakeRunner{}
	var out, errw bytes.Buffer
	args := append(baseArgs(filepath.Join(t.TempDir(), "l.json")), "--dry-run")
	if code := run(args, &out, &errw, runner); code != exitOK {
		t.Fatalf("exit = %d (%s), want %d", code, errw.String(), exitOK)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("dry run ran %d commands, want none", len(runner.calls))
	}
	if !strings.Contains(out.String(), doctor.TitlePrefix) || !strings.Contains(out.String(), "Hive doctor report") {
		t.Errorf("dry run output missing title or body: %q", out.String())
	}
}

func TestRunReportsAFailedWrite(t *testing.T) {
	runner := &fakeRunner{err: errors.New("gh broke")}
	var out, errw bytes.Buffer
	if code := run(baseArgs(filepath.Join(t.TempDir(), "l.json")), &out, &errw, runner); code != exitFailed {
		t.Fatalf("exit = %d, want %d", code, exitFailed)
	}
	if !strings.Contains(errw.String(), "gh broke") {
		t.Errorf("stderr = %q, want the gh error", errw.String())
	}
}

func TestCliSinkFindOpenErrors(t *testing.T) {
	sink := cliSink{runner: &fakeRunner{list: "not json"}, repo: "example/repo"}
	if _, err := sink.FindOpen(context.Background(), "hive-1::status"); err == nil {
		t.Fatal("unparseable list output must be an error")
	}
	sink = cliSink{runner: &fakeRunner{list: `[{"number":1,"body":"other"}]`}, repo: "example/repo"}
	got, err := sink.FindOpen(context.Background(), "hive-1::status")
	if err != nil || got != nil {
		t.Fatalf("FindOpen = (%v, %v), want no match", got, err)
	}
}

func TestCliSinkCommentPassesIssueNumber(t *testing.T) {
	runner := &fakeRunner{}
	sink := cliSink{runner: runner, repo: "example/repo"}
	payload := doctor.Payload{HiveID: "hive-1", Signal: "status"}
	if err := sink.Comment(context.Background(), doctor.ExistingIssue{Number: 9}, payload); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || runner.calls[0].args[2] != "9" {
		t.Fatalf("calls = %+v, want one comment on #9", runner.calls)
	}
}

func TestParseIssueRef(t *testing.T) {
	cases := map[string]doctor.ExistingIssue{
		"Created https://github.com/o/r/issues/12.\n": {Number: 12, URL: "https://github.com/o/r/issues/12"},
		"https://github.com/o/r/issues/abc":           {URL: "https://github.com/o/r/issues/abc"},
		"nothing useful":                              {},
	}
	for in, want := range cases {
		if got := parseIssueRef(in); got != want {
			t.Errorf("parseIssueRef(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestWriteTempBodyFailsWithoutTempDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("TMPDIR is not consulted on windows")
	}
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if _, _, err := writeTempBody("x"); err == nil {
		t.Fatal("writeTempBody must fail when the temp dir does not exist")
	}
	sink := cliSink{runner: &fakeRunner{}, repo: "example/repo"}
	if _, err := sink.Create(context.Background(), doctor.Payload{}); err == nil {
		t.Error("Create must surface the temp file error")
	}
	if err := sink.Comment(context.Background(), doctor.ExistingIssue{Number: 1}, doctor.Payload{}); err == nil {
		t.Error("Comment must surface the temp file error")
	}
}

func TestWriteTempBodyRoundTrip(t *testing.T) {
	name, cleanup, err := writeTempBody("hello")
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(name)
	if err != nil || string(b) != "hello" {
		t.Fatalf("read back (%q, %v)", b, err)
	}
	cleanup()
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Errorf("cleanup left %s behind", name)
	}
}

func TestExecRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell utilities")
	}
	out, err := execRunner{}.Output(context.Background(), "sh", "-c", "printf ok")
	if err != nil || string(out) != "ok" {
		t.Fatalf("Output = (%q, %v)", out, err)
	}
	_, err = execRunner{}.Output(context.Background(), "sh", "-c", "echo boom >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want stderr in the error", err)
	}
	_, err = execRunner{}.Output(context.Background(), "sh", "-c", "exit 4")
	if err == nil {
		t.Fatal("non-zero exit without stderr must be an error")
	}
	if _, err := (execRunner{}).Output(context.Background(), filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("a missing binary must be an error")
	}
}

func TestCliSinkCreateSurfacesGhError(t *testing.T) {
	sink := cliSink{runner: &fakeRunner{err: errors.New("gh create failed")}, repo: "example/repo"}
	if _, err := sink.Create(context.Background(), doctor.Payload{HiveID: "hive-1", Signal: "status"}); err == nil {
		t.Fatal("Create must surface the gh error")
	}
}
