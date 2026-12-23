package dashboard

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// prVerifyLogHub serves one pull request authored by author and returns a hub
// whose GitHub client knows appBotLogin as the hive's App bot, plus the buffer
// its logger writes to.
func prVerifyLogHub(t *testing.T, author, appBotLogin string) (*ContributeWSHub, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(logs, nil))
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/myorg/repo1/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 7,
			"title":  "fix the widget",
			"state":  "open",
			"merged": false,
			"user":   map[string]any{"login": author},
			"base":   map[string]any{"repo": map[string]any{"name": "repo1", "full_name": "myorg/repo1"}},
		})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	client := ghpkg.NewClientForTest(ts.URL, "myorg", []string{"repo1"}, logger)
	client.SetAppBotLogin(appBotLogin)
	hub := &ContributeWSHub{logger: logger, server: &Server{deps: &Dependencies{GHClient: client}}}
	return hub, logs
}

// hivecommons/hive#26185: a relay that pushed with the task token authors its
// PR as the hive's App bot, so the author check can never pass — and the
// relay-token rescue (acceptRelayAppTokenPR, #25717) decides right after the
// verification whether the PR still counts. The verification itself must not
// WARN "treating completion as no-PR" for that case: on a surge hive, 49 of
// those in 10 minutes tripped the unclassified_error_repeated self-report
// while the completions were being rescued. Every other author mismatch — a
// stranger's PR — keeps its WARN.
func TestVerifyReportedPRDetail_AppBotAuthorIsInfoNotWarn(t *testing.T) {
	hub, logs := prVerifyLogHub(t, "hivecommons-hive[bot]", "hivecommons-hive[bot]")
	res := hub.verifyReportedPRDetail("repo1", "https://github.com/myorg/repo1/pull/7", "alice")
	if res.Verified || !res.AuthorMismatch {
		t.Fatalf("Verified=%v AuthorMismatch=%v, want the author check to fail", res.Verified, res.AuthorMismatch)
	}
	out := logs.String()
	if strings.Contains(out, "level=WARN") {
		t.Errorf("the hive's own App bot as author must not WARN as a no-PR outcome, got: %s", out)
	}
	if !strings.Contains(out, "level=INFO") || !strings.Contains(out, "App bot") {
		t.Errorf("want an INFO line naming the App bot author for the rescue to decide on, got: %s", out)
	}

	// A stranger's PR keeps the WARN: it is a real no-PR outcome for the
	// completion, and the audit trail must say so.
	hub, logs = prVerifyLogHub(t, "mallory", "hivecommons-hive[bot]")
	res = hub.verifyReportedPRDetail("repo1", "https://github.com/myorg/repo1/pull/7", "alice")
	if res.Verified || !res.AuthorMismatch {
		t.Fatalf("Verified=%v AuthorMismatch=%v, want the author check to fail", res.Verified, res.AuthorMismatch)
	}
	out = logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "reported PR NOT verified") {
		t.Errorf("another author's PR must keep the no-PR WARN, got: %s", out)
	}

	// A hive that does not know its App bot login cannot tell its own relay
	// PRs from anyone else's bot, so the mismatch stays a WARN.
	hub, logs = prVerifyLogHub(t, "hivecommons-hive[bot]", "")
	res = hub.verifyReportedPRDetail("repo1", "https://github.com/myorg/repo1/pull/7", "alice")
	if res.Verified || !res.AuthorMismatch {
		t.Fatalf("Verified=%v AuthorMismatch=%v, want the author check to fail", res.Verified, res.AuthorMismatch)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("without the App bot login the mismatch must stay a WARN, got: %s", logs.String())
	}
}
