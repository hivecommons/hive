package config

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalizeModelExceptionRules(t *testing.T) {
	patterns := []string{" ", " gpt-* ", " /^claude-[0-9]+$/ ", "/(gpt|claude)/", "/([0-9])+/", "/x{2,4}/"}
	models, effort, err := NormalizeModelExceptionRules(patterns, " HIGH ")
	wantModels := []string{"gpt-*", "/^claude-[0-9]+$/", "/(gpt|claude)/", "/([0-9])+/", "/x{2,4}/"}
	if err != nil || effort != "high" || !slices.Equal(models, wantModels) {
		t.Fatalf("normalized rules = %q, %q, %v; want %q, high, nil", models, effort, err, wantModels)
	}

	t.Run("effort only", func(t *testing.T) {
		models, effort, err := NormalizeModelExceptionRules([]string{" "}, " NONE ")
		if err != nil || len(models) != 0 || effort != ModelExceptionNoFloor {
			t.Fatalf("normalized rules = %q, %q, %v; want only the no-floor override", models, effort, err)
		}
	})

	for _, tc := range []struct {
		name    string
		pattern string
		effort  string
		wantErr string
	}{
		{name: "empty grant", wantErr: "needs at least one model pattern or an effort floor"},
		{name: "unknown effort", pattern: "gpt-*", effort: "extreme", wantErr: "invalid contribute_min_reasoning_effort"},
		{name: "unrestricted glob", pattern: "**", wantErr: "must name a model"},
		{name: "lone slash", pattern: "/", wantErr: "must be enclosed in two slashes"},
		{name: "invalid regex", pattern: "/[/", wantErr: "invalid model regex"},
		{name: "unrestricted regex", pattern: "/^.*$/", wantErr: "must name a model"},
		{name: "unrestricted alternative", pattern: "/(gpt|.*)/", wantErr: "must name a model"},
		{name: "optional repeat", pattern: "/x{0,4}/", wantErr: "must name a model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := NormalizeModelExceptionRules([]string{tc.pattern}, tc.effort)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("validation error = %v; want %q", err, tc.wantErr)
			}
		})
	}
}

func TestNormalizeModelExceptionNote(t *testing.T) {
	if got := NormalizeModelExceptionNote(" \t Test admission \n"); got != "Test admission" {
		t.Errorf("normalized note = %q; want Test admission", got)
	}
	want := strings.Repeat("x", 500)
	if got := NormalizeModelExceptionNote(" " + want + "overflow "); got != want {
		t.Errorf("normalized long note = %q; want the first 500 bytes", got)
	}
}

func TestMatchesModel(t *testing.T) {
	for _, tc := range []struct {
		name    string
		model   string
		pattern string
		want    bool
	}{
		{name: "full name", model: "router/openai/gpt-5", pattern: "/^router/openai/gpt-5$/", want: true},
		{name: "bare name", model: "router/openai/gpt-5", pattern: "/^gpt-5$/", want: true},
		{name: "provider mismatch", model: "router/openai/gpt-5", pattern: "/^anthropic/gpt-5$/"},
		{name: "unqualified mismatch", model: "gpt-5", pattern: "/^claude-/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchesModel(tc.model, []string{tc.pattern}); got != tc.want {
				t.Errorf("MatchesModel(%q, [%q]) = %t; want %t", tc.model, tc.pattern, got, tc.want)
			}
		})
	}
}
