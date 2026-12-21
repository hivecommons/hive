package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/forge"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
)

const forgeVerdictHead = "0123456789abcdef0123456789abcdef01234567"

type verdictHarness struct {
	*relayHarness
	api       *fakeReadAPI
	reportDir string
	wakes     []string
}

// newVerdictHarness is a forge-only relay whose review queue serves
// record_verdict (hivecommons/hive#20292): "reviewer" is the hive's reviewer
// lane, "worker" is an authorized lane that is not, and the PR is read from
// a fake Forgejo.
func newVerdictHarness(t *testing.T) *verdictHarness {
	t.Helper()
	h := &verdictHarness{relayHarness: newRelayHarness(t), api: &fakeReadAPI{
		pull: forge.PullView{Number: 7, Title: "fix: x", Body: "Fixes #1", State: "open", Author: "someone",
			Labels: []string{"lgtm"}, HeadRef: "fix-1", HeadSHA: forgeVerdictHead, Base: "main"},
	}}
	h.reportDir = redirectReviewPaths(t)
	prevLegacy := review.LegacyReviewDispatchStatePath
	review.LegacyReviewDispatchStatePath = filepath.Join(t.TempDir(), review.ReviewDispatchStateFile)
	t.Cleanup(func() { review.LegacyReviewDispatchStatePath = prevLegacy })
	prevAPI := forgeReadAPIForRepo
	t.Cleanup(func() { forgeReadAPIForRepo = prevAPI })
	forgeReadAPIForRepo = func(*config.Config, string) (forge.ReadAPI, error) { return h.api, nil }

	h.cfg.Review.ReviewerAgents = []string{"reviewer"}
	uid := os.Getuid()
	h.relay.withReviewRelay(func(agent string, fileUID int) error {
		if (agent != "reviewer" && agent != "worker") || fileUID != uid {
			return errors.New("not this agent's request")
		}
		return nil
	}, func(repo string, number int) { h.wakes = append(h.wakes, repo) })
	return h
}

func forgeVerdictReport(t *testing.T, repo string, number int, head string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"lane": "review-swarm", "kind": "review", "summary": "judged",
		"findings": []any{}, "prs_opened": []any{}, "beads_filed": []any{},
		"perspective": "correctness", "verdict": "approve",
		"repo": repo, "number": number, "head_sha": head,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func (h *verdictHarness) verdictRequest(t *testing.T, agent string) github.ReviewRequest {
	return github.ReviewRequest{Repo: "acme/widgets", Number: 7, Event: github.ReviewEventRecordVerdict, Agent: agent,
		Report: forgeVerdictReport(t, "acme/widgets", 7, forgeVerdictHead)}
}

func (h *verdictHarness) reports(t *testing.T) []review.PerspectiveReport {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(h.reportDir, review.ReviewReportFilePrefix+"*"))
	var out []review.PerspectiveReport
	for _, m := range matches {
		raw, err := os.ReadFile(m)
		if err != nil {
			t.Fatal(err)
		}
		var r review.PerspectiveReport
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("%s: %v", m, err)
		}
		out = append(out, r)
	}
	return out
}

// A reviewer's record_verdict on a forge-only hive writes the verdict report
// review.Collect reads, stamped with the body digest of the PR the forge
// returns, and answers OK.
func TestForgeRelayRecordsVerdict(t *testing.T) {
	h := newVerdictHarness(t)
	var actions []github.AgentAction
	h.relay.verdicts.SetAgentActionHook(func(a github.AgentAction) { actions = append(actions, a) })
	path := writeRelayRequest(t, h.relay.reviewDir, "v.json", h.verdictRequest(t, "reviewer"))
	h.relay.scanOnce(context.Background())

	var rr github.ReviewResponse
	readRelayResult(t, path, &rr)
	if !rr.OK || rr.Number != 7 || rr.State != github.ReviewEventRecordVerdict || rr.Error != "" {
		t.Fatalf("resp = %+v, want OK record_verdict", rr)
	}
	assertExists(t, path, false)
	got := h.reports(t)
	if len(got) != 1 {
		t.Fatalf("recorded %d reports, want 1", len(got))
	}
	if got[0].HeadSHA != forgeVerdictHead || got[0].Verdict != review.VerdictApprove {
		t.Errorf("report = %+v", got[0])
	}
	if want := review.PullRequestBodyDigest("fix: x", "Fixes #1"); got[0].BodyDigest != want {
		t.Errorf("BodyDigest = %q, want %q (read from the forge)", got[0].BodyDigest, want)
	}
	if len(h.writer.comments)+len(h.writer.specs)+len(h.writer.labels) != 0 {
		t.Errorf("record_verdict wrote to the forge: %+v", h.writer)
	}
	if len(actions) != 1 || actions[0].Agent != "reviewer" || actions[0].Kind != github.AgentActionReview {
		t.Fatalf("review actions = %+v", actions)
	}
}

