package spekmarker

import (
	"reflect"
	"strings"
	"testing"
)

// The labels block round-trips, cannot be closed by a label, and an RFC
// without one reads as not found (hivecommons/hive#23699).
func TestLabelsBlockRoundTrips(t *testing.T) {
	if got, err := FormatLabels(nil); err != nil || got != "" {
		t.Fatalf("FormatLabels(nil) = %q, %v; want \"\", nil", got, err)
	}
	block, err := FormatLabels([]string{"v6", "release/next", "a-->b"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(block, "-->") != 1 || !strings.HasSuffix(block, "-->") {
		t.Fatalf("a label closed the comment early: %q", block)
	}
	body := "The spec.\n\n<!-- spek:plan\n{}\n-->\n\n" + block + "\n\n---\nnote"
	got, found, err := ParseLabels(body)
	if !found || err != nil || !reflect.DeepEqual(got, []string{"v6", "release/next", "a-->b"}) {
		t.Fatalf("ParseLabels = %v found:%v err:%v", got, found, err)
	}
	if _, found, _ := ParseLabels("The spec.\n\n<!-- spek:plan\n{}\n-->"); found {
		t.Fatal("a body without a labels block must read as not found")
	}
	for name, bad := range map[string]string{
		"unterminated":  "<!-- spek:labels\n{\"version\":1,\"labels\":[\"v6\"]}",
		"wrong version": "<!-- spek:labels\n{\"version\":2,\"labels\":[\"v6\"]}\n-->",
		"unknown field": "<!-- spek:labels\n{\"version\":1,\"labels\":[],\"x\":1}\n-->",
	} {
		if _, found, err := ParseLabels(bad); !found || err == nil {
			t.Errorf("%s: found:%v err:%v, want found with an error", name, found, err)
		}
	}
}
