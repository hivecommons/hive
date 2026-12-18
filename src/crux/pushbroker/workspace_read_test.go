package pushbroker

import (
	"slices"
	"testing"
)

func TestWorkspaceReadEnvMatchesObservationEnv(t *testing.T) {
	root := t.TempDir()
	in := []string{"KEEP=ordinary", "GITHUB_TOKEN=secret", "GIT_DIR=elsewhere"}
	got := WorkspaceReadEnv(in, root)
	if want := workspaceObservationEnv(in, root); !slices.Equal(got, want) {
		t.Fatalf("WorkspaceReadEnv = %q, want the observation environment %q", got, want)
	}
	if slices.Contains(got, "GITHUB_TOKEN=secret") || slices.Contains(got, "GIT_DIR=elsewhere") {
		t.Fatalf("read environment kept untrusted entries: %q", got)
	}
}

func TestWorkspaceConfigHostile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		want   bool
	}{
		{"empty", "", false},
		{"origin url", "local\x00remote.origin.url\nhttps://github.com/org/repo.git\x00", false},
		{"fsmonitor", "local\x00core.fsmonitor\nhelper\x00", true},
		{"clean filter", "local\x00filter.x.clean\nhelper\x00", true},
	} {
		if got := WorkspaceConfigHostile([]byte(tc.config)); got != tc.want {
			t.Errorf("%s: WorkspaceConfigHostile = %v, want %v", tc.name, got, tc.want)
		}
	}
}
