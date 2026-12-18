package github

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

const testReplyFooter = "\n\n---\n🐝 **Hive Agent**: `quality` | **SHA:** `abc1234`\n<!-- hive:origin hive=h at=2026-12-01T00:00:00Z -->"

func stampTestClient() *Client {
	c := NewClientForTest("http://127.0.0.1:0", "o", []string{"r"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	c.SetAttributionResolver(func(a string) InvocationMeta {
		return InvocationMeta{Agent: a, Backend: "claude", Model: "opus"}
	})
	return c
}

func TestStampAgentComment(t *testing.T) {
	c := stampTestClient()
	const trailer = "-- hive: agent=quality backend=claude model=opus"
	marker := "<!-- hive:feedback-handled ids=1,2 -->"

	t.Run("appends after a blank line and keeps markers", func(t *testing.T) {
		got := c.StampAgentComment("quality", "Fixed in abc.\n"+marker)
		if want := "Fixed in abc.\n" + marker + "\n\n" + trailer; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("idempotent", func(t *testing.T) {
		once := c.StampAgentComment("quality", "Fixed.")
		if twice := c.StampAgentComment("quality", once); twice != once {
			t.Errorf("second stamp changed %q to %q", once, twice)
		}
		if n := strings.Count(once, "-- hive:"); n != 1 {
			t.Errorf("trailer count = %d", n)
		}
	})
	t.Run("replaces a trailer naming another agent", func(t *testing.T) {
		got := c.StampAgentComment("quality", "Fixed.\n\n-- hive: agent=scanner backend=x model=y")
		if want := "Fixed.\n\n" + trailer; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("goes above the identity footer and idempotent with it", func(t *testing.T) {
		got := c.StampAgentComment("quality", "Fixed."+testReplyFooter)
		want := "Fixed.\n\n" + trailer + testReplyFooter
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if again := c.StampAgentComment("quality", got); again != got {
			t.Errorf("re-stamp changed %q to %q", got, again)
		}
		if _, ok := OriginFooterNote(got); !ok {
			t.Error("footer no longer recognised after stamping")
		}
		if meta, ok := ParseAttributionTrailer(got); !ok || meta.Agent != "quality" {
			t.Errorf("trailer not parseable above the footer: %+v %v", meta, ok)
		}
	})
	t.Run("plain identity footer remains terminal", func(t *testing.T) {
		footer := strings.Replace(testReplyFooter, "🐝 **Hive Agent**", "**Hive Agent**", 1)
		got := c.StampAgentComment("quality", "Fixed."+footer)
		want := "Fixed.\n\n" + trailer + footer
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
		if again := c.StampAgentComment("quality", got); again != got {
			t.Errorf("re-stamp changed %q to %q", got, again)
		}
	})
	t.Run("empty body and unknown agent pass through", func(t *testing.T) {
		if got := c.StampAgentComment("quality", "  \n"); got != "  \n" {
			t.Errorf("empty body = %q", got)
		}
		if got := c.StampAgentComment("", "x"); got != "x" {
			t.Errorf("no agent = %q", got)
		}
	})
	t.Run("toggle off", func(t *testing.T) {
		c2 := stampTestClient()
		c2.SetAttributionHooks(AttributionHooks{TrailerEnabled: func() bool { return false }})
		if got := c2.StampAgentComment("quality", "x"); got != "x" {
			t.Errorf("got %q", got)
		}
	})
}
