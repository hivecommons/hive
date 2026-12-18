package config

import (
	"reflect"
	"testing"
)

func TestContributeModelNoticeEnforcement(t *testing.T) {
	cases := []struct {
		name         string
		hub          HubConfig
		wantEnforced bool
		wantModels   []string
		wantPatterns bool
	}{
		{"nothing set", HubConfig{}, false, nil, false},
		{"rejection off", HubConfig{ContributeAllowModels: []string{"a*"}}, false, nil, false},
		{"empty allowlist", HubConfig{ContributeRejectUnknownModels: true, ContributeAcceptedModelNames: []string{"A"}}, false, nil, false},
		{"patterns", HubConfig{ContributeAllowModels: []string{"a*"}, ContributeRejectUnknownModels: true}, true, []string{"a*"}, true},
		{"mixed patterns", HubConfig{ContributeAllowModels: []string{" /a(b|c)/ ", "anthropic/claude-opus-5*"}, ContributeRejectUnknownModels: true}, true, []string{"ab", "ac", "anthropic/claude-opus-5*"}, true},
		{"names", HubConfig{ContributeAllowModels: []string{"a*"}, ContributeRejectUnknownModels: true, ContributeAcceptedModelNames: []string{" A  1 ", "a 1", ""}}, true, []string{"A 1"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			n := c.hub.ContributeModelNotice("owner/repo")
			if n.ModelsEnforced != c.wantEnforced || !reflect.DeepEqual(n.Models, c.wantModels) || n.ModelsArePatterns != c.wantPatterns {
				t.Errorf("notice = %+v, want enforced=%v models=%v patterns=%v", n, c.wantEnforced, c.wantModels, c.wantPatterns)
			}
		})
	}
}

func TestContributeModelNoticeFloorShownAlone(t *testing.T) {
	n := HubConfig{ContributeMinReasoningEffort: "low"}.ContributeModelNotice("")
	if n.Empty() || n.ModelsEnforced || n.MinReasoningEffort != "low" {
		t.Errorf("floor-only notice = %+v", n)
	}
	if !(HubConfig{}).ContributeModelNotice("").Empty() {
		t.Error("no allowlist and no floor should be an empty notice")
	}
}

func TestContributeModelNoticeRequestURL(t *testing.T) {
	got := HubConfig{}.ContributeModelNotice("hivecommons/hive").RequestURL
	if want := "https://github.com/hivecommons/hive/issues/new?title=Contributor+model+request%3A+"; got != want {
		t.Errorf("default request URL = %q, want %q", got, want)
	}
	if got := (HubConfig{}).ContributeModelNotice("not-a-repo").RequestURL; got != "" {
		t.Errorf("non owner/name primary repo should give no default link, got %q", got)
	}
	custom := HubConfig{ContributeModelRequestURL: "https://example.com/ask"}.ContributeModelNotice("hivecommons/hive").RequestURL
	if custom != "https://example.com/ask" {
		t.Errorf("configured request URL not used, got %q", custom)
	}
}

func TestNormalizeContributeModelRequestURL(t *testing.T) {
	for _, bad := range []string{"javascript:alert(1)", "/relative", "ftp://x.example/"} {
		if _, err := NormalizeContributeModelRequestURL(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	if u, err := NormalizeContributeModelRequestURL("  "); err != nil || u != "" {
		t.Errorf("blank should normalise to empty, got %q, %v", u, err)
	}
}

func TestContributeAcceptedModelNamesDrift(t *testing.T) {
	h := HubConfig{
		ContributeAllowModels:        []string{"/claude-(opus|sonnet)-5/", "gemini-4*"},
		ContributeAcceptedModelNames: []string{"Claude Opus 5", "Claude Sonnet 5", "Muse Ember"},
	}
	names, patterns := h.ContributeAcceptedModelNamesDrift()
	if !reflect.DeepEqual(names, []string{"Muse Ember"}) {
		t.Errorf("unmatched names = %v, want [Muse Ember]", names)
	}
	if !reflect.DeepEqual(patterns, []string{"gemini-4*"}) {
		t.Errorf("uncovered patterns = %v, want [gemini-4*]", patterns)
	}
	if n, p := (HubConfig{ContributeAllowModels: []string{"a*"}}).ContributeAcceptedModelNamesDrift(); n != nil || p != nil {
		t.Errorf("no display names should report no drift, got %v %v", n, p)
	}
}
