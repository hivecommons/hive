package crux

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestValidateUserSessionPublishBlockedBy(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		got, err := ValidateUserSessionPublishBlockedBy(nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})

	t.Run("valid DAG deduplicates in order", func(t *testing.T) {
		// Child 0 depends on 1 (forward reference, so outer loop skips already-visited 1);
		// child 2 depends on 0 and 1 (diamond DAG hitting state==2) with duplicates.
		got, err := ValidateUserSessionPublishBlockedBy(nil, [][]int{
			{1},
			nil,
			{1, 0, 1, 0},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := [][]int{
			{1},
			nil,
			{1, 0},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	tooMany := make([]int, UserSessionPublishMaxBlockedBy+1)
	cases := []struct {
		name     string
		rfc      []int
		children [][]int
		wantErr  string
	}{
		{
			name:     "rfc blocked_by rejected",
			rfc:      []int{0},
			children: [][]int{nil},
			wantErr:  "rfc cannot have blocked_by",
		},
		{
			name:     "exceeds max blocked_by",
			children: [][]int{tooMany},
			wantErr:  "too many entries",
		},
		{
			name:     "negative index",
			children: [][]int{{-1}},
			wantErr:  "out of range",
		},
		{
			name:     "index >= len(children)",
			children: [][]int{{1}},
			wantErr:  "out of range",
		},
		{
			name:     "self reference",
			children: [][]int{{0}},
			wantErr:  "cannot reference itself",
		},
		{
			name:     "direct two-node cycle",
			children: [][]int{{1}, {0}},
			wantErr:  "cycle",
		},
		{
			name:     "indirect cycle propagated through recursive visit",
			children: [][]int{{1}, {2}, {1}},
			wantErr:  "cycle",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateUserSessionPublishBlockedBy(tc.rfc, tc.children)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestNormaliseUserSessionPublishLabels(t *testing.T) {
	got, err := NormaliseUserSessionPublishLabels([]string{" v6 ", "kind/feature", "V6", "release line"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if want := []string{"v6", "kind/feature", "release line"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v (trimmed, case-insensitive repeats dropped, order kept)", got, want)
	}
	if got, err := NormaliseUserSessionPublishLabels(nil); err != nil || got != nil {
		t.Fatalf("no labels = %v, %v; want nil, nil", got, err)
	}
	tooMany := make([]string, UserSessionPublishMaxLabels+1)
	for i := range tooMany {
		tooMany[i] = "l" + strings.Repeat("x", i)
	}
	for name, labels := range map[string][]string{
		"empty":     {"v6", "  "},
		"newline":   {"v6\nlgtm"},
		"tab":       {"v\t6"},
		"too long":  {strings.Repeat("x", UserSessionPublishMaxLabelRunes+1)},
		"bad utf-8": {"v\xff6"},
		"too many":  tooMany,
	} {
		if got, err := NormaliseUserSessionPublishLabels(labels); err == nil {
			t.Errorf("%s labels accepted as %v", name, got)
		}
	}
	if _, err := NormaliseUserSessionPublishLabels([]string{strings.Repeat("é", UserSessionPublishMaxLabelRunes)}); err != nil {
		t.Errorf("a %d-rune label refused: %v", UserSessionPublishMaxLabelRunes, err)
	}
}

func TestValidateUserSessionPublishPlanAcceptsDAG(t *testing.T) {
	plan := []UserSessionPublishPlanTask{
		{ID: "t1", Title: "Setup", Body: "Initial setup.", Acceptance: []string{"builds cleanly"}},
		{ID: "t2", Title: "Left branch", Body: "Left.", DependsOn: []string{"t1"}},
		{ID: "t3", Title: "Right branch", Body: "Right.", DependsOn: []string{"t1"}},
		{ID: "t4", Title: "Join", Body: "Combine.", DependsOn: []string{"t2", "t3"}, Acceptance: []string{"all green", "docs updated"}},
	}
	if err := ValidateUserSessionPublishPlan(plan); err != nil {
		t.Fatalf("ValidateUserSessionPublishPlan(valid diamond) = %v", err)
	}
}

// Task ids a spek:publish marker can carry exactly are accepted
// (hivecommons/hive#23701).
func TestValidateUserSessionPublishPlanAcceptsMarkerSafeIDs(t *testing.T) {
	plan := []UserSessionPublishPlanTask{
		{ID: "docs-linux", Title: "Docs", Body: "A"},
		{ID: "0f8fad5b-d9cb-469f-a165-70867728950e", Title: "Uuid", Body: "B", DependsOn: []string{"docs-linux"}},
		{ID: "step_2.a", Title: "Dotted", Body: "C"},
		{ID: "x=y", Title: "Equals", Body: "D"},
	}
	if err := ValidateUserSessionPublishPlan(plan); err != nil {
		t.Fatalf("ValidateUserSessionPublishPlan(marker-safe ids) = %v", err)
	}
}

func TestValidateUserSessionPublishPlanRejectsInvalid(t *testing.T) {
	tooMany := make([]UserSessionPublishPlanTask, UserSessionPublishMaxChildren+1)
	for i := range tooMany {
		tooMany[i] = UserSessionPublishPlanTask{ID: fmt.Sprintf("t%d", i), Title: fmt.Sprintf("Task %d", i), Body: "Body"}
	}
	cases := map[string][]UserSessionPublishPlanTask{
		"too many tasks": tooMany,
		"missing id":     {{Title: "Task 1", Body: "Body"}},
		"whitespace id":  {{ID: "t 1", Title: "Task 1", Body: "Body"}},
		"double hyphen id": {
			{ID: "setup", Title: "Setup", Body: "A"},
			{ID: "docs--linux", Title: "Docs", Body: "B", DependsOn: []string{"setup"}},
		},
		"non-ASCII id":     {{ID: "café", Title: "Task 1", Body: "Body"}},
		"angle bracket id": {{ID: "a>b", Title: "Task 1", Body: "Body"}},
		"bang id":          {{ID: "a!b", Title: "Task 1", Body: "Body"}},
		"quote id":         {{ID: `a"b`, Title: "Task 1", Body: "Body"}},
		"backtick id":      {{ID: "a`b", Title: "Task 1", Body: "Body"}},
		"duplicate id": {
			{ID: "t1", Title: "Task 1", Body: "A"},
			{ID: "t1", Title: "Task 2", Body: "B"},
		},
		"missing title": {{ID: "t1", Title: "   ", Body: "A"}},
		"title too long": {
			{ID: "t1", Title: strings.Repeat("a", UserSessionPublishMaxTitleRunes+1), Body: "A"},
		},
		"body too large": {
			{ID: "t1", Title: "Task 1", Body: strings.Repeat("b", UserSessionPublishMaxBodyBytes+1)},
		},
		"dangling dependency": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"missing"}},
		},
		"self cycle": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"t1"}},
		},
		"two-node cycle": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"t2"}},
			{ID: "t2", Title: "Task 2", Body: "B", DependsOn: []string{"t1"}},
		},
		"three-node cycle": {
			{ID: "t1", Title: "Task 1", Body: "A", DependsOn: []string{"t3"}},
			{ID: "t2", Title: "Task 2", Body: "B", DependsOn: []string{"t1"}},
			{ID: "t3", Title: "Task 3", Body: "C", DependsOn: []string{"t2"}},
		},
	}
	for name, plan := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateUserSessionPublishPlan(plan); err == nil {
				t.Errorf("ValidateUserSessionPublishPlan(%s) = nil, want error", name)
			}
		})
	}
}

func TestNormaliseUserSessionPublishKind(t *testing.T) {
	for in, want := range map[string]string{"": UserSessionPublishKindRFC, "rfc": UserSessionPublishKindRFC, " RFC ": UserSessionPublishKindRFC, "feature": UserSessionPublishKindFeature, "FEATURE": UserSessionPublishKindFeature} {
		got, err := NormaliseUserSessionPublishKind(in)
		if err != nil || got != want {
			t.Errorf("NormaliseUserSessionPublishKind(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"proposal", "epic", "design"} {
		if _, err := NormaliseUserSessionPublishKind(bad); err == nil {
			t.Errorf("NormaliseUserSessionPublishKind(%q) accepted", bad)
		}
	}
}
