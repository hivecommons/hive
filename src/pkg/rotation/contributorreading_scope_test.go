package rotation

import (
	"encoding/json"
	"testing"
)

// hivecommons/hive#26660: the published reading names the model a window
// limits, so the relay can leave out a window for a model it does not run.
func TestContributorReadingCarriesWindowModel(t *testing.T) {
	h, err := claudeHeadroom("anthropic", 80, []byte(`{"limits":[
		{"kind":"weekly_all","percent":71,"scope":null},
		{"kind":"weekly_scoped","percent":100,"scope":{"model":{"id":null,"display_name":"Fable"},"surface":null}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	// limit_name is not a model, so it is not published.
	h.Limits = append(h.Limits, LimitWindow{ID: "luna", Kind: "weekly", PctRemaining: 5, Scope: map[string]string{"model": "gpt-5.6-luna", "limit_name": "Luna"}})
	got, err := json.Marshal(HeadroomToContributorReading(h).Limits)
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"id":"weekly_all","kind":"weekly","pct_remaining":29},` +
		`{"id":"weekly_scoped","kind":"weekly_scoped","pct_remaining":0,"scope":{"model":"Fable"}},` +
		`{"id":"luna","kind":"weekly","pct_remaining":5,"scope":{"model":"gpt-5.6-luna"}}]`
	if string(got) != want {
		t.Errorf("published windows = %s, want %s", got, want)
	}
}
