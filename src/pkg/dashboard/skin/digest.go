package skin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// Canonical returns the skin as canonical JSON: object keys sorted, no
// insignificant whitespace, no HTML escaping, null values dropped and the
// digest field left out. The same skin always yields the same bytes,
// whatever key order it was written in.
func Canonical(s *Skin) ([]byte, error) {
	if s == nil {
		s = &Skin{}
	}
	cp := *s
	cp.Digest = ""
	return canonicalJSON(&cp)
}

// CanonicalBundle returns the skin as canonical JSON with the digest field
// included: the wire form the hub stores, signs and serves, and the spoke
// verifies before installing. Signing the exact bundle bytes (rather than the
// digest string) means a verifier re-checks both the contents and the digest
// field with one signature.
func CanonicalBundle(s *Skin) ([]byte, error) {
	if s == nil {
		s = &Skin{}
	}
	return canonicalJSON(s)
}

func canonicalJSON(s *Skin) ([]byte, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(dropNulls(v)); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Digest returns "sha256:<hex>" over Canonical(s).
func Digest(s *Skin) (string, error) {
	b, err := Canonical(s)
	if err != nil {
		return "", err
	}
	return digestOf(b), nil
}

func digestOf(canonical []byte) string {
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// dropNulls removes null members from objects so an unset map or pointer
// and an absent field hash the same.
func dropNulls(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			if e == nil {
				delete(t, k)
				continue
			}
			t[k] = dropNulls(e)
		}
	case []any:
		for i, e := range t {
			t[i] = dropNulls(e)
		}
	}
	return v
}
