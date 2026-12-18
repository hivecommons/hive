package spoke

import (
	"strings"
	"testing"
	"time"
)

func signedOwnerApproval(s signer, hiveID, id, kind string, args map[string]string, requestedBy string, expiresAt int64) *OwnerActionApproval {
	return &OwnerActionApproval{
		ExpiresAt: expiresAt,
		Signature: SignBody(s.seedHex, OwnerActionSigningPayload(hiveID, id, kind, args, requestedBy, expiresAt)),
	}
}

func TestOwnerActionApprovalValidAt(t *testing.T) {
	s := newSigner(t)
	now := time.Unix(1_800_000_000, 0)
	good := signedOwnerApproval(s, "h", "a1", "restart", nil, "owner", now.Add(5*time.Minute).Unix())

	if !good.ValidAt(now) {
		t.Fatal("fresh approval should be valid")
	}
	var nilApproval *OwnerActionApproval
	cases := map[string]*OwnerActionApproval{
		"nil":          nilApproval,
		"expired":      {ExpiresAt: now.Unix(), Signature: good.Signature},
		"too far":      {ExpiresAt: now.Add(16 * time.Minute).Unix(), Signature: good.Signature},
		"bad base64":   {ExpiresAt: good.ExpiresAt, Signature: "!!!"},
		"short sig":    {ExpiresAt: good.ExpiresAt, Signature: sigB64.EncodeToString([]byte("short"))},
		"empty sig":    {ExpiresAt: good.ExpiresAt},
		"padded b64":   {ExpiresAt: good.ExpiresAt, Signature: good.Signature + "=="},
		"zero expires": {Signature: good.Signature},
	}
	for name, a := range cases {
		if a.ValidAt(now) {
			t.Errorf("%s: ValidAt = true, want false", name)
		}
	}
}

func TestOwnerActionSigningPayload(t *testing.T) {
	withNil := string(OwnerActionSigningPayload("h", "a1", "pause", nil, "owner", 42))
	withEmpty := string(OwnerActionSigningPayload("h", "a1", "pause", map[string]string{}, "owner", 42))
	if withNil != withEmpty {
		t.Fatalf("nil and empty args differ: %s vs %s", withNil, withEmpty)
	}
	want := `{"domain":"hive-owner-action/v1","hive_id":"h","id":"a1","kind":"pause","requested_by":"owner","expires_at":42}`
	if withNil != want {
		t.Fatalf("payload = %s, want %s", withNil, want)
	}
	withArgs := string(OwnerActionSigningPayload("h", "a1", "upgrade", map[string]string{"z": "1", "a": "2"}, "owner", 42))
	if !strings.Contains(withArgs, `"args":{"a":"2","z":"1"}`) {
		t.Fatalf("args not sorted/embedded: %s", withArgs)
	}
}

func TestOwnerActionApprovalVerify(t *testing.T) {
	s := newSigner(t)
	other := newSigner(t)
	now := time.Unix(1_800_000_000, 0)
	exp := now.Add(5 * time.Minute).Unix()
	args := map[string]string{"version": "v6.1.0"}
	a := signedOwnerApproval(s, "hive-1", "act-1", "upgrade", args, "alice", exp)

	if !a.Verify(s.pubHex, "hive-1", "act-1", "upgrade", args, "alice", now) {
		t.Fatal("valid approval rejected")
	}

	tests := []struct {
		name                    string
		key, hive, id, kind, by string
		args                    map[string]string
		at                      time.Time
	}{
		{"wrong key", other.pubHex, "hive-1", "act-1", "upgrade", "alice", args, now},
		{"other hive", s.pubHex, "hive-2", "act-1", "upgrade", "alice", args, now},
		{"other id", s.pubHex, "hive-1", "act-2", "upgrade", "alice", args, now},
		{"blank id", s.pubHex, "hive-1", "  ", "upgrade", "alice", args, now},
		{"other kind", s.pubHex, "hive-1", "act-1", "restart", "alice", args, now},
		{"other requester", s.pubHex, "hive-1", "act-1", "upgrade", "mallory", args, now},
		{"other args", s.pubHex, "hive-1", "act-1", "upgrade", "alice", map[string]string{"version": "v0"}, now},
		{"expired", s.pubHex, "hive-1", "act-1", "upgrade", "alice", args, now.Add(10 * time.Minute)},
		{"no key", "", "hive-1", "act-1", "upgrade", "alice", args, now},
	}
	for _, tc := range tests {
		if a.Verify(tc.key, tc.hive, tc.id, tc.kind, tc.args, tc.by, tc.at) {
			t.Errorf("%s: Verify = true, want false", tc.name)
		}
	}

	blankID := signedOwnerApproval(s, "hive-1", "", "upgrade", args, "alice", exp)
	if blankID.Verify(s.pubHex, "hive-1", "", "upgrade", args, "alice", now) {
		t.Error("approval with empty id must be rejected even when correctly signed")
	}

	var nilApproval *OwnerActionApproval
	if nilApproval.Verify(s.pubHex, "hive-1", "act-1", "upgrade", args, "alice", now) {
		t.Error("nil approval verified")
	}
}
