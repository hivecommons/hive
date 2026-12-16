package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hivecommons/hive/internal/testutil"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// A claim's stage and its claimed-by label are one write: when the stage write
// fails the label is rolled back again, so stage/010-actionable can never sit
// next to a live claim (hivecommons/hive#24247).
func TestClaimHooks_StageFailureRollsBackClaimLabel_24247(t *testing.T) {
	var mu sync.Mutex
	present := []string{"stage/010-actionable"}
	var removed []string
	added := false
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, _ := json.Marshal(map[string]any{"number": 7, "state": "open", "labels": json.RawMessage(claimLabelObjects(present))})
		mu.Unlock()
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(claimLabelObjects(present)))
		case http.MethodPost:
			var add []string
			_ = json.NewDecoder(r.Body).Decode(&add)
			for _, l := range add {
				if strings.HasPrefix(l, "stage/") {
					// The stage write fails; the claim label already landed.
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"message":"boom"}`))
					return
				}
				present = append(present, l)
				added = true
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/issues/7/labels/")
		mu.Lock()
		removed = append(removed, name)
		for i, l := range present {
			if strings.EqualFold(l, name) {
				present = append(present[:i], present[i+1:]...)
				break
			}
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	gh := github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cfg := &config.Config{}
	cfg.Governor.Claims.Label = boolPtr(true)
	cfg.Governor.Claims.Comment = boolPtr(false)
	hooks := githubClaimHooks(context.Background(), cfg, func() *github.Client { return gh }, nil)
	hooks.OnClaimed(claims.Claim{Repo: "acme/widgets", Issue: 7, Holder: "ann", Kind: claims.KindContributor}, claims.OutcomeClaimed)

	want := claims.ClaimedByLabel(claims.Claim{Holder: "ann", Kind: claims.KindContributor})
	// The claim label landed, the stage failed, and the label came off again.
	testutil.Eventually(t, 10*time.Second, func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, r := range removed {
			if strings.EqualFold(r, want) {
				return true
			}
		}
		return false
	}, "claim label was not rolled back after the stage write failed")
	mu.Lock()
	defer mu.Unlock()
	if !added {
		t.Fatalf("claim label %q was never applied, so the rollback proved nothing", want)
	}
	for _, l := range present {
		if claims.IsClaimedByLabel(l) {
			t.Fatalf("issue still wears %q after the stage write failed", l)
		}
	}
}

func claimLabelObjects(labels []string) string {
	type label struct {
		Name string `json:"name"`
	}
	objs := make([]label, 0, len(labels))
	for _, l := range labels {
		objs = append(objs, label{Name: l})
	}
	b, _ := json.Marshal(objs)
	return string(b)
}
