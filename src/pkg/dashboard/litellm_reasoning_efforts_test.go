package dashboard

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const liteLLMEffortModelInfo = `{"data":[
	{"model_name":"gpt-6.2-sol","model_info":{"supported_openai_params":["temperature","reasoning_effort"],"reasoning_effort_levels":[]}},
	{"model_name":"o-custom","model_info":{"reasoning_effort_levels":["minimal","LOW","high","high"]}},
	{"model_name":"plain-model","model_info":{"supported_openai_params":["temperature"]}}
]}`

// TestParseLiteLLMReasoningEfforts pins hivecommons/hive#21416: advertised
// levels win, a model that advertises reasoning_effort with an empty level
// list gets the default levels, and a model without support is absent.
func TestParseLiteLLMReasoningEfforts(t *testing.T) {
	got, err := parseLiteLLMReasoningEfforts(strings.NewReader(liteLLMEffortModelInfo))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	want := map[string][]string{
		"gpt-6.2-sol": {"low", "medium", "high"},
		"o-custom":    {"minimal", "low", "high"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("efforts = %v, want %v", got, want)
	}
}

// TestValidateAgentReasoningEffort_LiteLLMUsesModelCapability pins that the
// server accepts an explicit effort for a litellm agent exactly when the
// selected model advertises it (hivecommons/hive#21416).
func TestValidateAgentReasoningEffort_LiteLLMUsesModelCapability(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/model/info" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, liteLLMEffortModelInfo)
	}))
	defer gw.Close()

	s := NewServer(0, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.SetInferenceEndpoints(map[string][]string{"litellm": {gw.URL + "/v1"}})

	cases := []struct {
		model, effort string
		wantErr       bool
	}{
		{"gpt-6.2-sol", "high", false},
		{"gpt-6.2-sol", "", false},
		{"openai/gpt-6.2-sol", "low", false}, // provider prefix tolerated
		{"gpt-6.2-sol", "xhigh", true},
		{"o-custom", "minimal", false},
		{"o-custom", "medium", true},
		{"plain-model", "high", true},
		{"plain-model", "", false},
	}
	for _, c := range cases {
		err := s.validateAgentReasoningEffort("litellm", c.model, c.effort)
		if (err != nil) != c.wantErr {
			t.Errorf("validateAgentReasoningEffort(litellm, %q, %q) error = %v, wantErr %v", c.model, c.effort, err, c.wantErr)
		}
	}
	if got := s.liteLLMReasoningEffortsForModel("gpt-6.2-sol"); !reflect.DeepEqual(got, []string{"low", "medium", "high"}) {
		t.Fatalf("levels for gpt-6.2-sol = %v, want the default levels", got)
	}
	// Other backends keep their static vocabulary.
	if err := s.validateAgentReasoningEffort("codex", "gpt-6.2-sol", "xhigh"); err != nil {
		t.Fatalf("codex xhigh rejected: %v", err)
	}
}
