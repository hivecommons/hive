package github

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/prgate"
)

// The 422 bodies GitHub answered to the gate's status writes, recorded
// against the statuses API. "errors" is a string here, not the usual array.
const (
	ghStatus422FourByte = `{"message":"Validation Failed","errors":"Validation failed: Description doesn't accept 4-byte Unicode","status":"422"}`
	ghStatus422TooLong  = `{"message":"Validation Failed","errors":"Validation failed: Description is too long (maximum is 140 characters)","status":"422"}`
)

// statusServer is a commit status endpoint for head prGateTestHead of o/r
// that validates descriptions as GitHub does, after answering the first
// failFirst POSTs with failStatus. GET of the combined status serves the
// statuses accepted so far, or the preset observed ones when set.
type statusServer struct {
	failFirst  int32
	failStatus int
	observed   []map[string]any

	posts, reads atomic.Int32

	mu       sync.Mutex
	accepted []map[string]any
	lastBody struct{ Context, State, Description string }
}

func (s *statusServer) last() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastBody.Description
}

func (s *statusServer) start(t *testing.T) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/o/r/statuses/"+prGateTestHead, func(w http.ResponseWriter, r *http.Request) {
		n := s.posts.Add(1)
		s.mu.Lock()
		defer s.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&s.lastBody)
		w.Header().Set("Content-Type", "application/json")
		if n <= s.failFirst {
			w.WriteHeader(s.failStatus)
			_, _ = w.Write([]byte(`{"message":"upstream failure"}`))
			return
		}
		d := s.lastBody.Description
		if utf8.RuneCountInString(d) > prgate.StatusDescriptionMax {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(ghStatus422TooLong))
			return
		}
		for _, r := range d {
			if utf8.RuneLen(r) == 4 {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(ghStatus422FourByte))
				return
			}
		}
		st := map[string]any{"context": s.lastBody.Context, "state": s.lastBody.State, "description": d}
		s.accepted = append(s.accepted, st)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("GET /repos/o/r/commits/"+prGateTestHead+"/status", func(w http.ResponseWriter, _ *http.Request) {
		s.reads.Add(1)
		s.mu.Lock()
		defer s.mu.Unlock()
		statuses := s.observed
		if statuses == nil {
			statuses = s.accepted
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": prGateTestHead, "statuses": statuses})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := NewClientForTest(srv.URL, "o", nil, prTestLogger())
	c.SetMutationBoundary(replayTestBoundary(t))
	return c
}

// A PR Type verdict that is long and carries a 4-byte emoji is posted in a
// form GitHub accepts: at most 140 runes, no 4-byte rune.
func TestPostPRGateStatusLongFourByteVerdictIsTruncatedAndPosts(t *testing.T) {
	s := &statusServer{}
	c := s.start(t)
	long := "Found 🐛 PR (bugfix) " + strings.Repeat("verdict text ", 20)
	if err := c.PostPRGateStatus(t.Context(), "o/r", 7, prGateTestHead, prgate.ContextPRType, "success", long); err != nil {
		t.Fatalf("post err = %v, want the sanitized description accepted", err)
	}
	d := s.last()
	if !prgate.ValidStatusDescription(d) || utf8.RuneCountInString(d) > prgate.StatusDescriptionMax {
		t.Fatalf("posted description %q (%d runes) is not one GitHub accepts", d, utf8.RuneCountInString(d))
	}
	if !strings.HasPrefix(d, "Found :bug: PR (bugfix)") || !strings.HasSuffix(d, "…") {
		t.Errorf("posted description = %q", d)
	}
}

// A 422 is a definite refusal: it is journaled not-applied, so the next
// event's identical write runs again at once instead of failing with
// "needs reconciliation" for the rest of the head's life.
func TestPostPRGateStatus422IsRetriedNotFencedBehindReconciliation(t *testing.T) {
	s := &statusServer{failFirst: 1, failStatus: http.StatusUnprocessableEntity}
	c := s.start(t)
	post := func() error {
		return c.PostPRGateStatus(t.Context(), "o/r", 7, prGateTestHead, prgate.ContextPRType, "success", "Found 🐛 PR (bugfix)")
	}
	err := post()
	if err == nil {
		t.Fatal("first post must surface the 422")
	}
	if !errors.Is(err, effects.ErrNotApplied) || errors.Is(err, effects.ErrNeedsReconciliation) {
		t.Fatalf("first post err = %v, want a not-applied refusal", err)
	}
	if err := post(); err != nil {
		t.Fatalf("retry err = %v, want the write to run again and succeed", err)
	}
	if got := s.posts.Load(); got != 2 {
		t.Errorf("POST ran %d times, want 2", got)
	}
	if got := s.reads.Load(); got != 0 {
		t.Errorf("a 422 needed %d reconciliation reads, want none", got)
	}
}

// An ambiguous failure (502) is journaled Unknown; the next attempt settles
// it from the head's statuses instead of refusing: an observed identical
// status replays as success, anything else posts again.
func TestPostPRGateStatusAmbiguousFailureReconcilesFromHeadStatuses(t *testing.T) {
	const desc = "Your PR title does not contain any Issue or PR tags"
	tests := []struct {
		name      string
		observed  []map[string]any
		wantPosts int32
	}{
		{"status landed: replayed, no second write", []map[string]any{{"context": prgate.ContextPRIssue, "state": "success", "description": desc}}, 1},
		{"other state on the head: written again", []map[string]any{{"context": prgate.ContextPRIssue, "state": "failure", "description": desc}}, 2},
		{"context absent: written again", []map[string]any{{"context": "DCO", "state": "success", "description": "ok"}}, 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := &statusServer{failFirst: 1, failStatus: http.StatusBadGateway, observed: tc.observed}
			c := s.start(t)
			post := func() error {
				return c.PostPRGateStatus(t.Context(), "o/r", 7, prGateTestHead, prgate.ContextPRIssue, "success", desc)
			}
			if err := post(); err == nil {
				t.Fatal("first post must fail on 502")
			}
			if err := post(); err != nil {
				t.Fatalf("second post err = %v, want reconciled success", err)
			}
			if got := s.posts.Load(); got != tc.wantPosts {
				t.Errorf("POST ran %d times, want %d", got, tc.wantPosts)
			}
			if got := s.reads.Load(); got == 0 {
				t.Error("the head's statuses were never read to reconcile")
			}
		})
	}
}
