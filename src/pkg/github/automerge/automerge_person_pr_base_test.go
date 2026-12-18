package automerge

import (
	"bytes"
	"log/slog"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	gh "github.com/google/go-github/v72/github"
	"github.com/hivecommons/hive/pkg/effects"
	"github.com/hivecommons/hive/pkg/fleetreport/slogfeed"
)

// realPersonPRBaseCheck is the production check, captured before init()
// replaces it (package variables are initialized before any init runs).
var realPersonPRBaseCheck = personPRBaseCheck

// The GitHub fakes of this package's older tests predate the person's-PR
// base gate (#20635) and do not serve the reads it makes, so the package's
// tests run with a gate that sees no person's PR; the gate's own tests
// below restore the real check.
func init() {
	personPRBaseCheck = func(context.Context, *Engine, string, string, int) (string, error) { return "", nil }
}

func realPersonPRBaseGate(t *testing.T) {
	t.Helper()
	prev := personPRBaseCheck
	personPRBaseCheck = realPersonPRBaseCheck
	t.Cleanup(func() { personPRBaseCheck = prev })
}

// personBaseAPI serves PR acme/widget#7 with base base and author author,
// the repository's default branch, and the PRs whose head is
// acme:<branch> (heads). listStatus, when set, fails the PR list.
type personBaseAPI struct {
	mu         sync.Mutex
	base       string
	author     string
	heads      map[string][]map[string]any
	listStatus int
	listed     []string
}

