package adminmcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// A page cut by the text cap must not skip the entries the cut dropped:
// next_offset has to point at the first dropped entry.
func TestEncodeResultTruncatedPageKeepsNextOffsetAtFirstDroppedEntry(t *testing.T) {
	const limit = 50
	items := make([]any, 0, limit)
	for i := 0; i < limit; i++ {
		items = append(items, map[string]any{"number": 50 + i, "pad": strings.Repeat("row text ", MaxTextBytes/limit/9+250)})
	}
	b, err := EncodeResult(map[string]any{"items": items, "offset": 50, "next_offset": 100, "matched": 165})
	if err != nil {
		t.Fatal(err)
	}
	var env struct {
		Data struct {
			Items          []map[string]any `json:"items"`
			ItemsTruncated bool             `json:"items_truncated"`
			Offset         int              `json:"offset"`
			NextOffset     int              `json:"next_offset"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		t.Fatal(err)
	}
	if !env.Data.ItemsTruncated || len(env.Data.Items) == 0 || len(env.Data.Items) >= limit {
		t.Fatalf("setup: items_truncated=%v with %d items, want a page cut to fewer than %d", env.Data.ItemsTruncated, len(env.Data.Items), limit)
	}
	if want := env.Data.Offset + len(env.Data.Items); env.Data.NextOffset != want {
		t.Fatalf("next_offset = %d after the text cap kept %d of %d items from offset %d, want %d: following it skips %d entries", env.Data.NextOffset, len(env.Data.Items), limit, env.Data.Offset, want, env.Data.NextOffset-want)
	}
}
