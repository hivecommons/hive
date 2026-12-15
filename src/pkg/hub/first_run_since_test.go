package hub

import "testing"

// firstRunSince starts the spoke's 24h first-run countdown at the claim time,
// never at pool-seeding time: a placeholder can wait in the pool for days.
func TestFirstRunSince(t *testing.T) {
	cases := []struct {
		name string
		h    *SaaSHive
		want string
	}{
		{"nil", nil, ""},
		{"no timestamps", &SaaSHive{}, ""},
		{"pool placeholder uses created_at", &SaaSHive{CreatedAt: "2026-12-01T00:00:00Z"}, "2026-12-01T00:00:00Z"},
		{"claimed hive uses assigned_at", &SaaSHive{CreatedAt: "2026-12-01T00:00:00Z", AssignedAt: "2026-12-11T09:30:00Z"}, "2026-12-11T09:30:00Z"},
		{"whitespace is not a timestamp", &SaaSHive{CreatedAt: "  ", AssignedAt: ""}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := firstRunSince(tc.h); got != tc.want {
				t.Fatalf("firstRunSince = %q, want %q", got, tc.want)
			}
		})
	}
}
