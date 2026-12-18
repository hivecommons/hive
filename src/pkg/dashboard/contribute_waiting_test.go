package dashboard

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

type waitingResponse struct {
	Schema      string                  `json:"schema"`
	Contributor string                  `json:"contributor"`
	Items       []contributorWaitRecord `json:"items"`
}

func newWaitingTestServer(t *testing.T) *Server {
	t.Helper()
	setupContributeEnv(t)
	s := NewServer(0, slog.Default())
	s.registerContributeRoutes()
	s.contributorWaitsStore = newContributorWaitStore("", false, nil)
	old := contributorWaitLookup
	contributorWaitLookup = func(string) bool { return true }
	t.Cleanup(func() { contributorWaitLookup = old })
	return s
}

func getWaiting(t *testing.T, s *Server, token, query string) (int, waitingResponse) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/contributor/me/waiting"+query, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	var out waitingResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad json: %v", err)
		}
	}
	return rec.Code, out
}

func TestContributorWaitingEndpoint(t *testing.T) {
	s := newWaitingTestServer(t)
	_, aliceToken := createContributorProfile("alice")
	_, bobToken := createContributorProfile("bob")
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.openContributorWait(contribWaitKindQuestion, "alice", "o/r", 1, "https://github.com/o/r/issues/1", t0)
	s.openContributorWait(contribWaitKindReview, "alice", "o/r", 2, "https://github.com/o/r/pull/2", t0.Add(time.Hour))
	s.openContributorWait(contribWaitKindReview, "bob", "o/r", 3, "https://github.com/o/r/pull/3", t0)

	t.Run("open items scoped to the token", func(t *testing.T) {
		code, got := getWaiting(t, s, aliceToken, "")
		if code != http.StatusOK || got.Schema != contributorWaitingSchema || got.Contributor != "alice" {
			t.Fatalf("code=%d got=%+v", code, got)
		}
		if len(got.Items) != 2 || got.Items[0].Number != 1 || got.Items[1].Number != 2 {
			t.Fatalf("want alice's two items oldest first, got %+v", got.Items)
		}
		for _, it := range got.Items {
			if it.Contributor != "alice" || it.AnsweredAt != nil || it.ID == "" {
				t.Fatalf("unexpected item %+v", it)
			}
		}
	})
	t.Run("another contributor never sees them", func(t *testing.T) {
		_, got := getWaiting(t, s, bobToken, "")
		if len(got.Items) != 1 || got.Items[0].Number != 3 {
			t.Fatalf("bob saw %+v", got.Items)
		}
	})
	t.Run("auth failures", func(t *testing.T) {
		for name, token := range map[string]string{"missing": "", "unknown": "nope"} {
			if code, _ := getWaiting(t, s, token, ""); code != http.StatusUnauthorized {
				t.Fatalf("%s token: code=%d", name, code)
			}
		}
	})
	t.Run("malformed query", func(t *testing.T) {
		for _, q := range []string{"?since=yesterday", "?include_answered=maybe"} {
			if code, _ := getWaiting(t, s, aliceToken, q); code != http.StatusBadRequest {
				t.Fatalf("%s: code=%d", q, code)
			}
		}
	})
}

func TestContributorWaitingIDStabilityAndAnswered(t *testing.T) {
	s := newWaitingTestServer(t)
	_, token := createContributorProfile("alice")
	t0 := time.Now().UTC().Add(-48 * time.Hour)
	s.openContributorWait(contribWaitKindReview, "alice", "o/r", 7, "u", t0)
	_, first := getWaiting(t, s, token, "")
	s.openContributorWait(contribWaitKindReview, "alice", "O/R", 7, "u", t0.Add(time.Hour))
	_, again := getWaiting(t, s, token, "")
	if len(again.Items) != 1 || again.Items[0].ID != first.Items[0].ID || !again.Items[0].StartedAt.Equal(first.Items[0].StartedAt) {
		t.Fatalf("a repeated event changed the record: %+v vs %+v", first.Items, again.Items)
	}

	body := `{"action":"submitted","repository":{"full_name":"o/r"},"pull_request":{"number":7},"review":{"user":{"login":"Alice"}}}`
	if got := s.observeContributorWaitEvent("pull_request_review", []byte(body)); got != "answered:1" {
		t.Fatalf("review outcome %q", got)
	}
	if _, open := getWaiting(t, s, token, ""); len(open.Items) != 0 {
		t.Fatalf("answered item still open: %+v", open.Items)
	}
	_, hist := getWaiting(t, s, token, "?include_answered=1")
	if len(hist.Items) != 1 || hist.Items[0].AnsweredAt == nil || hist.Items[0].ID != first.Items[0].ID {
		t.Fatalf("history lost the record: %+v", hist.Items)
	}

	future := url.QueryEscape(time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if _, got := getWaiting(t, s, token, "?include_answered=1&since="+future); len(got.Items) != 0 {
		t.Fatalf("since after the answer should drop it: %+v", got.Items)
	}
	past := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))
	if _, got := getWaiting(t, s, token, "?include_answered=1&since="+past); len(got.Items) != 1 {
		t.Fatalf("since before the answer should keep it: %+v", got.Items)
	}

	s.openContributorWait(contribWaitKindReview, "alice", "o/r", 7, "u", time.Now())
	_, reopened := getWaiting(t, s, token, "")
	if len(reopened.Items) != 1 || reopened.Items[0].ID == first.Items[0].ID {
		t.Fatalf("a new wait after an answer needs a new id: %+v", reopened.Items)
	}
}

