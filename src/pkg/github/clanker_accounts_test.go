package github

import (
	"context"
	"encoding/json"
	
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	
)

// --------------------------------------------------------------------------
// ResolveGitHubUser — via httptest
// --------------------------------------------------------------------------

func TestResolveGitHubUser_Success(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/users/testuser", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"id":    int64(12345),
			"login": "testuser",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "testorg", []string{"testrepo"})
	id, login, err := c.ResolveGitHubUser(context.Background(), "testuser")
	if err != nil {
		t.Fatalf("ResolveGitHubUser: %v", err)
	}
	if id != 12345 {
		t.Errorf("id = %d, want 12345", id)
	}
	if login != "testuser" {
		t.Errorf("login = %q, want testuser", login)
	}
}

func TestResolveGitHubUser_EmptyLogin(t *testing.T) {
	c := newTestClient(t, httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make request")
	})), "testorg", []string{"testrepo"})

	_, _, err := c.ResolveGitHubUser(context.Background(), "")
	if err == nil {
		t.Error("expected error for empty login")
	}
	if err.Error() != "empty login" {
		t.Errorf("error = %q, want 'empty login'", err.Error())
	}
}

func TestResolveGitHubUser_WhitespaceLogin(t *testing.T) {
	c := newTestClient(t, httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("should not make request")
	})), "testorg", []string{"testrepo"})

	_, _, err := c.ResolveGitHubUser(context.Background(), "  ")
	if err == nil {
		t.Error("expected error for whitespace login")
	}
	if err.Error() != "empty login" {
		t.Errorf("error = %q, want 'empty login'", err.Error())
	}
}

func TestResolveGitHubUser_NoClient(t *testing.T) {
	var c *Client
	_, _, err := c.ResolveGitHubUser(context.Background(), "testuser")
	if err == nil {
		t.Error("expected error for nil client")
	}
	if err.Error() != "no github client" {
		t.Errorf("error = %q, want 'no github client'", err.Error())
	}
}

func TestResolveGitHubUser_NotFound(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/users/unknownuser", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "Not Found",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "testorg", []string{"testrepo"})
	_, _, err := c.ResolveGitHubUser(context.Background(), "unknownuser")
	if err == nil {
		t.Error("expected error for unknown user")
	}
	if !strings.Contains(err.Error(), "unknown GitHub login") && !strings.Contains(err.Error(), "404 Not Found") {
		t.Errorf("error = %q, want to contain 'unknown GitHub login'", err.Error())
	}
}

func TestResolveGitHubUser_APIError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/users/erroruser", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		json.NewEncoder(w).Encode(map[string]string{
			"message": "Internal Server Error",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "testorg", []string{"testrepo"})
	_, _, err := c.ResolveGitHubUser(context.Background(), "erroruser")
	if err == nil {
		t.Error("expected error for API error")
	}
	if !strings.Contains(err.Error(), "resolving GitHub login") {
		t.Errorf("error = %q, want to contain 'resolving GitHub login'", err.Error())
	}
}

func TestResolveGitHubUser_ZeroID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/users/zeroid", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"id":    int64(0),
			"login": "zeroid",
		})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "testorg", []string{"testrepo"})
	_, _, err := c.ResolveGitHubUser(context.Background(), "zeroid")
	if err == nil {
		t.Error("expected error for zero ID")
	}
	if !strings.Contains(err.Error(), "unknown GitHub login") && !strings.Contains(err.Error(), "404 Not Found") {
		t.Errorf("error = %q, want to contain 'unknown GitHub login'", err.Error())
	}
}

func TestResolveGitHubUser_NilUser(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/users/niluser", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]any{})
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	c := newTestClient(t, server, "testorg", []string{"testrepo"})
	_, _, err := c.ResolveGitHubUser(context.Background(), "niluser")
	if err == nil {
		t.Error("expected error for nil user response")
	}
	if !strings.Contains(err.Error(), "unknown GitHub login") && !strings.Contains(err.Error(), "404 Not Found") {
		t.Errorf("error = %q, want to contain 'unknown GitHub login'", err.Error())
	}
}
