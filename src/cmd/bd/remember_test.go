package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/beads"
)

func TestRememberArguments(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		code   int
		output string
		title  string
	}{
		{"long help", []string{"--help"}, 0, "Usage: bd remember", ""},
		{"short help", []string{"-h"}, 0, "Usage: bd remember", ""},
		{"unknown flag", []string{"--unknown"}, 1, "unknown option", ""},
		{"flag after fact", []string{"fact", "-x"}, 1, "unknown option", ""},
		{"empty after separator", []string{"--"}, 1, "requires a fact string", ""},
		{"escaped dash", []string{"--", "--help", "-x"}, 0, "Remembered:", "--help -x"},
		{"normal fact", []string{"a", "fact"}, 0, "Remembered:", "a fact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("BD_DIR", dir)
			cmd := exec.Command(os.Args[0], "-test.run=^TestBDHelperProcess$")
			cmd.Env = append(os.Environ(), "BD_HELPER_PROCESS=1", "BD_HELPER_ARGS="+strings.Join(append([]string{"remember"}, tc.args...), "\x1f"))
			out, err := cmd.CombinedOutput()
			if tc.code == 0 && err != nil {
				t.Fatalf("command failed: %v: %s", err, out)
			}
			if tc.code != 0 {
				exit, ok := err.(*exec.ExitError)
				if !ok || exit.ExitCode() != tc.code {
					t.Fatalf("exit = %v, want %d: %s", err, tc.code, out)
				}
			}
			if !strings.Contains(string(out), tc.output) {
				t.Errorf("output = %q, want %q", out, tc.output)
			}
			items := reloadStore(t, dir).List(beads.ListFilter{})
			if tc.title == "" {
				if len(items) != 0 {
					t.Fatalf("unexpected beads: %+v", items)
				}
			} else if len(items) != 1 || items[0].Title != tc.title {
				t.Fatalf("beads = %+v, want one titled %q", items, tc.title)
			}
		})
	}
}