func (a *personBaseAPI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		defer a.mu.Unlock()
		enc := func(v any) { w.Header().Set("Content-Type", "application/json"); _ = json.NewEncoder(w).Encode(v) }
		p := r.URL.Path
		switch {
		case r.Method != http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case strings.HasSuffix(p, "/repos/acme/widget/pulls/7"):
			author := a.author
			if author == "" {
				author = testHiveAppBotLogin
			}
			enc(map[string]any{
				"number": 7, "state": "open",
				"user": map[string]any{"login": author, "type": "User"},
				"head": map[string]any{"sha": "sha7", "ref": "stacked", "repo": map[string]any{"full_name": "acme/widget"}},
				"base": map[string]any{"ref": a.base, "repo": map[string]any{"full_name": "acme/widget"}},
			})
		case strings.HasSuffix(p, "/repos/acme/widget/pulls"):
			head := r.URL.Query().Get("head")
			a.listed = append(a.listed, head)
			if a.listStatus != 0 {
				w.WriteHeader(a.listStatus)
				return
			}
			prs := a.heads[head]
			if prs == nil {
				prs = []map[string]any{}
			}
			enc(prs)
		case strings.HasSuffix(p, "/repos/acme/widget"):
			enc(map[string]any{"full_name": "acme/widget", "default_branch": "main"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func personHeadPR(number int, login, typ string, labels ...string) map[string]any {
	ls := make([]map[string]string, 0, len(labels))
	for _, l := range labels {
		ls = append(ls, map[string]string{"name": l})
	}
	return map[string]any{"number": number, "user": map[string]any{"login": login, "type": typ}, "labels": ls}
}

func TestGatePersonPRBase(t *testing.T) {
	realPersonPRBaseGate(t)
	for _, tt := range []struct {
		name       string
		base       string
		author     string
		heads      []map[string]any
		listStatus int
		want       string // skip reason; "" merges
	}{
		{name: "default branch base merges", base: "main"},
		{name: "person's PR head base is refused", base: "feature", heads: []map[string]any{personHeadPR(3, "bob", "User")}, want: autoMergeReasonPersonPRBase},
		{name: "hive PR head base merges", base: "feature", heads: []map[string]any{personHeadPR(4, testHiveAppBotLogin, "Bot")}},
		{name: "exempt person's PR head base merges", base: "feature", heads: []map[string]any{personHeadPR(5, "bob", "User", "merge-method/merge")}},
		{name: "person stacking on their own branch merges", base: "feature", author: "bob", heads: []map[string]any{personHeadPR(3, "bob", "User")}},
		{name: "base lookup failure does not merge", base: "feature", listStatus: http.StatusBadGateway, want: autoMergeReasonPersonPRBaseUnreadable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := &personBaseAPI{base: tt.base, author: tt.author, heads: map[string][]map[string]any{"acme:feature": tt.heads}, listStatus: tt.listStatus}
			c := newAutoMergeSweepClient(api.serve(t).URL)
			err := c.gatePersonPRBase(context.Background(), "acme", "widget", 7)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("gate = %v, want the merge allowed", err)
				}
				return
			}
			reason, ok := mergeGateSkipReason(err)
			if !ok || reason != tt.want {
				t.Fatalf("gate = %v, skip reason = %q (%v), want %q", err, reason, ok, tt.want)
			}
		})
	}
}

// The gate sits in the engine's one merge primitive: a PR stacked on a
// person's PR head never reaches the merge call.
func TestExecuteMergeEffectRefusesPersonPRBase(t *testing.T) {
	realPersonPRBaseGate(t)
	api := &personBaseAPI{base: "feature", heads: map[string][]map[string]any{"acme:feature": {personHeadPR(3, "bob", "User")}}}
	c := newAutoMergeSweepClient(api.serve(t).URL)
	ran := false
	_, err := c.executeMergeEffect(context.Background(), effects.Claim{Repo: "acme/widget", Kind: effects.KindPullRequestMerge, Target: "7"}, "acme", "widget", 7, "sha7",
		func(context.Context) (effects.Result, error) {
			ran = true
			return effects.Result{Provenance: "merge7"}, nil
		})
	if ran {
		t.Fatal("merged a PR stacked on a person's PR head")
	}
	if !errors.Is(err, errPersonPRBase) || !strings.Contains(err.Error(), "#3, opened by bob") {
		t.Fatalf("err = %v, want a person's-PR base refusal naming #3", err)
	}
	if reason, ok := mergeGateSkipReason(err); !ok || reason != autoMergeReasonPersonPRBase {
		t.Fatalf("skip reason = %q, %v", reason, ok)
	}
}

// The native queue and integration path are gated too: an enqueue lands
// the PR as surely as a merge call.
func TestNativeQueueRefusesPersonPRBase(t *testing.T) {
	realPersonPRBaseGate(t)
	api := &personBaseAPI{base: "feature", heads: map[string][]map[string]any{"acme:feature": {personHeadPR(3, "bob", "User")}}}
	c := newAutoMergeSweepClient(api.serve(t).URL)
	pr := &gh.PullRequest{Number: gh.Ptr(7)}
	reason, err := c.nativeQueueChangesRequested(context.Background(), pr, effects.Claim{Repo: "acme/widget"})
	if err != nil || reason != autoMergeReasonPersonPRBase {
		t.Fatalf("reason = %q, err = %v, want %q", reason, err, autoMergeReasonPersonPRBase)
	}

	api.mu.Lock()
	api.listStatus = http.StatusInternalServerError
	api.mu.Unlock()
	reason, err = c.nativeQueueChangesRequested(context.Background(), pr, effects.Claim{Repo: "acme/widget"})
	if err != nil || reason != autoMergeReasonPersonPRBaseUnreadable {
		t.Fatalf("reason = %q, err = %v, want %q on a failed read", reason, err, autoMergeReasonPersonPRBaseUnreadable)
	}
}

// A transport that cannot apply the rule refuses (fail closed).
func TestPersonPRBaseCheckWithoutTransportHookFailsClosed(t *testing.T) {
	realPersonPRBaseGate(t)
	c := New(stubTransport{}, Options{})
	err := c.gatePersonPRBase(context.Background(), "acme", "widget", 7)
	if reason, ok := mergeGateSkipReason(err); !ok || reason != autoMergeReasonPersonPRBaseUnreadable {
		t.Fatalf("gate = %v (%q), want an unreadable refusal", err, reason)
	}
}

func TestMergeGateSkipReasonFallsBackToChangeRequests(t *testing.T) {
	if _, ok := mergeGateSkipReason(errors.New("other")); ok {
		t.Fatal("an unrelated error mapped onto a skip reason")
	}
}

// The refusal is expected policy, so repeating it every sweep must not feed
// unclassified_error_repeated (#23830).
func TestPersonPRBaseRefusalIsNotSelfReported(t *testing.T) {
	realPersonPRBaseGate(t)
	api := &personBaseAPI{base: "feature", heads: map[string][]map[string]any{"acme:feature": {personHeadPR(3, "bob", "User")}}}
	c := newAutoMergeSweepClient(api.serve(t).URL)
	var logs bytes.Buffer
	observations := 0
	c.logger = slog.New(slogfeed.NewWithObserver(slog.NewTextHandler(&logs, nil), func(_, _, _, _ string) { observations++ }))
	for range 5 {
		if err := c.gatePersonPRBase(context.Background(), "acme", "widget", 7); !errors.Is(err, errPersonPRBase) {
			t.Fatalf("gate = %v, want a refusal", err)
		}
	}
	if observations != 0 || !strings.Contains(logs.String(), "level=INFO msg=\"person's-PR base gate: merge refused\"") {
		t.Fatalf("observations = %d, logs = %q", observations, logs.String())
	}
}
