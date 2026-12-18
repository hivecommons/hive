package github

import (
	"strings"
	"testing"
)

// hivecommons/hive#22516: a hive-opened PR or issue names the hive build that
// wrote it, additively at the end of the existing `-- hive:` trailer.
func TestAttributionTrailerCarriesHiveVersion(t *testing.T) {
	m := InvocationMeta{Agent: "scanner", Backend: "claude", Model: "claude-sonnet-5-5", HiveVersion: "6.112.0-3-ga3317fd3a"}
	want := "-- hive: agent=scanner backend=claude model=claude-sonnet-5-5 hive_version=6.112.0-3-ga3317fd3a"
	if got := m.Trailer(); got != want {
		t.Fatalf("Trailer() = %q, want %q", got, want)
	}
	body := AppendTrailer("Fixes the thing.\n\nCloses #1", m)
	if !strings.HasSuffix(body, want) {
		t.Fatalf("AppendTrailer did not end with the versioned trailer: %q", body)
	}
	got, ok := ParseAttributionTrailer(body)
	if !ok {
		t.Fatal("expected trailer")
	}
	if got.HiveVersion != m.HiveVersion {
		t.Fatalf("parsed HiveVersion = %q, want %q", got.HiveVersion, m.HiveVersion)
	}
}

func TestAttributionTrailerWithoutHiveVersionIsUnchanged(t *testing.T) {
	m := InvocationMeta{Agent: "scanner", Backend: "claude", Model: "claude-sonnet-5-5"}
	if got := m.Trailer(); strings.Contains(got, "hive_version") {
		t.Fatalf("empty HiveVersion must be omitted, got %q", got)
	}
	got, ok := ParseAttributionTrailer("-- hive: agent=scanner backend=claude model=claude-sonnet-5-5")
	if !ok || got.HiveVersion != "" {
		t.Fatalf("legacy trailer must parse with empty HiveVersion, got %+v ok=%v", got, ok)
	}
}

func TestResolvedAttributionMetaKeepsHiveVersion(t *testing.T) {
	c := &Client{}
	c.SetAttributionResolver(func(agent string) InvocationMeta {
		return InvocationMeta{Agent: agent, Backend: "claude", HiveVersion: "6.112.0"}
	})
	if got := c.attributionMeta("scanner").Trailer(); !strings.HasSuffix(got, " hive_version=6.112.0") {
		t.Fatalf("resolved trailer = %q, want it to end with hive_version=6.112.0", got)
	}
}
