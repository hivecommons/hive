package spec

import (
	"strings"
	"testing"
)

func TestSchemaOffersCandidateItemKind(t *testing.T) {
	const want = "spec.states.lifecycle.kinds: one of issue | pr | candidate[]"
	if schema := Schema(); !strings.Contains(schema, want) {
		t.Fatalf("schema omitted candidate item kind:\n%s", schema)
	}
}
