package spoke

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"time"
)

// OwnerActionApproval is a detached, unpadded base64url Ed25519 signature from
// the owner, not the hub. Its lifetime and all dispatch inputs are signed.
type OwnerActionApproval struct {
	ExpiresAt int64  `json:"expires_at"`
	Signature string `json:"signature"`
}

// ValidAt checks the wire envelope without authenticating it.
func (a *OwnerActionApproval) ValidAt(now time.Time) bool {
	if a == nil || a.ExpiresAt <= now.Unix() || a.ExpiresAt > now.Add(15*time.Minute).Unix() {
		return false
	}
	sig, err := sigB64.DecodeString(a.Signature)
	return err == nil && len(sig) == ed25519.SignatureSize
}

// OwnerActionSigningPayload returns the v1 signature input. Go JSON orders the
// struct fields as declared and sorts the argument keys. Nil and empty args
// both omit the field. No hub-controlled timestamp is used for authorization.
func OwnerActionSigningPayload(hiveID, id, kind string, args map[string]string, requestedBy string, expiresAt int64) []byte {
	body, _ := json.Marshal(struct {
		Domain      string            `json:"domain"`
		HiveID      string            `json:"hive_id"`
		ID          string            `json:"id"`
		Kind        string            `json:"kind"`
		Args        map[string]string `json:"args,omitempty"`
		RequestedBy string            `json:"requested_by"`
		ExpiresAt   int64             `json:"expires_at"`
	}{"hive-owner-action/v1", hiveID, id, kind, args, requestedBy, expiresAt})
	return body
}

// Verify authenticates the approval with the locally enrolled owner key.
func (a *OwnerActionApproval) Verify(ownerKey, hiveID, id, kind string, args map[string]string, requestedBy string, now time.Time) bool {
	return a.ValidAt(now) && strings.TrimSpace(id) != "" &&
		verifyBodySignature(ownerKey, a.Signature, OwnerActionSigningPayload(hiveID, id, kind, args, requestedBy, a.ExpiresAt))
}
