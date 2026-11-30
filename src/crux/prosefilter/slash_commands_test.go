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
}
