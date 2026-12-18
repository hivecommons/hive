package prosefilter

import (
	"encoding/json"
	"testing"
)

func TestNeutralizeSlashCommands(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"lgtm alone", "/lgtm", `\/lgtm`},
		{"approve first line", "/approve\n\nPosted by @someone", "\\/approve\n\nPosted by @someone"},
		{"indented hold", "  /hold", `  \/hold`},
		{"retest with args", "/retest pull-hive-e2e", `\/retest pull-hive-e2e`},
		{"hive decision", "/hive decision approve", `\/hive decision approve`},
		{"nbsp indent", " /approve", " \\/approve"},
		{"absolute path is prose", "/var/run/x is missing", "/var/run/x is missing"},
		{"slash mid-line", "use /lgtm later", "use /lgtm later"},
		{"later line", "note\n/ok-to-test\nmore", "note\n\\/ok-to-test\nmore"},
		{"crlf line", "/lgtm\r\nok", "\\/lgtm\r\nok"},
		{"lone carriage return separator", "ok\r/approve\rmore", "ok\r\\/approve\rmore"},
		{"several commands", "/hold\n\n/retest\n", "\\/hold\n\n\\/retest\n"},
		{"trailing newline kept", "/lgtm\n", "\\/lgtm\n"},
		{"slash then digit", "/1 of 3", "/1 of 3"},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NeutralizeSlashCommands(tc.in); got != tc.want {
				t.Fatalf("NeutralizeSlashCommands(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestNeutralizeSlashCommandsJSON(t *testing.T) {
	in := []byte(`{"title":"/lgtm","body":"/approve\nok","comments":[{"body":"/hold","path":"/a/b"}],"n":1.50}`)
	out, st := NeutralizeSlashCommandsJSON(in, Keys{"body": Prose, "title": Title})
	if st.Fields != 2 || st.SlashCommands != 2 {
		t.Fatalf("Stats = %+v, want 2 fields and 2 lines", st)
	}
	var doc struct {
		Title    string           `json:"title"`
		Body     string           `json:"body"`
		Comments []map[string]any `json:"comments"`
		N        json.Number      `json:"n"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Title != "/lgtm" || doc.Body != "\\/approve\nok" || doc.Comments[0]["body"] != `\/hold` || doc.Comments[0]["path"] != "/a/b" || doc.N != "1.50" {
		t.Fatalf("unexpected rewrite: %s", out)
	}
	if same, st := NeutralizeSlashCommandsJSON([]byte(`{"body":"plain /x/y"}`), Keys{"body": Prose}); string(same) != `{"body":"plain /x/y"}` || st.Fields != 0 {
		t.Fatalf("unchanged body was rewritten: %s %+v", same, st)
	}
	// A slash spelled as a JSON escape is still a slash to GitHub.
	for _, in := range []string{`{"body":"\u002fapprove"}`, `{"body":"\/approve"}`} {
		out, st := NeutralizeSlashCommandsJSON([]byte(in), Keys{"body": Prose})
		var doc struct{ Body string }
		if err := json.Unmarshal(out, &doc); err != nil {
			t.Fatal(err)
		}
		if st.SlashCommands != 1 || doc.Body != `\/approve` {
			t.Fatalf("%s: got %s %+v, want an escaped /approve", in, out, st)
		}
	}
	if out, st := NeutralizeSlashCommandsJSON([]byte("not json /lgtm"), Keys{"body": Prose}); string(out) != "not json /lgtm" || st.Fields != 0 {
		t.Fatalf("non-JSON body was rewritten: %s", out)
	}
}

func TestNeutralizeSlashCommandsJSONAll(t *testing.T) {
	in := []byte(`{"id":"X","text":"/lgtm","input":{"threads":[{"body":"/hold"}],"n":2},"list":["a","/retest"]}`)
	out, st := NeutralizeSlashCommandsJSONAll(in)
	if st.Fields != 3 || st.SlashCommands != 3 {
		t.Fatalf("Stats = %+v, want 3 fields and 3 lines", st)
	}
	var doc struct {
		ID    string `json:"id"`
		Text  string `json:"text"`
		Input struct {
			Threads []struct{ Body string } `json:"threads"`
			N       json.Number             `json:"n"`
		} `json:"input"`
		List []string `json:"list"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.ID != "X" || doc.Text != `\/lgtm` || doc.Input.Threads[0].Body != `\/hold` || doc.Input.N != "2" || doc.List[1] != `\/retest` {
		t.Fatalf("unexpected rewrite: %s", out)
	}
	if same, st := NeutralizeSlashCommandsJSONAll([]byte(`{"id":"X"}`)); string(same) != `{"id":"X"}` || st.Fields != 0 {
		t.Fatalf("unchanged document was rewritten: %s %+v", same, st)
	}
}

func TestNeutralizeSlashCommandsCounted(t *testing.T) {
	out, n := NeutralizeSlashCommandsCounted("/lgtm\n/approve\nok /hold")
	if n != 2 || out != "\\/lgtm\n\\/approve\nok /hold" {
		t.Fatalf("got %q, %d", out, n)
	}
}
