package dashboard

import (
	"errors"
	"reflect"
	"testing"
)

func TestParseOpencodeModels(t *testing.T) {
	out := "\nopencode/hy4-flash-free\nINFO  some banner line\nanthropic/claude-sonnet-5-5\n  openrouter/x/y \n"
	got := parseOpencodeModels(out)
	want := []string{"opencode/hy4-flash-free", "anthropic/claude-sonnet-5-5", "openrouter/x/y"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestDiscoverOpencodeModelsFallback(t *testing.T) {
	tests := []struct {
		name     string
		probe    func() ([]string, error)
		fallback bool
		models   []string
	}{
		{"probe error", func() ([]string, error) { return nil, errors.New("no binary") }, true, nil},
		{"empty probe", func() ([]string, error) { return nil, nil }, true, nil},
		{"live probe", func() ([]string, error) { return []string{"opencode/a", "opencode/a", "x/b"}, nil }, false, []string{"opencode/a", "x/b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &Server{}
			r := s.discoverOpencodeModels(tt.probe)
			if r.fallback != tt.fallback || !reflect.DeepEqual(r.models, tt.models) {
				t.Fatalf("got %+v, want fallback=%t models=%v", r, tt.fallback, tt.models)
			}
		})
	}
}
