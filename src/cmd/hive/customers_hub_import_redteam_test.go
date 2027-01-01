package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	spoke "github.com/hivecommons/hive/pkg/hub/spoke"
)

// Red team, surface S09 (data leaving the hive). The customer match channel
// must be bound to the hub the spoke was configured with: a hostile or
// compromised hub answering the match POST with a redirect must not steer the
// spoke's request — its heartbeat bearer and its customers' login hashes — to
// another host, and the answer served at that host must never be decoded as a
// match reply that could write customer profile fields. customersHubClient
// pins this by never following a redirect; a 3xx is an error, not a reply.
func TestCustomersHubMatcherRedirectIsRefusedNotFollowed(t *testing.T) {
	t.Setenv(spoke.EnvHeartbeatKey, "bearer-1")
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		t.Errorf("the redirect was followed: %s %s reached the redirect target", r.Method, r.URL.Path)
		_, _ = w.Write([]byte(`{"matches":[{"match_hash":"h1","real_name":"Redirected Name"}]}`))
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bearer-1" {
			t.Errorf("bearer = %q, want the spoke heartbeat bearer", r.Header.Get("Authorization"))
		}
		http.Redirect(w, r, target.URL+"/elsewhere", http.StatusFound)
	}))
	defer redirector.Close()

	_, err := (customersHubMatcher{hubURL: redirector.URL, hiveID: "hive-a"}).Match(context.Background(), []string{"h1"})
	if err == nil {
		t.Fatal("a redirect answer must be an error, not a decoded match reply")
	}
	if hits.Load() != 0 {
		t.Fatalf("the redirect was followed to another host: %d requests", hits.Load())
	}
}
