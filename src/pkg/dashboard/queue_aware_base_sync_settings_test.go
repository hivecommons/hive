package dashboard

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

func TestQueueAwareBaseSyncSetting(t *testing.T) {
	s := covApiServer(t)
	readMode := func() string {
		t.Helper()
		rec := doPut(s, "/api/config/auto-merge", map[string]any{})
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT {}: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			Mode string `json:"queue_aware_base_sync"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out.Mode
	}
	if got := readMode(); got != config.QueueAwareBaseSyncShadow {
		t.Fatalf("default mode = %q, want shadow", got)
	}
	if rec := doPut(s, "/api/config/auto-merge", map[string]any{"queue_aware_base_sync": "Enforce"}); rec.Code != http.StatusOK {
		t.Fatalf("PUT enforce: %d %s", rec.Code, rec.Body.String())
	}
	if got := s.deps.Config.AutoMerge.QueueAwareBaseSync; got != config.QueueAwareBaseSyncEnforce {
		t.Fatalf("saved mode = %q, want enforce", got)
	}
	if got := readMode(); got != config.QueueAwareBaseSyncEnforce {
		t.Fatalf("response mode = %q, want enforce", got)
	}
	for _, bad := range []string{"", "always"} {
		if rec := doPut(s, "/api/config/auto-merge", map[string]any{"queue_aware_base_sync": bad}); rec.Code != http.StatusBadRequest {
			t.Fatalf("PUT %q: %d, want 400", bad, rec.Code)
		}
	}
	if got := s.deps.Config.AutoMerge.QueueAwareBaseSync; got != config.QueueAwareBaseSyncEnforce {
		t.Fatalf("invalid PUT changed mode to %q", got)
	}
}
