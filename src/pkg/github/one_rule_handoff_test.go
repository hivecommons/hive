package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
)

// handedOff serves one open pull request, acme/widget#1, and keeps its labels.
type handedOff struct {
	labels    []string
	appliedBy string // who applied the hand-off record; default the hive
	appliedAt time.Time
	refuseAdd bool
	removed   []string
}

func (h *handedOff) client(t *testing.T) (*Client, *int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const item = "/repos/acme/widget/issues/1"
		rows := func() []map[string]any {
			out := []map[string]any{}
			for _, name := range h.labels {
				out = append(out, map[string]any{"name": name})
			}
			return out
		}
		var out any = []any{}
		switch {
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, item+"/labels/"):
			name := strings.TrimPrefix(r.URL.Path, item+"/labels/")
			h.removed = append(h.removed, name)
			h.labels = slices.DeleteFunc(h.labels, func(l string) bool { return l == name })
		case r.Method == http.MethodPost && r.URL.Path == item+"/labels":
			if h.refuseAdd {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			var add []string
			_ = json.NewDecoder(r.Body).Decode(&add)
			h.labels = append(h.labels, add...)
			out = rows()
		case r.URL.Path == item+"/labels":
			out = rows()
		case r.URL.Path == "/repos/acme/widget/issues":
			out = []any{map[string]any{"number": 1, "labels": rows(), "pull_request": map[string]any{"url": "x"}}}
		case r.URL.Path == item+"/timeline":
			by := h.appliedBy
			if by == "" {
				by = stuckBot
			}
			out = []any{map[string]any{
				"event": "labeled", "created_at": h.appliedAt,
				"label": map[string]any{"name": askpolicy.LabelAdjudicating},
				"actor": map[string]any{"login": by},
			}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, prTestLogger())
	c.SetAppBotLogin(stuckBot)
	told := new(int)
	c.SetOneRule(OneRuleHooks{
		Mode:        func() string { return config.OneRuleModeEnforce },
		Stuck:       func(string, int, askpolicy.Stuck) { *told++ },
		Adjudicates: func(string) bool { return true },
	})
	return c, told
}

func TestSweepAdjudicationHandOffs(t *testing.T) {
	record, park := askpolicy.LabelAdjudicating, askpolicy.LabelNeedsHuman
	for _, tc := range []struct {
		name        string
		pr          handedOff
		fresh       bool
		wantStuck   bool
		wantRemoved bool
		wantErr     bool
	}{
		{name: "the ruling lifted the park", pr: handedOff{labels: []string{record}}, wantRemoved: true},
		{name: "the park is not written yet", pr: handedOff{labels: []string{record}}, fresh: true},
		{name: "no ruling yet", pr: handedOff{labels: []string{record, park}}, fresh: true},
		{name: "the ruling left it", pr: handedOff{labels: []string{record, park, escalation.ReviewerPassedLabel}}, fresh: true, wantStuck: true, wantRemoved: true},
		{name: "no ruling in time", pr: handedOff{labels: []string{record, park}}, wantStuck: true, wantRemoved: true},
		{name: "a person's record", pr: handedOff{labels: []string{record, park}, appliedBy: "alice"}},
		{name: "the stuck record is refused", pr: handedOff{labels: []string{record, park}, refuseAdd: true}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := tc.pr
			pr.appliedAt = stuckAt
			if tc.fresh {
				pr.appliedAt = time.Now()
			}
			c, told := pr.client(t)
			stuck, err := c.SweepAdjudicationHandOffs(context.Background())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error: %v", err, tc.wantErr)
			}
			if got := slices.Equal(stuck, []string{"acme/widget#1"}); got != tc.wantStuck {
				t.Fatalf("stuck = %v, want %v", stuck, tc.wantStuck)
			}
			if tc.wantStuck && (*told != 1 || !slices.Contains(pr.labels, askpolicy.LabelStuck)) {
				t.Fatalf("told %d times, labels %v, want one notice and the stuck record", *told, pr.labels)
			}
			if got := slices.Contains(pr.removed, record); got != tc.wantRemoved {
				t.Fatalf("removed %v, want the hand-off record lifted: %v", pr.removed, tc.wantRemoved)
			}
		})
	}
}

func TestHandOffToTheAdjudicatorIsNotYetStuck(t *testing.T) {
	pr := &handedOff{}
	c, told := pr.client(t)
	intent := ParkIntent{Producer: "test-escalate", Facts: askpolicy.Facts{Kind: askpolicy.KindPR, Author: askpolicy.TrustHive, CI: askpolicy.CIRed}, Tried: askpolicy.StepsSpent()}
	if _, o, ok := c.ParkForPerson(context.Background(), "acme/widget", 1, intent); !ok {
		t.Fatalf("the hand-off was refused: %+v", o)
	}
	if !slices.Equal(pr.labels, []string{askpolicy.LabelAdjudicating}) || *told != 0 {
		t.Fatalf("labels %v, told %d times, want only the hand-off record and no notice", pr.labels, *told)
	}
}
