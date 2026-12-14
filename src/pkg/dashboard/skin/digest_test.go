package skin

import (
	"encoding/json"
	"regexp"
	"testing"

	"gopkg.in/yaml.v3"
)

const skinJSONA = `{"apiVersion":"skins.hivecommons.dev/v1","kind":"Skin",
"metadata":{"id":"a/bb","name":"N","version":"1.0.0","tags":["x","y"]},
"spec":{"theme":{"base":"hive","dark":true,"tokens":{"--brand":"#fff","--surface-0":"#000"}},
"feel":{"density":"cozy","type_scale":1.1},
"layouts":{"spoke":{"base":{"order":["overview-section"],"spans":{"a":"full","b":"half"}}}},
"assets":{"a.svg":"data:image/svg+xml,%3Csvg/%3E","b.svg":"data:image/svg+xml,%3Csvg/%3E"}}}`

const skinJSONB = `{"spec":{"assets":{"b.svg":"data:image/svg+xml,%3Csvg/%3E","a.svg":"data:image/svg+xml,%3Csvg/%3E"},
"layouts":{"spoke":{"base":{"spans":{"b":"half","a":"full"},"order":["overview-section"]}}},
"feel":{"type_scale":1.1,"density":"cozy"},
"theme":{"tokens":{"--surface-0":"#000","--brand":"#fff"},"dark":true,"base":"hive"}},
"metadata":{"tags":["x","y"],"version":"1.0.0","name":"N","id":"a/bb"},"kind":"Skin","apiVersion":"skins.hivecommons.dev/v1"}`

const skinYAML = `apiVersion: skins.hivecommons.dev/v1
kind: Skin
metadata:
  id: a/bb
  name: N
  version: 1.0.0
  tags: [x, y]
spec:
  theme:
    base: hive
    dark: true
    tokens: { --surface-0: "#000", --brand: "#fff" }
  feel: { type_scale: 1.1, density: cozy }
  layouts:
    spoke:
      base: { spans: { b: half, a: full }, order: [overview-section] }
  assets:
    b.svg: data:image/svg+xml,%3Csvg/%3E
    a.svg: data:image/svg+xml,%3Csvg/%3E
`

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func mustDigest(t *testing.T, s *Skin) string {
	t.Helper()
	d, err := Digest(s)
	if err != nil {
		t.Fatal(err)
	}
	if !digestRe.MatchString(d) {
		t.Fatalf("digest %q is not sha256:<hex>", d)
	}
	return d
}

func decodeJSON(t *testing.T, doc string) *Skin {
	t.Helper()
	var s Skin
	if err := json.Unmarshal([]byte(doc), &s); err != nil {
		t.Fatal(err)
	}
	return &s
}

func TestDigestStableAcrossKeyOrder(t *testing.T) {
	a, b := decodeJSON(t, skinJSONA), decodeJSON(t, skinJSONB)
	var y Skin
	if err := yaml.Unmarshal([]byte(skinYAML), &y); err != nil {
		t.Fatal(err)
	}
	da, db, dy := mustDigest(t, a), mustDigest(t, b), mustDigest(t, &y)
	if da != db || da != dy {
		t.Fatalf("digests differ across key order: %s %s %s", da, db, dy)
	}
	if err := Validate(a); err != nil {
		t.Fatalf("fixture should be valid: %v", err)
	}
}

func TestDigestRepeatable(t *testing.T) {
	s := validSkin()
	first := mustDigest(t, s)
	second := mustDigest(t, s)
	if first != second {
		t.Fatalf("digest changed between calls: %s vs %s", first, second)
	}
}

func TestDigestIgnoresDigestField(t *testing.T) {
	s := validSkin()
	d := mustDigest(t, s)
	s.Digest = d
	if got := mustDigest(t, s); got != d {
		t.Fatalf("digest field changed the digest: %s vs %s", got, d)
	}
	if err := Validate(s); err != nil {
		t.Fatalf("skin with its own digest rejected: %v", err)
	}
}

func TestDigestChangesWithContent(t *testing.T) {
	s := validSkin()
	before := mustDigest(t, s)
	s.Spec.Theme.Tokens["--brand"] = "#000000"
	if mustDigest(t, s) == before {
		t.Fatal("digest did not change when a token changed")
	}
}

func TestDigestTreatsNullAndAbsentAlike(t *testing.T) {
	s2 := decodeJSON(t, `{"apiVersion":"skins.hivecommons.dev/v1"}`)
	s3 := decodeJSON(t, `{"apiVersion":"skins.hivecommons.dev/v1","spec":{"theme":{"tokens":null}}}`)
	if mustDigest(t, s2) != mustDigest(t, s3) {
		t.Fatal("null tokens and absent tokens hash differently")
	}
}

func TestCanonicalHasNoNullsOrWhitespace(t *testing.T) {
	b, err := Canonical(validSkin())
	if err != nil {
		t.Fatal(err)
	}
	if regexp.MustCompile(`:null|\n|": `).Match(b) {
		t.Fatalf("canonical JSON is not compact and null-free: %s", b)
	}
	if !json.Valid(b) {
		t.Fatal("canonical output is not JSON")
	}
}
