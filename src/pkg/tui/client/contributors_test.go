package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestContributorsDecodesFixture decodes testdata/contributors.json, a
// /api/contributors response with sibling keys the client does not model, and
// asserts every modeled field. The two entries share a login on purpose: the
// roster is keyed by contributor ID and must come back as two entries.
func TestContributorsDecodesFixture(t *testing.T) {
	fixture, err := os.ReadFile(filepath.Join("testdata", "contributors.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	var gotPath, gotMethod string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(fixture)
	}))
	defer server.Close()

	got, err := newTestClient(t, server, "t").Contributors(context.Background())
	if err != nil {
		t.Fatalf("Contributors() = %v, want nil", err)
	}
	if gotPath != "/api/contributors" {
		t.Errorf("path = %q, want /api/contributors", gotPath)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("method = %q, want GET", gotMethod)
	}

	task := ContributorTask{TaskID: "t-1", Kind: "issue", Repo: "hivecommons/hive", Number: 101, Title: "Fix the thing"}
	want := ContributorRoster{
		Contributors: []Contributor{
			{
				ContributorID:  "c-001",
				GitHubUsername: "octocat",
				TrustTier:      "trusted",
				Online:         true,
				Active:         true,
				Sessions:       2,
				CurrentTask:    &task,
				ActiveTasks:    []ContributorTask{task},
				PreferredRole:  "builder",
				CLIBackend:     "claude",
				Model:          "opus",
				TasksCompleted: 42,
				TasksFailed:    3,
				LastActive:     "2026-12-12T15:59:00Z",
			},
			{
				ContributorID:  "c-002",
				GitHubUsername: "octocat",
				TrustTier:      "newcomer",
			},
		},
		Pool: &ContributorPool{Active: 1, Online: 1, Registered: 2, PresenceWindow: "15m0s"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Contributors() = %+v, want %+v", got, want)
	}
}

// TestContributorsEmptyRoster: an empty array is a successful read of an
// empty roster, returned as a non-nil empty slice so a caller can tell it from
// the zero value an error returns.
func TestContributorsEmptyRoster(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"contributors":[],"contributorPool":{"registered":0,"presence_window":"15m0s"},"clanker_stats":{}}`))
	}))
	defer server.Close()

	got, err := newTestClient(t, server, "t").Contributors(context.Background())
	if err != nil {
		t.Fatalf("Contributors() = %v, want nil", err)
	}
	if got.Contributors == nil || len(got.Contributors) != 0 {
		t.Errorf("Contributors = %#v, want a non-nil empty slice", got.Contributors)
	}
	if got.Pool == nil || got.Pool.PresenceWindow != "15m0s" {
		t.Errorf("Pool = %+v, want the decoded summary", got.Pool)
	}
}

// TestContributorsMissingArrayIsAnError: a 200 without a contributors array is
// not the roster, and must not read as an empty one.
func TestContributorsMissingArrayIsAnError(t *testing.T) {
	for _, body := range []string{`{}`, `{"contributors":null}`} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		got, err := newTestClient(t, server, "t").Contributors(context.Background())
		server.Close()
		if !errors.Is(err, errContributorRosterMissing) {
			t.Errorf("body %s: error = %v, want errContributorRosterMissing", body, err)
		}
		if !reflect.DeepEqual(got, ContributorRoster{}) {
			t.Errorf("body %s: Contributors() = %+v, want the zero value on error", body, got)
		}
	}
}

// TestContributorsNonOKReturnsAPIError is the error path: a typed *APIError
// naming the path, and a zero roster.
func TestContributorsNonOKReturnsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"Token migration failed; retry"}`))
	}))
	defer server.Close()

	got, err := newTestClient(t, server, "t").Contributors(context.Background())
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("Contributors() error = %v (%T), want *APIError", err, err)
	}
	if apiErr.StatusCode != http.StatusConflict {
		t.Errorf("StatusCode = %d, want %d", apiErr.StatusCode, http.StatusConflict)
	}
	if apiErr.Path != "/api/contributors" {
		t.Errorf("Path = %q, want /api/contributors", apiErr.Path)
	}
	if !reflect.DeepEqual(got, ContributorRoster{}) {
		t.Errorf("Contributors() = %+v, want the zero value on error", got)
	}
}
