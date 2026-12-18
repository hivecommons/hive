package forge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestGiteaItemLabels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/repos/acme/app/issues/7" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"state":"closed","labels":[{"name":"hold"},{"name":"hive-pause/h1"}]}`))
	}))
	defer srv.Close()
	f, err := newGiteaFamilyForge(KindForgejo, "token", Options{BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	labels, err := f.ItemLabels(context.Background(), "acme/app", 7)
	if err != nil || !reflect.DeepEqual(labels, []string{"hold", "hive-pause/h1"}) {
		t.Fatalf("labels=%v error=%v", labels, err)
	}
}
