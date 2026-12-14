package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestGiteaFamilyRefusesTokenOverPlainHTTP pins GHSA-h442-p836-5vh3: the
// Gitea/Forgejo REST adapter must not put a long-lived access token on a plain
// http request to anything but a loopback host. The git path already refuses
// the same URL (pushbroker.NormalizeForgeBaseURL); this is the REST half.
func TestGiteaFamilyRefusesTokenOverPlainHTTP(t *testing.T) {
	cases := []struct {
		name       string
		kind       Kind
		token      string
		baseURL    string
		wantErr    string
		wantNoErrs bool
	}{
		{
			name:    "forgejo token to a remote http host is refused",
			kind:    KindForgejo,
			token:   "fj-token",
			baseURL: "http://forgejo.example.com:3000",
			wantErr: "Forgejo refuses to send FORGEJO_TOKEN over plain http to forgejo.example.com:3000; use https or a loopback host",
		},
		{
			name:    "gitea token to a remote http host is refused",
			kind:    KindGitea,
			token:   "gt-token",
			baseURL: "http://gitea.example.com",
			wantErr: "Gitea refuses to send GITEA_TOKEN over plain http to gitea.example.com; use https or a loopback host",
		},
		{
			name:    "forgejo token to an https host is sent",
			kind:    KindForgejo,
			token:   "fj-token",
			baseURL: "https://forgejo.example.com",
		},
		{
			name:    "forgejo token to an http loopback IP is allowed",
			kind:    KindForgejo,
			token:   "fj-token",
			baseURL: "http://127.0.0.1:3000",
		},
		{
			name:    "forgejo token to an http IPv6 loopback is allowed",
			kind:    KindForgejo,
			token:   "fj-token",
			baseURL: "http://[::1]:3000",
		},
		{
			name:    "forgejo token to http localhost is allowed",
			kind:    KindForgejo,
			token:   "fj-token",
			baseURL: "http://localhost:3000",
		},
		{
			name:    "no token to a remote http host is unchanged",
			kind:    KindForgejo,
			baseURL: "http://forgejo.example.com:3000",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newGiteaFamilyForge(tc.kind, tc.token, Options{BaseURL: tc.baseURL})
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("newGiteaFamilyForge(%s, %q): got nil, want %q", tc.kind, tc.baseURL, tc.wantErr)
				}
				if err.Error() != tc.wantErr {
					t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("newGiteaFamilyForge(%s, %q): %v", tc.kind, tc.baseURL, err)
			}
		})
	}
}

// TestForgejoTokenSentOverHTTPS confirms the fix does not touch the https
// path: the token still rides the Authorization header.
func TestForgejoTokenSentOverHTTPS(t *testing.T) {
	var gotAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(giteaRepoJSON))
	}))
	defer srv.Close()

	f, err := newForgejoForge("fj-token", Options{BaseURL: srv.URL, Org: "hivecommons"})
	if err != nil {
		t.Fatalf("newForgejoForge: %v", err)
	}
	f.http = srv.Client()
	if _, err := f.GetRepo(context.Background(), "hive"); err != nil {
		t.Fatalf("GetRepo: %v", err)
	}
	if gotAuth != "token fj-token" {
		t.Fatalf("Authorization = %q, want %q", gotAuth, "token fj-token")
	}
	if !strings.HasPrefix(srv.URL, "https://") {
		t.Fatalf("test server URL = %q, want https", srv.URL)
	}
}
