package prstage

import (
	"slices"
	"testing"
)

func TestUnfinishedRuns(t *testing.T) {
	for _, tc := range []struct {
		reason string
		names  []string
		ok     bool
	}{
		{"ci-failed-run:Link check=cancelled", []string{"Link check"}, true},
		{"ci-failed-run:Link check=cancelled,viewport=timed_out", []string{"Link check", "viewport"}, true},
		{"ci-failed-run:a=cancelled,b=stale,c=cancelled,+2", []string{"a", "b", "c"}, true},
		{"ci-failed-run:build (os=linux)=cancelled", []string{"build (os=linux)"}, true},
		{"ci-failed-run:Link check=cancelled,test=failure", nil, false},
		{"ci-failed-run:", nil, false},
		{"check-failure", nil, false},
	} {
		names, ok := UnfinishedRuns(tc.reason)
		if ok != tc.ok || !slices.Equal(names, tc.names) {
			t.Errorf("UnfinishedRuns(%q) = %v, %v, want %v, %v", tc.reason, names, ok, tc.names, tc.ok)
		}
	}
}
