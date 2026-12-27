package commands

import (
	"path/filepath"
	"strings"
	"testing"
)

// The Justfile launcher captures the stdout of `hives instance` as the
// instance directory, so the line that names the server goes to stderr.
func TestHivesInstanceNamesTheLiteLLMServer(t *testing.T) {
	h := newHivesHarness(t)
	set := twoHives()
	set.Profiles[0].Backend = "litellm"
	set.Profiles[1].Backend = "claude"
	h.seed(t, set)
	t.Setenv("HIVE_LITELLM_ENDPOINT", "https://caller.example:4000")

	if err := h.run(t, "", "hives", "instance", "acme"); err != nil {
		t.Fatal(err)
	}
	if got, want := h.out.String(), filepath.Join(h.dir, "instances", "acme")+"\n"; got != want {
		t.Errorf("stdout = %q, want only the directory %q", got, want)
	}
	want := "Model server: https://caller.example:4000 (HIVE_LITELLM_ENDPOINT from this environment)\n"
	if got := h.errs.String(); !strings.Contains(got, want) {
		t.Errorf("stderr = %q, want the line %q", got, want)
	}

	if err := h.run(t, "", "hives", "instance", "other"); err != nil {
		t.Fatal(err)
	}
	if got := h.errs.String(); strings.Contains(got, "Model server") {
		t.Errorf("stderr = %q, want no server line for a claude instance", got)
	}
}
