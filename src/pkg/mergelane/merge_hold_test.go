package mergelane

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	ghub "github.com/hivecommons/hive/pkg/github"
)

// The serialized lane reads the labels once more before its merge call
// (hivecommons/hive#28402).
func TestRESTGitHubMergeRefusesAHold(t *testing.T) {
	for _, label := range []string{"hold", "do-not-merge/hold", "do-not-merge/needs-docs", "hive-pause/h1"} {
		merges := 0
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/merge") {
				merges++
			}
			_, _ = w.Write([]byte(`{"number":7,"title":"fix: handle nil config","merged":true,"sha":"m7","labels":[{"name":"` + label + `"}]}`))
		}))
		client := ghub.NewClient("token", "acme", []string{"widgets"}, nil, api.URL)
		client.SetHoldLabels([]string{"hive-pause/h1"})
		_, err := (&RESTGitHub{Client: func() *ghub.Client { return client }}).Merge(context.Background(), testRepo, 7, "h1")
		api.Close()
		var held *ghub.MergeHoldError
		if merges != 0 || !errors.As(err, &held) || held.Label != label {
			t.Errorf("%s: merges = %d, err = %v; want the hold named and no merge", label, merges, err)
		}
	}
}
