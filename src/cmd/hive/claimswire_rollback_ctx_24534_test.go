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

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/github"
)

// A stage write that fails by running out the claim's deadline must still
// have its claim label rolled back: the rollback gets a context of its own
// instead of the expired one (hivecommons/hive#24534).
func TestStageWithClaimLabel_RollbackSurvivesExpiredContext_24534(t *testing.T) {
	var mu sync.Mutex
	present := []string{"stage/010-actionable"}
	var removed []string
	release := make(chan struct{})
	defer close(release)
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/acme/widgets/issues/7", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, _ := json.Marshal(map[string]any{"number": 7, "state": "open", "labels": json.RawMessage(claimLabelObjects(present))})
		mu.Unlock()
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/repos/acme/widgets/issues/7/labels", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			_, _ = w.Write([]byte(claimLabelObjects(present)))
			mu.Unlock()
		case http.MethodPost:
			var add []string
			_ = json.NewDecoder(r.Body).Decode(&add)
			for _, l := range add {
				if strings.HasPrefix(l, "stage/") {
					// The stage write hangs past the caller's deadline.
					select {
					case <-release:
					case <-r.Context().Done():
					}
					return
				}
			}
			mu.Lock()
			present = append(present, add...)
			mu.Unlock()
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
		_, _ = w.Write([]byte(`[]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	gh := github.NewClientForTest(srv.URL, "acme", []string{"widgets"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := claims.Claim{Repo: "acme/widgets", Issue: 7, Holder: "ann", Kind: claims.KindContributor, ExpiresAt: time.Now().Add(time.Hour)}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := stageWithClaimLabel(ctx, gh, c, nil, nil); err == nil {
		t.Fatal("stage write past the deadline reported success")
	}
	if ctx.Err() == nil {
		t.Fatal("the claim context never expired, so the test proved nothing")
	}

	want := claims.ClaimedByLabel(c)
	mu.Lock()
	defer mu.Unlock()
	rolledBack := false
	for _, r := range removed {
		if strings.EqualFold(r, want) {
			rolledBack = true
		}
	}
	if !rolledBack {
		t.Fatalf("claim label %q was not rolled back after the stage write timed out; removed=%v", want, removed)
	}
	for _, l := range present {
		if claims.IsClaimedByLabel(l) {
			t.Fatalf("issue still wears %q after the stage write timed out", l)
		}
	}
}
