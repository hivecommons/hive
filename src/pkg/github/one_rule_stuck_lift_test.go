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
)

const stuckBot = "hive[bot]"

var stuckAt = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// stuckServer serves one open stuck item, number 1 of acme/widget.
type stuckServer struct {
	labels     []string
	parkedBy   map[string]string // label -> who applied it; default the hive
	comments   []map[string]any
	isPR       bool
	head       string
	headAuthor string
	headDate   time.Time
	removed    []string
	added      int
}

func (s *stuckServer) client(t *testing.T) (*Client, *[]AuditRecord) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const item = "/repos/acme/widget/issues/1"
		labels := []map[string]any{}
		for _, name := range s.labels {
			labels = append(labels, map[string]any{"name": name})
		}
		var out any = []any{}
		switch {
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, item+"/labels/"):
			s.removed = append(s.removed, strings.TrimPrefix(r.URL.Path, item+"/labels/"))
		case r.Method == http.MethodPost && r.URL.Path == item+"/labels":
			s.added++
		case r.URL.Path == item+"/labels":
			out = labels
		case r.URL.Path == "/repos/acme/widget/issues":
			row := map[string]any{"number": 1, "labels": labels}
			if s.isPR {
				row["pull_request"] = map[string]any{"url": "x"}
			}
			out = []any{row}
		case r.URL.Path == item+"/timeline":
			events := []any{}
			for _, name := range s.labels {
				by := s.parkedBy[name]
				if by == "" {
					by = stuckBot
				}
				events = append(events, map[string]any{
					"event": "labeled", "created_at": stuckAt,
					"label": map[string]any{"name": name},
					"actor": map[string]any{"login": by},
				})
			}
			out = events
		case r.URL.Path == item+"/comments":
			out = s.comments
		case r.URL.Path == "/repos/acme/widget/pulls/1":
			out = map[string]any{"number": 1, "head": map[string]any{"sha": s.head}}
		case r.URL.Path == "/repos/acme/widget/commits/"+s.head:
			out = map[string]any{
				"sha":    s.head,
				"author": map[string]any{"login": s.headAuthor},
				"commit": map[string]any{"committer": map[string]any{"date": s.headDate}},
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "acme", []string{"widget"}, prTestLogger())
	c.SetAppBotLogin(stuckBot)
	audit := &[]AuditRecord{}
	c.SetOneRule(OneRuleHooks{
		Mode:  func() string { return config.OneRuleModeEnforce },
		Audit: func(rec AuditRecord) { *audit = append(*audit, rec) },
	})
	return c, audit
}

func stuckComment(by, body string, after time.Duration) map[string]any {
	return map[string]any{"body": body, "created_at": stuckAt.Add(after), "user": map[string]any{"login": by}}
}

func TestSweepStuckLiftsOnAPersonsComment(t *testing.T) {
	parked := []string{askpolicy.LabelStuck, askpolicy.LabelNeedsHuman}
	reply := stuckComment("alice", "The secret is set now.", time.Hour)
	for _, tc := range []struct {
		name     string
		parkedBy map[string]string
		comments []map[string]any
		want     bool
	}{
		{name: "a reply", comments: []map[string]any{reply}, want: true},
		{name: "nothing new"},
		{name: "a comment from before", comments: []map[string]any{stuckComment("alice", "Any news?", -time.Hour)}},
		{name: "the hive's own comment", comments: []map[string]any{stuckComment(stuckBot, "Still stuck.", time.Hour)}},
		{name: "a relayed agent comment", comments: []map[string]any{stuckComment("bob", "Tried it.\n\n-- hive: backend=x model=y", time.Hour)}},
		{name: "a person's command", comments: []map[string]any{reply, stuckComment("alice", "/hive hold", 2*time.Hour)}},
		{name: "a person's park", parkedBy: map[string]string{askpolicy.LabelNeedsHuman: "alice"}, comments: []map[string]any{reply}},
		{name: "a person's stuck label", parkedBy: map[string]string{askpolicy.LabelStuck: "alice"}, comments: []map[string]any{reply}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stuckServer{labels: parked, parkedBy: tc.parkedBy, comments: tc.comments}
			c, audit := s.client(t)
			lifted, err := c.SweepStuckLifts(context.Background(), t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want {
				if len(lifted) != 0 || len(s.removed) != 0 {
					t.Fatalf("lifted %v, removed %v, want the item left alone", lifted, s.removed)
				}
				return
			}
			if !slices.Equal(lifted, []string{"acme/widget#1"}) || !slices.Equal(s.removed, []string{askpolicy.LabelNeedsHuman, askpolicy.LabelStuck}) {
				t.Fatalf("lifted %v, removed %v, want the park and the stuck record off", lifted, s.removed)
			}
			if len(*audit) != 1 || (*audit)[0].Action != AuditStuckLifted || !strings.Contains((*audit)[0].Detail, "alice") {
				t.Fatalf("audit = %+v", *audit)
			}
		})
	}
}

func TestSweepStuckLiftsOnAPush(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		author string
		date   time.Time
		want   bool
	}{
		{name: "a person's push", author: "alice", date: stuckAt.Add(time.Hour), want: true},
		{name: "the hive's push", author: stuckBot, date: stuckAt.Add(time.Hour)},
		{name: "the head from before", author: "alice", date: stuckAt.Add(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stuckServer{labels: []string{askpolicy.LabelStuck}, isPR: true, head: "aaaa111", headAuthor: tc.author, headDate: tc.date}
			c, _ := s.client(t)
			lifted, err := c.SweepStuckLifts(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if got := len(lifted) == 1; got != tc.want {
				t.Fatalf("lifted = %v, want lifted %v", lifted, tc.want)
			}
		})
	}

	// A pushed commit older than the stuck record still counts once the sweep
	// has seen the head it replaced.
	s := &stuckServer{labels: []string{askpolicy.LabelStuck}, isPR: true, head: "aaaa111", headAuthor: "alice", headDate: stuckAt.Add(-time.Hour)}
	c, _ := s.client(t)
	dir := t.TempDir()
	if lifted, err := c.SweepStuckLifts(ctx, dir); err != nil || len(lifted) != 0 {
		t.Fatalf("first pass: lifted %v, err %v", lifted, err)
	}
	s.head = "bbbb222"
	if lifted, err := c.SweepStuckLifts(ctx, dir); err != nil || len(lifted) != 1 {
		t.Fatalf("after the push: lifted %v, err %v", lifted, err)
	}
}

// The label is the record of what was announced: a restart does not tell the
// owner again.
func TestMarkStuckDoesNotAnnounceAnItemAlreadyStuck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		labels []string
		want   int
	}{
		{name: "newly stuck", want: 1},
		{name: "already wears the label", labels: []string{askpolicy.LabelStuck}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &stuckServer{labels: tc.labels}
			c, _ := s.client(t)
			told := 0
			c.SetOneRule(OneRuleHooks{
				Mode:  func() string { return config.OneRuleModeEnforce },
				Stuck: func(string, int, askpolicy.Stuck) { told++ },
			})
			c.markStuck(context.Background(), "widget", 1, "test", askpolicy.Outcome{Stuck: &askpolicy.Stuck{Obstacle: "CI is red"}})
			if told != tc.want || s.added != tc.want {
				t.Fatalf("told %d, labelled %d, want %d", told, s.added, tc.want)
			}
		})
	}
}
