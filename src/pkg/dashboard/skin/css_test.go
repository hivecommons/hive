package skin

import (
	"reflect"
	"testing"
)

func TestDeepSelectors(t *testing.T) {
	cases := []struct {
		css  string
		want []deepSelector
	}{
		{"a b c d{}", nil},
		{"a b c d e{}", []deepSelector{{"a b c d e", 5}}},
		{"a>b+c~d e{color:red}", []deepSelector{{"a>b+c~d e", 5}}},
		{"a > b > c > d{}", nil},
		{":is(.a .b .c .d .e){}", nil},
		{"a[title='x y z w v']{}", nil},
		{"a, b c d e f{}", []deepSelector{{"b c d e f", 5}}},
		{"@media (max-width:600px){a b c d e{}}", []deepSelector{{"a b c d e", 5}}},
		{"@font-face{font-family:x;src:url(data:font/woff2,AA)}", nil},
		{"@keyframes k{from{opacity:0}to{opacity:1}}", nil},
		{".a{color:red;.b .c .d .e{}}", []deepSelector{{".b .c .d .e", 5}}},
		{".a{&:hover .b .c .d{}}", nil},
		{"/* a b c d e { */ .x{}", nil},
		{".a{content:'{ a b c d e {'}", nil},
		{"@import url(https://example.com/x.css); a b c d e f{}", []deepSelector{{"a b c d e f", 6}}},
	}
	for _, tc := range cases {
		if got := deepSelectors(tc.css, MaxSelectorDepth); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("deepSelectors(%q) = %v, want %v", tc.css, got, tc.want)
		}
	}
}