func TestObserveContributorWaitEvent(t *testing.T) {
	const repoItem = `"repository":{"full_name":"o/r"}`
	tests := []struct {
		name, event, body string
		seed              string // kind to open before the event, "" for none
		wantOutcome       string
		wantOpen          int
	}{
		{"review requested opens", "pull_request", `{"action":"review_requested",` + repoItem + `,"pull_request":{"number":4,"html_url":"u"},"requested_reviewer":{"login":"alice"}}`, "", "opened", 1},
		{"unregistered reviewer ignored", "pull_request", `{"action":"review_requested",` + repoItem + `,"pull_request":{"number":4},"requested_reviewer":{"login":"ghost"}}`, "", "", 0},
		{"request removed answers", "pull_request", `{"action":"review_request_removed",` + repoItem + `,"pull_request":{"number":4},"requested_reviewer":{"login":"alice"}}`, contribWaitKindReview, "answered:1", 0},
		{"pr closed answers", "pull_request", `{"action":"closed",` + repoItem + `,"pull_request":{"number":4}}`, contribWaitKindReview, "answered:1", 0},
		{"other number untouched", "pull_request", `{"action":"closed",` + repoItem + `,"pull_request":{"number":5}}`, contribWaitKindReview, "", 1},
		{"comment by contributor answers question", "issue_comment", `{"action":"created",` + repoItem + `,"issue":{"number":4},"comment":{"user":{"login":"alice"}}}`, contribWaitKindQuestion, "answered:1", 0},
		{"comment by someone else", "issue_comment", `{"action":"created",` + repoItem + `,"issue":{"number":4},"comment":{"user":{"login":"mallory"}}}`, contribWaitKindQuestion, "", 1},
		{"issue closed answers", "issues", `{"action":"closed",` + repoItem + `,"issue":{"number":4}}`, contribWaitKindQuestion, "answered:1", 0},
		{"needs-decision unlabeled answers", "issues", `{"action":"unlabeled",` + repoItem + `,"issue":{"number":4},"label":{"name":"stage/045-needs-decision"}}`, contribWaitKindQuestion, "answered:1", 0},
		{"unrelated label unlabeled", "issues", `{"action":"unlabeled",` + repoItem + `,"issue":{"number":4},"label":{"name":"bug"}}`, contribWaitKindQuestion, "", 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newWaitingTestServer(t)
			contributorWaitLookup = func(l string) bool { return l == "alice" }
			if tc.seed != "" {
				s.openContributorWait(tc.seed, "alice", "o/r", 4, "u", time.Now())
			}
			if got := s.observeContributorWaitEvent(tc.event, []byte(tc.body)); got != tc.wantOutcome {
				t.Fatalf("outcome %q want %q", got, tc.wantOutcome)
			}
			if open := s.contributorWaits().list("alice", false, false, time.Time{}); len(open) != tc.wantOpen {
				t.Fatalf("open=%d want %d", len(open), tc.wantOpen)
			}
		})
	}
}

func TestContributorWaitStoreRetentionAndPersistence(t *testing.T) {
	t.Setenv(contributorWaitingRetentionEnv, "10")
	path := t.TempDir() + "/waiting.json"
	now := time.Now().UTC()
	st := newContributorWaitStore(path, true, nil)
	old, _ := st.open(contributorWaitRecord{Kind: contribWaitKindReview, Contributor: "a", Repo: "o/r", Number: 1, StartedAt: now.Add(-30 * 24 * time.Hour)}, now.Add(-30*24*time.Hour))
	st.answer(func(r contributorWaitRecord) bool { return r.ID == old.ID }, now.Add(-20*24*time.Hour))
	fresh, _ := st.open(contributorWaitRecord{Kind: contribWaitKindQuestion, Contributor: "a", Repo: "o/r", Number: 2}, now)

	reloaded := newContributorWaitStore(path, true, nil)
	got := reloaded.list("a", true, false, time.Time{})
	if len(got) != 1 || got[0].ID != fresh.ID {
		t.Fatalf("want only the fresh record after reload, got %+v", got)
	}
}
