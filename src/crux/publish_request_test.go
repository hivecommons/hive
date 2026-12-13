package crux

import (
	"reflect"
	"strings"
	"testing"
)

func TestValidateUserSessionPublishBlockedBy(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		got, err := ValidateUserSessionPublishBlockedBy(nil, nil)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})

	t.Run("valid DAG deduplicates in order", func(t *testing.T) {
		// Child 0 depends on 1 (forward reference, so outer loop skips already-visited 1);
		// child 2 depends on 0 and 1 (diamond DAG hitting state==2) with duplicates.
		got, err := ValidateUserSessionPublishBlockedBy(nil, [][]int{
			{1},
			nil,
			{1, 0, 1, 0},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := [][]int{
			{1},
			nil,
			{1, 0},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	tooMany := make([]int, UserSessionPublishMaxBlockedBy+1)
	cases := []struct {
		name     string
		rfc      []int
		children [][]int
		wantErr  string
	}{
		{
			name:     "rfc blocked_by rejected",
			rfc:      []int{0},
			children: [][]int{nil},
			wantErr:  "rfc cannot have blocked_by",
		},
		{
			name:     "exceeds max blocked_by",
			children: [][]int{tooMany},
			wantErr:  "too many entries",
		},
		{
			name:     "negative index",
			children: [][]int{{-1}},
			wantErr:  "out of range",
		},
		{
			name:     "index >= len(children)",
			children: [][]int{{1}},
			wantErr:  "out of range",
		},
		{
			name:     "self reference",
			children: [][]int{{0}},
			wantErr:  "cannot reference itself",
		},
		{
			name:     "direct two-node cycle",
			children: [][]int{{1}, {0}},
			wantErr:  "cycle",
		},
		{
			name:     "indirect cycle propagated through recursive visit",
			children: [][]int{{1}, {2}, {1}},
			wantErr:  "cycle",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateUserSessionPublishBlockedBy(tc.rfc, tc.children)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}
