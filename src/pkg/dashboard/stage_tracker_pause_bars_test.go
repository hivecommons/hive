package dashboard

import (
	"os"
	"regexp"
	"testing"
)

// The two pause bars of the idle work mark must be a whole number of pixels
// wide. A fractional width is rounded per bar, so one is drawn wider.
func TestStageTrackerPauseBarsHaveWholePixelWidth(t *testing.T) {
	rule := regexp.MustCompile(`\.ham-work-idle::before, \.ham-work-idle::after \{[^}]*[ ;]width: ([^;]+);`)
	for _, file := range []string{"static-src/css/tracker.css", "static/index.html"} {
		css, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		m := rule.FindSubmatch(css)
		if m == nil {
			t.Fatalf("%s: no width in the .ham-work-idle bar rule", file)
		}
		if got := string(m[1]); got != "2px" {
			t.Errorf("%s: pause bar width is %s, want 2px", file, got)
		}
	}
}
