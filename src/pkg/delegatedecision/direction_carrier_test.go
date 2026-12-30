package delegatedecision

import (
	"testing"

	"github.com/hivecommons/hive/pkg/authorkind"
)

func TestDirectionCarrier(t *testing.T) {
	for _, tc := range []struct {
		in   Input
		want bool
	}{
		{Input{}, false},
		{Input{HiveAuthored: true}, true},
		{Input{AdoptedByHive: true}, false},
		{Input{AdoptedByHive: true, Labels: []string{"author/clanker"}}, true},
		{Input{Labels: []string{"author/hive"}}, true},
		{Input{Labels: []string{"author/clanker"}}, true},
		{Input{Labels: []string{"author/human"}}, false},
		{Input{VerifiedRelayAuthor: true}, true},
		{Input{VerifiedRelayAuthor: true, Labels: []string{"author/human"}}, false},
		{Input{VerifiedRelayAuthor: true, AdoptedByHive: true}, false},
	} {
		if got := DirectionCarrier(tc.in, authorkind.Names{}); got != tc.want {
			t.Errorf("DirectionCarrier(%+v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}
