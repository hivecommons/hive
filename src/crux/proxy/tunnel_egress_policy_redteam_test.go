package proxy

import "testing"

// TestTunnelEgressPolicyRedTeamSpellingsOfADeniedAddress pins that the operator
// egress policy judges a destination by the address it is, not by how the
// address is spelled: an IPv4-mapped IPv6 form of a denied IPv4 address, in the
// resolved dial address or in the host the caller named, must hit the same deny
// rule and must not slip past an IPv4 allowlist or denylist.
func TestTunnelEgressPolicyRedTeamSpellingsOfADeniedAddress(t *testing.T) {
	cases := []struct {
		name          string
		allow, deny   []string
		host, address string
		wantList      string // "" = allowed
	}{
		{"mapped resolved address hits an IPv4 deny CIDR", nil, []string{"203.0.113.0/24"}, "innocent.example:443", "[::ffff:203.0.113.7]:443", TunnelEgressPolicyDenylist},
		{"mapped hex resolved address hits an IPv4 deny CIDR", nil, []string{"203.0.113.0/24"}, "innocent.example:443", "[::ffff:cb00:7107]:443", TunnelEgressPolicyDenylist},
		{"mapped literal host hits an IPv4 deny IP", nil, []string{"198.51.100.9"}, "[::ffff:198.51.100.9]:443", "", TunnelEgressPolicyDenylist},
		{"mapped resolved address is allowed by an IPv4 allow CIDR", []string{"203.0.113.0/24"}, nil, "cdn.example:443", "[::ffff:203.0.113.7]:443", ""},
		{"mapped address outside the allow CIDR is refused", []string{"203.0.113.0/24"}, nil, "cdn.example:443", "[::ffff:198.51.100.1]:443", TunnelEgressPolicyNotAllowlisted},
		{"trailing dot and case do not dodge an exact deny", nil, []string{"evil.example"}, "Evil.EXAMPLE.:443", "203.0.113.7:443", TunnelEgressPolicyDenylist},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestProxy()
			if err := p.SetTunnelEgressPolicy(tc.allow, tc.deny); err != nil {
				t.Fatalf("SetTunnelEgressPolicy: %v", err)
			}
			denied := p.tunnelPolicy.Load().check(tc.host, tc.address)
			if tc.wantList == "" {
				if denied != nil {
					t.Fatalf("refused (%v), want allowed", denied)
				}
				return
			}
			if denied == nil {
				t.Fatalf("allowed, want refused by %s", tc.wantList)
			}
			if denied.list != tc.wantList {
				t.Errorf("refused by %s, want %s", denied.list, tc.wantList)
			}
		})
	}
}
