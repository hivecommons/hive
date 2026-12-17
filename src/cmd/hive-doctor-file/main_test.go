package main

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/doctor"
)

type call struct {
	name string
	args []string
}

type fakeRunner struct {
	calls   []call
	list    string
	create  string
	comment string
	err     error
}

func (f *fakeRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, call{name: name, args: args})
	if f.err != nil {
		return nil, f.err
	}
	if len(args) >= 2 && args[0] == "issue" {
		switch args[1] {
		case "list":
			if f.list == "" {
				return []byte("[]"), nil
			}
			return []byte(f.list), nil
		case "create":
			if f.create == "" {
				return []byte("https://github.com/example/repo/issues/77"), nil
			}
			return []byte(f.create), nil
		case "comment":
			return []byte(f.comment), nil
		}
	}
	return nil, fmt.Errorf("unexpected command %s %v", name, args)
}

func baseArgs(ledger string) []string {
	return []string{
		"--repo", "example/repo",
		"--hive-id", "hive-1",
		"--version", "v6.271.0",
		"--commit", "abc1234",
		"--signal", "relay-state",
		"--summary", "a relay stopped heartbeating",
		"--checked", "health: ok; relay-state: contributor idle 40m",
		"--repro", "GET /api/contribute/fleet shows last_activity 40m ago",
		"--contributor", "joerunde",
		"--ledger", ledger,
	}
}

func TestRunRefusesAnUndeclaredAction(t *testing.T) {
	runner := &fakeRunner{}
	var out, errw bytes.Buffer
	args := append(baseArgs(filepath.Join(t.TempDir(), "ledger.json")), "--action", "merge")
	if code := run(args, &out, &errw, runner); code != exitRefused {
		t.Fatalf("exit = %d, want %d", code, exitRefused)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("refused action ran %d commands, want none", len(runner.calls))
	}
	if !strings.Contains(errw.String(), "not a declared hive-doctor action") {
		t.Errorf("stderr = %q, want the refusal", errw.String())
	}
}

func TestRunFilesThroughTheFiler(t *testing.T) {
	runner := &fakeRunner{}
	var out, errw bytes.Buffer
	args := baseArgs(filepath.Join(t.TempDir(), "ledger.json"))
	if code := run(args, &out, &errw, runner); code != exitOK {
		t.Fatalf("exit = %d (%s), want %d", code, errw.String(), exitOK)
	}
	var created bool
	for _, c := range runner.calls {
		if len(c.args) >= 2 && c.args[0] == "issue" && c.args[1] == "create" {
			created = true
			joined := strings.Join(c.args, " ")
			if !strings.Contains(joined, doctor.TitlePrefix) {
				t.Errorf("create args missing the doctor title prefix: %s", joined)
			}
		}
	}
	if !created {
		t.Fatalf("no issue create call; calls: %+v", runner.calls)
	}
	if !strings.Contains(out.String(), "filed") {
		t.Errorf("stdout = %q, want the filed outcome", out.String())
	}
}

func TestRunCommentsOnADuplicateSignal(t *testing.T) {
	marker := doctor.MarkerForSignalKey("hive-1::relay-state")
	runner := &fakeRunner{list: fmt.Sprintf(`[{"number":42,"url":"https://example.invalid/issues/42","body":"%s"}]`, marker)}
	var out, errw bytes.Buffer
	if code := run(baseArgs(filepath.Join(t.TempDir(), "ledger.json")), &out, &errw, runner); code != exitOK {
		t.Fatalf("exit = %d (%s), want %d", code, errw.String(), exitOK)
	}
	var commented, created bool
	for _, c := range runner.calls {
		if len(c.args) >= 2 && c.args[0] == "issue" {
			switch c.args[1] {
			case "comment":
				commented = true
			case "create":
				created = true
			}
		}
	}
	if !commented || created {
		t.Fatalf("duplicate signal: commented=%v created=%v, want comment only", commented, created)
	}
}

func TestRunRefusesAnIncompleteReport(t *testing.T) {
	runner := &fakeRunner{}
	var out, errw bytes.Buffer
	args := baseArgs(filepath.Join(t.TempDir(), "ledger.json"))
	args = removeFlag(args, "--version")
	if code := run(args, &out, &errw, runner); code != exitRefused {
		t.Fatalf("exit = %d, want %d", code, exitRefused)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("an incomplete report ran %d commands, want none", len(runner.calls))
	}
}

func TestRunStopsAtTheDailyCapFromTheLedger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.json")
	ledger := doctor.FileLedger{HiveID: "hive-1", Path: path}
	day := timeNowUTC()
	for i := 0; i < doctor.MaxWritesPerDay; i++ {
		if _, err := ledger.Reserve(day, "hive-1", doctor.MaxWritesPerDay); err != nil {
			t.Fatalf("reserve %d: %v", i, err)
		}
	}
	runner := &fakeRunner{}
	var out, errw bytes.Buffer
	if code := run(baseArgs(path), &out, &errw, runner); code != exitCapped {
		t.Fatalf("exit = %d (%s), want %d", code, errw.String(), exitCapped)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("a capped run ran %d commands, want none", len(runner.calls))
	}
}

func timeNowUTC() string {
	return time.Now().UTC().Format("2006-01-02")
}

func removeFlag(args []string, name string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == name {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}
