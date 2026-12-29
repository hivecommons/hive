package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// releasedClaimForge is an issue whose claim signals carry dates, and which
// records what the hive writes to it.
type releasedClaimForge struct {
	mu        sync.Mutex
	assignees []string
	labels    []string
	// timeline events as [event, subject, actor] with their time.
	timeline []releasedClaimEvent
	// comments as [login, association, body] with their time.
	comments []releasedClaimEvent
	// what the hive wrote.
	unassigned []string
	posted     []string
}

type releasedClaimEvent struct {
	fields [3]string
	at     time.Time
}

func (f *releasedClaimForge) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42":
			var as, ls []string
			for _, a := range f.assignees {
				as = append(as, fmt.Sprintf(`{"login":%q}`, a))
			}
			for _, l := range f.labels {
				ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
			}
			fmt.Fprintf(w, `{"number":42,"state":"open","assignees":[%s],"labels":[%s]}`, strings.Join(as, ","), strings.Join(ls, ","))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42/timeline":
			var evs []string
			for _, e := range f.timeline {
				switch e.fields[0] {
				case "assigned", "unassigned":
					evs = append(evs, fmt.Sprintf(`{"event":%q,"assignee":{"login":%q},"actor":{"login":%q},"created_at":%q}`, e.fields[0], e.fields[1], e.fields[2], stamp(e.at)))
				default:
					evs = append(evs, fmt.Sprintf(`{"event":%q,"label":{"name":%q},"actor":{"login":%q},"created_at":%q}`, e.fields[0], e.fields[1], e.fields[2], stamp(e.at)))
				}
			}
			fmt.Fprintf(w, `[%s]`, strings.Join(evs, ","))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/issues/42/comments":
			var cs []string
			for _, c := range f.comments {
				cs = append(cs, fmt.Sprintf(`{"user":{"login":%q},"author_association":%q,"body":%q,"created_at":%q}`, c.fields[0], c.fields[1], c.fields[2], stamp(c.at)))
			}
			fmt.Fprintf(w, `[%s]`, strings.Join(cs, ","))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/42/comments":
			var body struct {
				Body string `json:"body"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			f.posted = append(f.posted, body.Body)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"id":1,"html_url":"https://example.test/c/1"}`)
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/issues/42/assignees":
			var body struct {
				Assignees []string `json:"assignees"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			f.unassigned = append(f.unassigned, body.Assignees...)
			fmt.Fprint(w, `{"number":42,"state":"open"}`)
		case strings.HasPrefix(r.URL.Path, "/repos/o/r/collaborators/") && strings.HasSuffix(r.URL.Path, "/permission"):
			login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/o/r/collaborators/"), "/permission")
			fmt.Fprintf(w, `{"permission":"admin","role_name":"admin","user":{"login":%q}}`, login)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (f *releasedClaimForge) wrote() (unassigned, posted []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.unassigned...), append([]string(nil), f.posted...)
}

// A released claim stays released: the comment, the assignment or the label
// the claim was read from is still on the issue, and it must not claim the
// issue again. The same signal made after the release is a new claim, dated by
// the new signal.
func TestReleasedPersonClaim_OldSignalNoLongerClaimsAndANewerOneDoes(t *testing.T) {
	claimed := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	released := claimed.Add(time.Hour)
	again := released.Add(time.Hour)
	for name, tc := range map[string]struct {
		forge func(at time.Time) *releasedClaimForge
		via   string
	}{
		"/claim comment": {via: "/claim comment", forge: func(at time.Time) *releasedClaimForge {
			return &releasedClaimForge{comments: []releasedClaimEvent{{[3]string{"andy", "OWNER", "/claim"}, at}}}
		}},
		"self-assignment": {via: "assigned", forge: func(at time.Time) *releasedClaimForge {
			return &releasedClaimForge{assignees: []string{"andy"}, timeline: []releasedClaimEvent{{[3]string{"assigned", "andy", "andy"}, at}}}
		}},
		"hand-applied label": {via: "hive/claimed-by-human label", forge: func(at time.Time) *releasedClaimForge {
			return &releasedClaimForge{labels: []string{claimedByHumanLabel}, timeline: []releasedClaimEvent{{[3]string{"labeled", claimedByHumanLabel, "andy"}, at}}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			read := func(at time.Time, withdrawn bool) HumanClaim {
				t.Helper()
				c := issueTestClient(t, tc.forge(at).serve(t).URL)
				c.SetAppBotLogin("hive-app[bot]")
				if withdrawn {
					c.SetHumanClaimWithdrawn(func(repo string, number int, login string, signal time.Time) bool {
						return repo == "o/r" && number == 42 && strings.EqualFold(login, "andy") && released.After(signal)
					})
				}
				hc, err := c.IssueHumanClaim(context.Background(), "o/r", 42, "worker")
				if err != nil {
					t.Fatalf("IssueHumanClaim: %v", err)
				}
				return hc
			}
			if hc := read(claimed, false); !strings.Contains(hc.Reason, tc.via) || !hc.Forge {
				t.Fatalf("before the release the signal is a claim; got %+v", hc)
			}
			if hc := read(claimed, true); hc.Reason != "" {
				t.Fatalf("the signal the hive released claims the issue again: %+v", hc)
			}
			hc := read(again, true)
			if !strings.Contains(hc.Reason, tc.via) || !hc.At.Equal(again) {
				t.Fatalf("a signal made after the release must claim again, dated by it; got %+v, want at %v", hc, again)
			}
		})
	}
}

// A second `/claim` after the release claims again even though the first one
// is still on the issue, and the claim starts at the second comment.
func TestReleasedPersonClaim_NewClaimCommentAfterAnOldOne(t *testing.T) {
	first := time.Now().Add(-3 * time.Hour).Truncate(time.Second)
	released := first.Add(time.Hour)
	second := released.Add(time.Hour)
	forge := &releasedClaimForge{comments: []releasedClaimEvent{
		{[3]string{"andy", "OWNER", "/claim"}, first},
		{[3]string{"andy", "OWNER", "/claim\nback on it"}, second},
	}}
	c := issueTestClient(t, forge.serve(t).URL)
	c.SetHumanClaimWithdrawn(func(_ string, _ int, _ string, signal time.Time) bool { return released.After(signal) })
	hc, err := c.IssueHumanClaim(context.Background(), "o/r", 42, "worker")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(hc.Reason, "/claim comment") || !hc.At.Equal(second) {
		t.Fatalf("claim = %+v, want the /claim comment of %v", hc, second)
	}
}

// The forge half of a release: the claimant's own assignment comes off, an
// assignment somebody else made stays, the notice is posted only when asked
// for, in the owner's words and without a mention, and a verdict cached before
// the release is not answered again.
func TestWithdrawPersonClaim(t *testing.T) {
	claimed := time.Date(2026, 12, 28, 14, 5, 0, 0, time.UTC)
	const notice = "Released: the claim andy made at 2026-12-28 14:05 UTC showed no recent activity. Comment /claim to take it again."
	selfAssigned := func() *releasedClaimForge {
		return &releasedClaimForge{assignees: []string{"andy"}, timeline: []releasedClaimEvent{{[3]string{"assigned", "andy", "andy"}, claimed}}}
	}

	t.Run("self-assignment removed and one notice", func(t *testing.T) {
		forge := selfAssigned()
		c := issueTestClient(t, forge.serve(t).URL)
		if err := c.WithdrawPersonClaim(context.Background(), "o/r", 42, "andy", claimed, nil, true); err != nil {
			t.Fatal(err)
		}
		unassigned, posted := forge.wrote()
		if len(unassigned) != 1 || unassigned[0] != "andy" {
			t.Fatalf("unassigned = %v, want andy", unassigned)
		}
		if len(posted) != 1 || !strings.HasSuffix(posted[0], notice) || strings.Contains(posted[0], "@") || !strings.Contains(posted[0], personClaimReleasedMarker) {
			t.Fatalf("posted = %q", posted)
		}
	})

	t.Run("no notice when not asked for", func(t *testing.T) {
		forge := selfAssigned()
		c := issueTestClient(t, forge.serve(t).URL)
		if err := c.WithdrawPersonClaim(context.Background(), "o/r", 42, "andy", claimed, nil, false); err != nil {
			t.Fatal(err)
		}
		if unassigned, posted := forge.wrote(); len(unassigned) != 1 || len(posted) != 0 {
			t.Fatalf("unassigned = %v posted = %q", unassigned, posted)
		}
	})

	t.Run("an assignment a maintainer made stays", func(t *testing.T) {
		forge := &releasedClaimForge{assignees: []string{"andy"}, timeline: []releasedClaimEvent{{[3]string{"assigned", "andy", "maintainer"}, claimed}}}
		c := issueTestClient(t, forge.serve(t).URL)
		if err := c.WithdrawPersonClaim(context.Background(), "o/r", 42, "andy", claimed, nil, true); err != nil {
			t.Fatal(err)
		}
		if unassigned, posted := forge.wrote(); len(unassigned) != 0 || len(posted) != 1 {
			t.Fatalf("unassigned = %v posted = %q", unassigned, posted)
		}
	})

	t.Run("a cached verdict is dropped", func(t *testing.T) {
		forge := &releasedClaimForge{comments: []releasedClaimEvent{{[3]string{"andy", "OWNER", "/claim"}, claimed}}}
		c := issueTestClient(t, forge.serve(t).URL)
		if hc, err := c.IssueHumanClaim(context.Background(), "o/r", 42, "worker"); err != nil || hc.Reason == "" {
			t.Fatalf("before the release: %+v, %v", hc, err)
		}
		c.SetHumanClaimWithdrawn(func(string, int, string, time.Time) bool { return true })
		if err := c.WithdrawPersonClaim(context.Background(), "o/r", 42, "andy", claimed, nil, false); err != nil {
			t.Fatal(err)
		}
		if hc, err := c.IssueHumanClaim(context.Background(), "o/r", 42, "worker"); err != nil || hc.Reason != "" {
			t.Fatalf("after the release the cached claim still answers: %+v, %v", hc, err)
		}
	})

	// A release that ends a claim on a resting draft names the draft as the
	// starting point and says the next worker opens a pull request of their
	// own (hivecommons/hive#28005).
	t.Run("a draft release names the draft", func(t *testing.T) {
		forge := selfAssigned()
		c := issueTestClient(t, forge.serve(t).URL)
		moved := time.Date(2026, 12, 28, 12, 58, 0, 0, time.UTC)
		draft := &PersonClaimDraft{Repo: "o/r", Number: 9, LastMoved: moved}
		if err := c.WithdrawPersonClaim(context.Background(), "o/r", 42, "andy", claimed, draft, true); err != nil {
			t.Fatal(err)
		}
		_, posted := forge.wrote()
		if len(posted) != 1 {
			t.Fatalf("posted = %q", posted)
		}
		for _, want := range []string{
			"their draft pull request o/r#9 has not moved since 2026-12-28 12:58 UTC",
			"That draft is where the work stands: read it before starting.",
			"Nobody pushes to it — the next worker opens a pull request of their own.",
			"Comment /claim to take it again.",
		} {
			if !strings.Contains(posted[0], want) {
				t.Errorf("notice missing %q: %q", want, posted[0])
			}
		}
		if strings.Contains(posted[0], "@andy") || !strings.Contains(posted[0], personClaimReleasedMarker) {
			t.Fatalf("posted = %q", posted)
		}
	})
}

// The issues a claimed issue says it waits on are read off its blocked-on
// markers: the issue form only, once each.
func TestBlockerIssuesIn(t *testing.T) {
	text := "<!-- hive:blocked-on issue=acme/app#23 -->\nwaits for the desktop test\n" +
		BlockedOnMarker("acme/app", 40) + "\n<!-- hive:blocked-on issue=acme/other#7 --> <!-- hive:blocked-on issue=acme/app#23 -->"
	got := BlockerIssuesIn(text)
	if len(got) != 2 || got[0] != (BlockerIssue{Repo: "acme/app", Number: 23}) || got[1] != (BlockerIssue{Repo: "acme/other", Number: 7}) {
		t.Fatalf("blockers = %+v, want acme/app#23 and acme/other#7", got)
	}
	if got := BlockerIssuesIn("no marker here, only #23"); len(got) != 0 {
		t.Fatalf("blockers of plain text = %+v", got)
	}
}
