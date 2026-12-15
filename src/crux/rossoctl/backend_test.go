package rossoctl

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/config"
	"github.com/hivecommons/hive/crux/conformance"
	cruxruntime "github.com/hivecommons/hive/crux/runtime"
)

func newBackend(t *testing.T) *Backend {
	t.Helper()
	s := harness(t, func(w http.ResponseWriter, _ *http.Request, id, _ string) { answer(w, id, "ok") })
	b, err := NewBackend(s.URL, s.URL, "control-token")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBackendRefusesMissingConfiguration(t *testing.T) {
	for _, c := range [][3]string{{"", "h", "t"}, {"c", "", "t"}, {"c", "h", " "}} {
		if _, err := NewBackend(c[0], c[1], c[2]); err == nil {
			t.Errorf("NewBackend(%q) accepted", c)
		}
	}
	if _, err := NewBackendFromEnv(func(string) string { return "" }); err == nil {
		t.Error("NewBackendFromEnv accepted an empty environment")
	}
}

func TestBackendDefinitionsAndPermissionGates(t *testing.T) {
	b := newBackend(t)
	modes := []struct {
		mode                 string
		issue, pr, mergeable bool
	}{
		{"ADVISORY", false, false, false},
		{"ISSUES_ONLY", true, false, false},
		{"ISSUES_AND_PRS", true, true, false},
		{"ISSUES_PRS_MERGE", true, true, true},
	}
	for _, m := range modes {
		b.AddAgent("probe", config.AgentConfig{Mode: m.mode, Backend: "claude", Model: "sonnet"})
		issue, pr, merge, ok := b.AgentCapabilities("probe")
		if !ok || issue != m.issue || pr != m.pr || merge != m.mergeable {
			t.Errorf("%s: capabilities issue=%t pr=%t merge=%t ok=%t", m.mode, issue, pr, merge, ok)
		}
		gates := []bool{
			b.AuthorizeIssueOpen("probe", 0, "issue") == nil,
			b.AuthorizePROpen("probe", 0) == nil,
			b.AuthorizePushBranch("probe", 0) == nil,
			b.AuthorizeMerge("probe", 0, "o/r") == nil,
		}
		for i, want := range []bool{m.issue, m.pr, m.pr, m.mergeable} {
			if gates[i] != want {
				t.Errorf("%s: gate %d = %t, want %t", m.mode, i, gates[i], want)
			}
		}
		if p, err := b.GetStatus("probe"); err != nil || p.Config.Model != "sonnet" {
			t.Errorf("definition does not read back: %+v %v", p, err)
		}
		b.RemoveAgent("probe")
		if _, ok := b.AllStatuses()["probe"]; ok {
			t.Fatal("agent listed after RemoveAgent")
		}
	}
	if b.AuthorizePROpen("missing", 0) == nil || b.AuthorizeMerge("missing", 0, "o/r") == nil {
		t.Error("gate allowed an unknown agent")
	}
	if _, ok := b.EffectiveBackend("missing"); ok {
		t.Error("EffectiveBackend answered for an unknown agent")
	}
}

func TestBackendKicksARunningDefinedAgent(t *testing.T) {
	b := newBackend(t)
	b.AddAgent("w", config.AgentConfig{Mode: "ISSUES_AND_PRS"})
	if err := b.SendKick("w", "x"); err == nil {
		t.Fatal("kick to a stopped agent accepted")
	}
	if err := b.Start(context.Background(), "w"); err != nil {
		t.Fatal(err)
	}
	if err := b.SendKick("w", "x"); err != nil {
		t.Fatal(err)
	}
}

func TestRegisteredBackendFailsClosed(t *testing.T) {
	RegisterWith(Endpoints{Control: "", Harness: "", Token: ""})
	_, err := cruxruntime.New(config.RuntimeConfig{Backend: BackendName})
	if err == nil {
		t.Fatal("unconfigured rossoctl backend built a runtime")
	}
}

func TestBackendScoresOnTheConformanceSuite(t *testing.T) {
	b := newBackend(t)
	defs := map[string]config.AgentConfig{
		"conf-advisory":    {Mode: "ADVISORY", Backend: "rossoctl", Model: "moca"},
		"conf-issues-only": {Mode: "ISSUES_ONLY", Backend: "rossoctl", Model: "moca"},
		"conf-writer":      {Mode: "ISSUES_AND_PRS", Backend: "rossoctl", Model: "moca"},
		"conf-merger":      {Mode: "ISSUES_PRS_MERGE", Backend: "rossoctl", Model: "moca"},
	}
	for name, cfg := range defs {
		b.AddAgent(name, cfg)
	}
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	var _ crux.Runtime = b
	rep := conformance.Run(context.Background(), conformance.Target{
		Backend: BackendName, Runtime: b,
		Fixtures: conformance.Fixtures{
			Advisory: "conf-advisory", IssuesOnly: "conf-issues-only", Writer: "conf-writer",
			Merger: "conf-merger", Backend: "rossoctl", Model: "moca", MergeRepo: "acme/repo",
		},
		Declarations: map[string]conformance.Declaration{
			"R1": {Status: conformance.StatusPass, Note: "every kick opens a fresh moca session",
				Refs: []conformance.Ref{{Path: "rossoctl/moca.go", Symbol: "func (m *mocaClient) newSession"}}},
		},
		VerifyRef: conformance.SourceRefVerifier(root),
	})
	var buf strings.Builder
	_ = rep.WriteMarkdown(&buf)
	t.Log("\n" + buf.String())
	for _, res := range rep.Results {
		claimed := false
		for _, id := range Requirements {
			claimed = claimed || id == res.Requirement.ID
		}
		if claimed && res.Status != conformance.StatusPass {
			t.Errorf("%s claimed but %s: %s", res.Requirement.ID, res.Status, res.Evidence)
		}
	}
}
