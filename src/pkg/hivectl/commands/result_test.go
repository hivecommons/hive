package commands

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// decodeOneResult requires stdout to hold exactly one hive.result/v1 object.
func decodeOneResult(t *testing.T, stdout string) commandResult {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(stdout))
	var res commandResult
	if err := dec.Decode(&res); err != nil {
		t.Fatalf("stdout is not a result object: %v\n%s", err, stdout)
	}
	if dec.More() {
		t.Fatalf("stdout carries more than one value:\n%s", stdout)
	}
	if res.Schema != resultSchema {
		t.Fatalf("schema = %q, want %q", res.Schema, resultSchema)
	}
	return res
}

func TestHivesUseJSONReportsChangeAndNoop(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	if err := h.run(t, "", "-o", "json", "hives", "use", "other"); err != nil {
		t.Fatalf("hives use: %v", err)
	}
	res := decodeOneResult(t, h.out.String())
	if !res.OK || !res.Changed || res.Command != "hives use" || res.Target != "other" || res.Error != nil || res.Warnings == nil {
		t.Fatalf("switch result = %+v", res)
	}
	if !strings.Contains(h.errs.String(), "Active hive is now") {
		t.Fatalf("human text did not move to stderr: %q", h.errs.String())
	}

	if err := h.run(t, "", "-o", "json", "hives", "use", "other"); err != nil {
		t.Fatalf("hives use again: %v", err)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || res.Changed {
		t.Fatalf("no-op result = %+v, want ok and unchanged", res)
	}
}

func TestMutatingJSONFailureMatchesExitCode(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	for _, tc := range []struct {
		name string
		args []string
		code string
	}{
		{"unknown hive", []string{"-o", "json", "hives", "use", "nope"}, "failure"},
		{"missing argument", []string{"-o", "json", "hives", "remove"}, "usage"},
		{"bad flag value", []string{"-o", "json", "hives", "hub", "follow", "x", "--mode", "sometimes"}, "usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := h.run(t, "", tc.args...)
			if err == nil {
				t.Fatal("command succeeded")
			}
			res := decodeOneResult(t, h.out.String())
			if res.OK || res.Changed || res.Error == nil || res.Error.Code != tc.code || res.Error.Code != errorCode(err) || res.Error.Message == "" {
				t.Fatalf("result = %+v (error %+v), want code %s", res, res.Error, tc.code)
			}
		})
	}
}

func TestHivesRemoveJSONDeclinedPromptGoesToStderr(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())

	if err := h.run(t, "no\n", "-o", "json", "hives", "remove", "acme"); err != nil {
		t.Fatalf("hives remove: %v", err)
	}
	res := decodeOneResult(t, h.out.String())
	if !res.OK || res.Changed || res.Target != "acme" {
		t.Fatalf("declined remove = %+v", res)
	}
	if !strings.Contains(h.errs.String(), "Type the hive name to confirm") {
		t.Fatalf("prompt not on stderr: %q", h.errs.String())
	}
	if len(h.profiles(t).Profiles) != 2 {
		t.Fatal("declined remove removed a profile")
	}
}

func TestHivesReissueJSONCarriesWarnings(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	// A legacy hub answers without a contributor id, so hivectl cannot tell
	// whether the active acme profile shares the rotated credential.
	h.reissuer.result = hubRegistration{RegistrationToken: "new"}

	if err := h.run(t, "", "-o", "json", "hives", "reissue", "fresh", "--hub", "wss://acme.example/contribute"); err != nil {
		t.Fatalf("hives reissue: %v", err)
	}
	res := decodeOneResult(t, h.out.String())
	if !res.OK || len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "cannot verify whether the active profile") {
		t.Fatalf("reissue result = %+v; stderr %q", res, h.errs.String())
	}
}

func TestContributeLoginJSONTargetsActiveProfile(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "-o", "json", "contribute", "login"); err != nil {
		t.Fatalf("contribute login: %v", err)
	}
	if res := decodeOneResult(t, h.out.String()); !res.OK || !res.Changed || res.Command != "contribute login" || res.Target != "acme" {
		t.Fatalf("login result = %+v", res)
	}
}

func TestContributeTokensRevokeJSON(t *testing.T) {
	status := http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"revoked":1}`))
	}))
	defer server.Close()

	stdout, _, err := execute(t, server, "", "-o", "json", "contribute", "tokens", "revoke", "--all", "--yes")
	if err != nil {
		t.Fatal(err)
	}
	res := decodeOneResult(t, stdout)
	data, _ := res.Data.(map[string]any)
	if !res.OK || res.Target != "all" || data["revoked"] != float64(1) {
		t.Fatalf("revoke result = %+v", res)
	}

	status = http.StatusForbidden
	stdout, _, err = execute(t, server, "", "-o", "json", "contribute", "tokens", "revoke", "alice")
	if ExitCode(err) != ExitAuth {
		t.Fatalf("exit code = %d (%v), want %d", ExitCode(err), err, ExitAuth)
	}
	if res := decodeOneResult(t, stdout); res.OK || res.Target != "alice" || res.Error == nil || res.Error.Code != "auth" {
		t.Fatalf("refused revoke = %+v", res)
	}
}

func TestMutatingTableOutputUnchanged(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHives())
	if err := h.run(t, "", "hives", "use", "other"); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h.out.String(), "✓ Active hive is now") || bytes.Contains(h.out.Bytes(), []byte(resultSchema)) {
		t.Fatalf("table output = %q", h.out.String())
	}
}

func TestHivesListJSONIncludesRelays(t *testing.T) {
	h := newHivesHarness(t)
	h.seed(t, twoHivesWithRelay())
	if err := h.run(t, "", "-o", "json", "hives", "list"); err != nil {
		t.Fatalf("hives list: %v", err)
	}
	var rows []hivesListRow
	if err := json.Unmarshal(h.out.Bytes(), &rows); err != nil {
		t.Fatalf("decode %q: %v", h.out.String(), err)
	}
	byName := map[string]hivesListRow{}
	for _, row := range rows {
		byName[row.Name] = row
	}
	want := hivesListRelay{Name: "acme-opus", Backend: "claude", Model: "claude-opus-4-6", Effort: "high"}
	if relays := byName["acme"].Relays; len(relays) != 1 || relays[0] != want {
		t.Fatalf("acme relays = %+v", relays)
	}
	if relays := byName["other"].Relays; relays == nil || len(relays) != 0 {
		t.Fatalf("other relays = %#v, want an empty list", relays)
	}
	if !strings.Contains(h.out.String(), `"relays": []`) {
		t.Fatalf("a hive without relays must list none, not omit the field:\n%s", h.out.String())
	}
}
