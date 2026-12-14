package dashboard

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

// The dashboard probes every built-in inference backend on load. On a hive
// with no gateway configured, litellm/openrouter/watsonx have no registered
// endpoint; the old 404 answer was logged by the browser as a console error
// on every load even though nothing was wrong. These tests pin the quiet
// contract: a KNOWN-but-unconfigured backend answers 200 with configured:false
// (the SPA reads that exactly like the old 404: not a discovery result), an
// unknown name still 404s, and the Cline no-catalog notice is marked expected
// so it is not surfaced as a per-load discovery failure.

func inferenceQuietServer(t *testing.T) *Server {
	t.Helper()
	s := NewServer(0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.deps = &Dependencies{Config: &config.Config{}}
	return s
}

// inferenceModelsMux routes the handler through a real pattern so the
// {backend} path value resolves (handleInferenceModels reads PathValue, which
// is empty on an unrouted request).
func inferenceModelsMux(s *Server) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/inference/models/{backend}", s.handleInferenceModels)
	return mux
}

func TestInferenceModelsUnconfiguredBackendAnswersConfiguredFalse(t *testing.T) {
	s := inferenceQuietServer(t)
	mux := inferenceModelsMux(s)
	for _, backend := range []string{"litellm", "openrouter", "watsonx", "vllm", "llm-d"} {
		req := httptest.NewRequest(http.MethodGet, "/api/inference/models/"+backend, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200 (a known backend with no endpoint is the normal unconfigured case): %s",
				backend, w.Code, w.Body.String())
			continue
		}
		var body struct {
			Backend    string   `json:"backend"`
			Models     []string `json:"models"`
			Fallback   bool     `json:"fallback"`
			Configured *bool    `json:"configured"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Errorf("%s: decode: %v", backend, err)
			continue
		}
		if body.Configured == nil || *body.Configured {
			t.Errorf("%s: configured = %v, want explicit false", backend, body.Configured)
		}
		if len(body.Models) != 0 {
			t.Errorf("%s: models = %v, want none (an unconfigured backend must not offer the static aliases as if discovered)", backend, body.Models)
		}
		if body.Fallback {
			t.Errorf("%s: fallback = true, want false (the SPA must not read this as a discovery result)", backend)
		}
	}
}

func TestInferenceModelsUnknownBackendStill404(t *testing.T) {
	s := inferenceQuietServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/inference/models/not-a-backend", nil)
	w := httptest.NewRecorder()
	inferenceModelsMux(s).ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown backend: status = %d, want 404", w.Code)
	}
}

func TestBackendsConfigClineNoticeIsExpectedNotFailure(t *testing.T) {
	s := inferenceQuietServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/config/backends", nil)
	w := httptest.NewRecorder()
	s.handleBackends(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/config/backends = %d: %s", w.Code, w.Body.String())
	}
	var entries []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &entries); err != nil {
		t.Fatalf("decode backends: %v", err)
	}
	var cline map[string]any
	for _, e := range entries {
		if e["id"] == "cline" {
			cline = e
		}
	}
	if cline == nil {
		t.Fatal("no cline entry in /api/config/backends")
	}
	if _, ok := cline["discovery"]; ok {
		t.Errorf("cline entry carries a discovery block (%v); having no catalog command is a property of the backend, not a failed probe", cline["discovery"])
	}
	notice, _ := cline["notice"].(map[string]any)
	if notice == nil {
		t.Fatalf("cline entry has no notice: %v", cline)
	}
	if notice["class"] != "nocatalog" {
		t.Errorf("cline notice class = %v, want nocatalog", notice["class"])
	}
	if expected, _ := notice["expected"].(bool); !expected {
		t.Errorf("cline notice expected = %v, want true (logged once at info, not warned per load)", notice["expected"])
	}
	if detail, _ := notice["detail"].(string); !strings.Contains(detail, "Cline has no CLI model-catalog command") {
		t.Errorf("cline notice detail = %v, want the no-catalog explanation", notice["detail"])
	}
}
