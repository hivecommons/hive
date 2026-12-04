package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine"
)

func runStickyRemovalActor(t *testing.T, status int, events []map[string]any) (stageengine.RemovalActor, error) {
	t.Helper()
	org, repo := "testorg", "console"
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/"+org+"/"+repo+"/issues/7/timeline", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
			w.Write([]byte(`{"message":"boom"}`))
			return
		}
		w.Write(mustMarshal(t, events))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	c := newTestClient(t, server, org, []string{repo})
	c.SetAppBotLogin(testHiveAppBotLogin)
	return c.stickyRemovalActor(context.Background(), stageengine.Ref{Owner: org, Repo: repo, Number: 7}, "ready-for-review")
}

func TestStickyRemovalActorHuman(t *testing.T) {
	got, err := runStickyRemovalActor(t, http.StatusOK, []map[string]any{
		labelEvent("labeled", testHiveAppBotLogin, "2026-11-20T10:00:00Z", "ready-for-review"),
		labelEvent("unlabeled", "maintainer", "2026-11-21T10:00:00Z", "ready-for-review"),
		labelEvent("unlabeled", "someone-else", "2026-11-21T11:00:00Z", "other-label"),
	})
	if err != nil {
		t.Fatalf("stickyRemovalActor: %v", err)
	}
	if got.Login != "maintainer" || got.Bot {
		t.Fatalf("want human maintainer, got %+v", got)
	}
}

func TestStickyRemovalActorBot(t *testing.T) {
	got, err := runStickyRemovalActor(t, http.StatusOK, []map[string]any{
		labelEvent("unlabeled", "github-actions[bot]", "2026-11-21T10:00:00Z", "ready-for-review"),
	})
	if err != nil {
		t.Fatalf("stickyRemovalActor: %v", err)
	}
	if got.Login != "github-actions[bot]" || !got.Bot {
		t.Fatalf("want automation actor, got %+v", got)
	}
}

func TestStickyRemovalActorHiveAppIsAutomation(t *testing.T) {
	got, err := runStickyRemovalActor(t, http.StatusOK, []map[string]any{
		labelEvent("unlabeled", testHiveAppBotLogin, "2026-11-21T10:00:00Z", "ready-for-review"),
	})
	if err != nil {
		t.Fatalf("stickyRemovalActor: %v", err)
	}
	if !got.Bot {
		t.Fatalf("the hive's own App removal must be automation, got %+v", got)
	}
}

func TestStickyRemovalActorNoEventIsUnknown(t *testing.T) {
	got, err := runStickyRemovalActor(t, http.StatusOK, nil)
	if err != nil {
		t.Fatalf("stickyRemovalActor: %v", err)
	}
	if got.Login != "" || got.Bot {
		t.Fatalf("want no actor, got %+v", got)
	}
}

func TestStickyRemovalActorReadErrorIsReturned(t *testing.T) {
	if _, err := runStickyRemovalActor(t, http.StatusInternalServerError, nil); err == nil {
		t.Fatal("want an error the caller can degrade on")
	}
}
