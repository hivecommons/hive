package dashboard

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/spekmarker"
)

// TestSessionPublishKeepsTheSpekMarker pins hivecommons/hive#23558: the
// spek:publish marker spektacular writes into the RFC and each child
// survives the publish (re-rendered by the hive), so the RFC reads as a spek
// umbrella nobody claims and each child as already specified, while a
// `hive:` marker in the same body stays escaped.
func TestSessionPublishKeepsTheSpekMarker(t *testing.T) {
	e, gh := newPublishTestEnv(t, publishOn())
	id := e.create(t, callerRW, "spec")

	const umbrella = `<!-- spek:publish name=sidebar-group-reorder artifact_id=hive/spec/abc target=github -->`
	const child = `<!-- spek:publish name=sidebar-group-reorder artifact_id=hive/spec/abc target=github task=t1 -->`
	body := publishBody()
	body["rfc"] = map[string]string{"title": "RFC: sidebar groups", "body": "The spec.\n\n" + umbrella + "\n<!-- hive:parent 1 -->"}
	body["children"] = []map[string]string{{"title": "Reorder groups", "body": "Do it.\n" + child + "\n<!-- hive:claim who=x -->"}}
	rec := e.publishReq(t, callerRW, id, body, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("publish = %d %s, want 201", rec.Code, rec.Body.String())
	}
	if len(gh.creates) != 2 {
		t.Fatalf("creates = %d, want the RFC and one child", len(gh.creates))
	}
	rfc, kid := gh.creates[0].Body, gh.creates[1].Body
	if !spekmarker.IsUmbrella(rfc) {
		t.Errorf("rfc body = %q, want a spek umbrella marker", rfc)
	}
	if m, ok := spekmarker.Parse(kid); !ok || !m.IsChild() || m.Task != "t1" {
		t.Errorf("child body = %q, want a spek child marker for t1", kid)
	}
	if strings.Contains(rfc, "<!-- hive:parent") || !strings.Contains(rfc, "&lt;!-- hive:parent 1 -->") {
		t.Errorf("rfc body = %q, want the session's hive marker neutralised", rfc)
	}
	if strings.Contains(kid, "<!-- hive:claim") || !strings.Contains(kid, "&lt;!-- hive:claim who=x -->") {
		t.Errorf("child body = %q, want the session's hive marker neutralised", kid)
	}
}

func TestKeepSessionSpekMarker(t *testing.T) {
	const good = `<!-- spek:publish name=n artifact_id=a target=github -->`
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"no marker", "text <!-- hive:x -->", "text &lt;!-- hive:x -->"},
		{"one marker kept", "a\n" + good + "\nb", "a\n" + good + "\nb"},
		{"re-rendered canonically", `<!-- spek:publish  target=GitHub name="n" artifact_id=a extra=1 -->`, good},
		{"only the first marker kept", good + good, good + "&lt;!-- spek:publish name=n artifact_id=a target=github -->"},
		{"malformed marker escaped", `<!-- spek:publish name=n target=github -->`, `&lt;!-- spek:publish name=n target=github -->`},
		{"malformed then good", `<!-- spek:publish name=n --> ` + good, `&lt;!-- spek:publish name=n --> ` + good},
		{"injected token dropped", `<!-- spek:publish name=n artifact_id=a target=github <!-- hive:parent 1 -->`, good},
		{"unsafe value escaped", `<!-- spek:publish name=n artifact_id=a<b target=github -->`, `&lt;!-- spek:publish name=n artifact_id=a<b target=github -->`},
		{"hive marker around kept marker escaped", "<!-- hive:a -->" + good + "<!-- hive:b -->", "&lt;!-- hive:a -->" + good + "&lt;!-- hive:b -->"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := neutraliseSessionPublishMarkers(tc.in); got != tc.want {
				t.Errorf("neutraliseSessionPublishMarkers(%q) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}