// The advisory rule holds on the forge relay: a lane that is not a reviewer,
// and the PR's own author, record nothing.
func TestForgeRelayVerdictAdvisoryRuleRefuses(t *testing.T) {
	t.Run("non-reviewer", func(t *testing.T) {
		h := newVerdictHarness(t)
		path := writeRelayRequest(t, h.relay.reviewDir, "v.json", h.verdictRequest(t, "worker"))
		h.relay.scanOnce(context.Background())
		assertExists(t, path, false)
		if got := h.reports(t); len(got) != 0 {
			t.Fatalf("non-reviewer verdict was recorded: %+v", got)
		}
	})
	t.Run("author", func(t *testing.T) {
		h := newVerdictHarness(t)
		row := review.PendingReview{Repo: "acme/widgets", Number: 7, HeadSHA: forgeVerdictHead, Perspective: review.PerspectiveCorrectness,
			Agent: "reviewer", AuthorAgent: "reviewer", Dispatched: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
		if err := review.WriteDispatchState("", review.DispatchState{Pending: []review.PendingReview{row}}); err != nil {
			t.Fatal(err)
		}
		path := writeRelayRequest(t, h.relay.reviewDir, "v.json", h.verdictRequest(t, "reviewer"))
		h.relay.scanOnce(context.Background())
		assertExists(t, path, false)
		if got := h.reports(t); len(got) != 0 {
			t.Fatalf("the PR author's own verdict was recorded: %+v", got)
		}
		if len(h.wakes) != 0 {
			t.Errorf("a refused verdict woke the governor: %v", h.wakes)
		}
	})
}

// The admission checks before the writer: the file owner must be the claimed
// agent, review.require_labels must admit the PR, and a relay with no review
// authorizer denies (fail closed).
func TestForgeRelayVerdictAdmissionDenies(t *testing.T) {
	t.Run("wrong agent", func(t *testing.T) {
		h := newVerdictHarness(t)
		path := writeRelayRequest(t, h.relay.reviewDir, "v.json", h.verdictRequest(t, "intruder"))
		h.relay.scanOnce(context.Background())
		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK {
			t.Fatalf("resp = %+v, want denied", rr)
		}
		assertExists(t, path+".denied", true)
	})
	t.Run("require_labels", func(t *testing.T) {
		h := newVerdictHarness(t)
		h.cfg.Review.RequireLabels = []string{"approved-for-review"}
		path := writeRelayRequest(t, h.relay.reviewDir, "v.json", h.verdictRequest(t, "reviewer"))
		h.relay.scanOnce(context.Background())
		var rr github.ReviewResponse
		readRelayResult(t, path, &rr)
		if rr.OK {
			t.Fatalf("resp = %+v, want denied by review.require_labels", rr)
		}
		assertExists(t, path+".denied", true)
		if got := h.reports(t); len(got) != 0 {
			t.Fatalf("verdict recorded past review.require_labels: %+v", got)
		}
	})
	t.Run("no authorizer", func(t *testing.T) {
		h := newVerdictHarness(t)
		h.relay.reviewAuthz = nil
		path := writeRelayRequest(t, h.relay.reviewDir, "v.json", h.verdictRequest(t, "reviewer"))
		h.relay.scanOnce(context.Background())
		assertExists(t, path+".denied", true)
		if got := h.reports(t); len(got) != 0 {
			t.Fatalf("verdict recorded with no authorizer: %+v", got)
		}
	})
}

// fakeForgejoReviewAPI is a Forgejo API that records the review posts the
// relay makes and can refuse successive posts, so the fallback paths are
// exercised against the real adapter.
type fakeForgejoReviewAPI struct {
	mu       sync.Mutex
	posts    []string
	refusals []string
}

func (f *fakeForgejoReviewAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/acme/widgets/pulls/7":
			_, _ = w.Write([]byte(`{"number": 7, "head": {"ref": "fix-1", "sha": "sha-relay-head"}, "base": {"ref": "main"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/acme/widgets/pulls/7/reviews":
			f.mu.Lock()
			f.posts = append(f.posts, string(data))
			var refusal string
			if len(f.refusals) > 0 {
				refusal = f.refusals[0]
				f.refusals = f.refusals[1:]
			}
			f.mu.Unlock()
			if refusal != "" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_ = json.NewEncoder(w).Encode(map[string]string{"message": refusal})
				return
			}
			_, _ = w.Write([]byte(`{"id": 21}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// relayOnFakeForgejoReviews points the relay's writer at a real Gitea
// adapter over fake's server, so the review posts carry the wire shape the
// forge expects.
func relayOnFakeForgejoReviews(t *testing.T, fake *fakeForgejoReviewAPI) {
	t.Helper()
	w, err := forge.NewForge(forge.KindGitea, "fj", forge.Options{BaseURL: fake.server(t).URL, Org: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	writer, ok := w.(forgeRelayWriter)
	if !ok {
		t.Fatal("Gitea adapter does not implement forgeRelayWriter")
	}
	prev := forgeRelayWriterForRepo
	t.Cleanup(func() { forgeRelayWriterForRepo = prev })
	forgeRelayWriterForRepo = func(*config.Config, string) (forgeRelayWriter, error) { return writer, nil }
}

func relayInlineCommentRequest() github.ReviewRequest {
	return github.ReviewRequest{
		Repo: "acme/widgets", Number: 7, Event: "comment", Body: "two findings", Agent: "reviewer",
		Comments: []github.ReviewInlineComment{
			{Path: "src/a.go", Line: 12, Body: "first"},
			{Path: "src/b.go", Line: 3, Side: "LEFT", Body: "second"},
		},
	}
}

// A PR-level review posts its inline comments as line-anchored threads in
// the one review call (hivecommons/hive#25490), pinned to the head the
// adapter reads, so the forge — not the relay — judges the anchor.
func TestForgeRelayPostsInlineReviewComments(t *testing.T) {
	h := newVerdictHarness(t)
	fake := &fakeForgejoReviewAPI{}
	relayOnFakeForgejoReviews(t, fake)
	path := writeRelayRequest(t, h.relay.reviewDir, "r.json", relayInlineCommentRequest())
	h.relay.scanOnce(context.Background())

	var rr github.ReviewResponse
	readRelayResult(t, path, &rr)
	if !rr.OK || rr.Number != 7 || rr.State != "commented" || rr.Error != "" {
		t.Fatalf("resp = %+v, want OK commented", rr)
	}
	if len(fake.posts) != 1 {
		t.Fatalf("posted %d reviews, want 1", len(fake.posts))
	}
	posted := fake.posts[0]
	for _, want := range []string{`"commit_id":"sha-relay-head"`, `"new_position":12`, `"old_position":3`, "first", "second"} {
		if !strings.Contains(posted, want) {
			t.Errorf("review body = %s, want it to carry %s", posted, want)
		}
	}
	if strings.Contains(posted, "Findings not on a changed line") {
		t.Errorf("review body = %s, want the comments as threads, not folded", posted)
	}
}

func TestForgeRelayRejectsInlineCommentEmptiedBySanitization(t *testing.T) {
	t.Setenv("HIVE_AGENT_AI_ATTRIBUTION_FILTER", "")
	h := newVerdictHarness(t)
	fake := &fakeForgejoReviewAPI{}
	relayOnFakeForgejoReviews(t, fake)
	req := relayInlineCommentRequest()
	req.Comments[1].Body = "🤖 Generated with [Claude Code](https://claude.com/claude-code)"
	path := writeRelayRequest(t, h.relay.reviewDir, "r.json", req)
	h.relay.scanOnce(context.Background())

	var rr github.ReviewResponse
	readRelayResult(t, path, &rr)
	if rr.OK || !strings.Contains(rr.Error, "inline comment 1 requires a body after sanitization") {
		t.Fatalf("resp = %+v, want a permanent shape error", rr)
	}
	assertExists(t, path, false)
	assertExists(t, path+".bad", true)
	if len(fake.posts) != 0 {
		t.Fatalf("posted %d reviews, want none", len(fake.posts))
	}
}

// A create-review 422 can indicate an invalid line anchor. Retry once
// with every comment folded into the summary body, as on GitHub.
func TestForgeRelayFoldsInlineCommentsOnAnchorRefusal(t *testing.T) {
	h := newVerdictHarness(t)
	fake := &fakeForgejoReviewAPI{refusals: []string{"the comment position is not part of the diff"}}
	relayOnFakeForgejoReviews(t, fake)
	req := relayInlineCommentRequest()
	req.Comments[0].Body = "first\n/approve"
	req.Comments[0].StartLine = 10
	path := writeRelayRequest(t, h.relay.reviewDir, "r.json", req)
	h.relay.scanOnce(context.Background())

	var rr github.ReviewResponse
	readRelayResult(t, path, &rr)
	if !rr.OK || rr.Error != "" {
		t.Fatalf("resp = %+v, want OK after the fold retry", rr)
	}
	if !strings.Contains(rr.Note, "folded") || !strings.Contains(rr.Note, "HTTP 422") {
		t.Errorf("note = %q, want the fold and validation failure explained", rr.Note)
	}
	if len(fake.posts) != 2 {
		t.Fatalf("posted %d reviews, want the refused one and the folded retry", len(fake.posts))
	}
	retry := fake.posts[1]
	if strings.Contains(retry, "new_position") || strings.Contains(retry, "commit_id") {
		t.Errorf("retry body = %s, want every comment folded into the body", retry)
	}
	if !strings.Contains(retry, "src/a.go:10-12") || !strings.Contains(retry, "second") {
		t.Errorf("retry body = %s, want the fold to name the locations and carry the bodies", retry)
	}
	var folded struct {
		Body string `json:"body"`
	}
	if err := json.Unmarshal([]byte(retry), &folded); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(folded.Body, `\/approve`) || strings.Contains(folded.Body, "\n  /approve") {
		t.Errorf("folded body = %q, want the slash command neutralized", folded.Body)
	}
}

// Both 422 refusals can happen on the same review, in either order. Each
// retry must keep the previous fallback and report the actual posted event.
func TestForgeRelayCombinesReviewFallbacks(t *testing.T) {
	const anchorRefusal = "the comment position is not part of the diff"
	for _, tc := range []struct {
		name        string
		event       string
		wireEvent   string
		ownRefusal  string
		anchorFirst bool
	}{
		{"approve anchor first", "approve", "APPROVED", "approve your own pull is not allowed", true},
		{"approve own pull first", "approve", "APPROVED", "approve your own pull is not allowed", false},
		{"request changes anchor first", "request_changes", "REQUEST_CHANGES", "reject your own pull is not allowed", true},
		{"request changes own pull first", "request_changes", "REQUEST_CHANGES", "reject your own pull is not allowed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewPostingHarness(t)
			h.openedPR(t)
			refusals := []string{tc.ownRefusal, anchorRefusal}
			midEvent := "COMMENT"
			if tc.anchorFirst {
				refusals = []string{anchorRefusal, tc.ownRefusal}
				midEvent = tc.wireEvent
			}
			fake := &fakeForgejoReviewAPI{refusals: refusals}
			relayOnFakeForgejoReviews(t, fake)
			req := relayInlineCommentRequest()
			req.Event = tc.event
			path := writeRelayRequest(t, h.relay.reviewDir, "r.json", req)
			h.relay.scanOnce(context.Background())

			var rr github.ReviewResponse
			readRelayResult(t, path, &rr)
			if !rr.OK || rr.State != "commented" || rr.Error != "" {
				t.Fatalf("resp = %+v, want OK commented", rr)
			}
			if !strings.Contains(rr.Note, "downgraded to COMMENT") || !strings.Contains(rr.Note, "folded") {
				t.Errorf("note = %q, want both fallbacks explained", rr.Note)
			}
			if len(fake.posts) != 3 {
				t.Fatalf("posted %d reviews, want 3 attempts", len(fake.posts))
			}
			for i, wantEvent := range []string{tc.wireEvent, midEvent, "COMMENT"} {
				var post struct {
					Event    string            `json:"event"`
					Body     string            `json:"body"`
					Comments []json.RawMessage `json:"comments"`
				}
				if err := json.Unmarshal([]byte(fake.posts[i]), &post); err != nil {
					t.Fatal(err)
				}
				folded := i == 2 || (i == 1 && tc.anchorFirst)
				if post.Event != wantEvent {
					t.Errorf("attempt %d event = %q, want %q", i+1, post.Event, wantEvent)
				}
				if folded {
					if len(post.Comments) != 0 || strings.Count(post.Body, "Findings not on a changed line") != 1 || !strings.Contains(post.Body, "src/a.go:12") || !strings.Contains(post.Body, "second") {
						t.Errorf("attempt %d = %s, want all findings folded exactly once", i+1, fake.posts[i])
					}
				} else if len(post.Comments) != 2 || strings.Contains(post.Body, "Findings not on a changed line") {
					t.Errorf("attempt %d = %s, want two inline comments", i+1, fake.posts[i])
				}
			}
			assertExists(t, path, false)
		})
	}
}
