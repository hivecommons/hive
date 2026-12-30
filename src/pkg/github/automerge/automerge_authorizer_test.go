package automerge

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// TestNewMergerAuthorizer covers the merger-tier gate handed to the auto-merge
// sweep (SetMergerAuthorizer): only allowlisted users at merger tier or above
// may queue other people's PRs. Everything ambiguous fails closed.
func TestNewMergerAuthorizer(t *testing.T) {
	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{
		"olivia:owner",
		"mia:merger",
		"walt:read-write",
		"rhea:read",
	}
	authz := NewMergerAuthorizer(cfg)

	tests := []struct {
		name  string
		login string
		want  bool
	}{
		{"merger tier allowed", "mia", true},
		{"owner tier allowed (at least merger)", "olivia", true},
		{"read-write tier denied", "walt", false},
		{"read tier denied", "rhea", false},
		{"unknown login denied", "mallory", false},
		{"empty login denied", "", false},
		{"whitespace login denied", "   ", false},
		{"case-insensitive match", "MIA", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := authz(tt.login); got != tt.want {
				t.Errorf("NewMergerAuthorizer(cfg)(%q) = %v, want %v", tt.login, got, tt.want)
			}
		})
	}

	t.Run("nil config denies everyone", func(t *testing.T) {
		if NewMergerAuthorizer(nil)("olivia") {
			t.Error("nil config must fail closed")
		}
	})
}

// TestNewTrustedAuthorizer covers the trusted-author gate: a login is trusted
// only when it is allowlisted AND holds at least the caller's required role,
// with the matched role returned for audit comments. Everything ambiguous
// fails closed.
func TestNewTrustedAuthorizer(t *testing.T) {
	cfg := &config.Config{}
	cfg.Dashboard.AuthorizedUsers = []string{
		"olivia:owner",
		"mia:merger",
		"walt:read-write",
	}
	authz := NewTrustedAuthorizer(cfg)

	tests := []struct {
		name        string
		login       string
		requireRole string
		wantAllowed bool
		wantRole    string
	}{
		{"merger meets merger bar", "mia", config.RoleMerger, true, config.RoleMerger},
		{"owner exceeds merger bar keeps own role", "olivia", config.RoleMerger, true, config.RoleOwner},
		{"merger below owner bar denied", "mia", config.RoleOwner, false, ""},
		{"read-write below merger bar denied", "walt", config.RoleMerger, false, ""},
		{"unknown login denied", "mallory", config.RoleMerger, false, ""},
		{"empty login denied", "", config.RoleMerger, false, ""},
		{"whitespace login denied", "   ", config.RoleOwner, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := authz(tt.login, tt.requireRole)
			if got.Allowed != tt.wantAllowed || got.Role != tt.wantRole {
				t.Errorf("NewTrustedAuthorizer(cfg)(%q, %q) = %+v, want allowed=%v role=%q",
					tt.login, tt.requireRole, got, tt.wantAllowed, tt.wantRole)
			}
		})
	}

	t.Run("nil config denies everyone", func(t *testing.T) {
		if got := NewTrustedAuthorizer(nil)("olivia", config.RoleOwner); got.Allowed {
			t.Error("nil config must fail closed")
		}
	})
}
