package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuzzsawPanelDisabledByDefault(t *testing.T) {
	t.Setenv(envBuzzsawURL, "")
	b := &buzzsawRuntime{inline: true}
	r := b.snapshot()
	if r.Enabled || r.State != buzzsawStateDisabled || !strings.Contains(r.Message, envBuzzsawURL) {
		t.Fatalf("%+v", r)
	}
	t.Setenv(envBuzzsawURL, "ftp://x")
	if r := b.snapshot(); r.Enabled || !strings.Contains(r.Message, "http or https") {
		t.Fatalf("%+v", r)
	}
}

func TestBuzzsawPanelCachesAndKeepsStale(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/panel" || r.URL.Query().Get("repo") != "hivecommons/hive" {
			t.Errorf("unexpected request %s", r.URL)
		}
		if fail.Load() {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"schema_version":"1","merges_per_hr":3}`))
	}))
	defer srv.Close()
	t.Setenv(envBuzzsawURL, srv.URL+"/")
	t.Setenv(envBuzzsawRepo, "")

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	b := &buzzsawRuntime{inline: true, now: func() time.Time { return now }}

	r := b.snapshot()
	if r.State != buzzsawStateReady || len(r.Panel) == 0 || r.Stale {
		t.Fatalf("first: %+v", r)
	}
	b.snapshot()
	if calls.Load() != 1 {
		t.Fatalf("fetched %d times inside the refresh interval", calls.Load())
	}

	fail.Store(true)
	now = now.Add(buzzsawDefaultRefresh)
	r = b.snapshot()
	if r.State != buzzsawStateReady || !r.Stale || !strings.Contains(r.Message, "HTTP 502") {
		t.Fatalf("stale: %+v", r)
	}
	b.snapshot()
	if calls.Load() != 2 {
		t.Fatalf("failed fetch retried inside the interval: %d calls", calls.Load())
	}
}

func TestBuzzsawPanelUnreachableAndBadReply(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"hello":"world"}`))
	}))
	t.Setenv(envBuzzsawURL, srv.URL)
	b := &buzzsawRuntime{inline: true}
	if r := b.snapshot(); r.State != buzzsawStateUnreachable || !strings.Contains(r.Message, "not a Buzzsaw panel") {
		t.Fatalf("%+v", r)
	}
	srv.Close()

	t.Setenv(envBuzzsawURL, srv.URL)
	b = &buzzsawRuntime{inline: true}
	if r := b.snapshot(); r.State != buzzsawStateUnreachable || r.Panel != nil {
		t.Fatalf("%+v", r)
	}
}

func TestBuzzsawRepoStatsCacheAndKeepLastGood(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/repo-stats" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		if fail.Load() {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		w.Write([]byte(`{"schema_version":"1","window_hours":168,"min_samples":5,"repos":[{"repo":"o/one","stages":[]}]}`))
	}))
	defer srv.Close()
	t.Setenv(envBuzzsawURL, srv.URL)
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	b := &buzzsawRuntime{inline: true, now: func() time.Time { return now }}

	doc, at := b.repoStatsSnapshot()
	if len(doc) == 0 || at != now {
		t.Fatalf("first reading: %s at %s", doc, at)
	}
	b.repoStatsSnapshot()
	if calls.Load() != 1 {
		t.Fatalf("fetched %d times inside the refresh interval", calls.Load())
	}

	fail.Store(true)
	now = now.Add(buzzsawDefaultRefresh)
	stale, staleAt := b.repoStatsSnapshot()
	if string(stale) != string(doc) || staleAt != at || b.repoStatsLastErr == "" {
		t.Fatalf("failed refresh lost the last reading: doc=%s at=%s err=%q", stale, staleAt, b.repoStatsLastErr)
	}
	if !json.Valid(stale) {
		t.Fatalf("stale document is not JSON: %s", stale)
	}
}
