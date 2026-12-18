package dashboard

import (
	"net/http"
	"strings"
	"testing"
)

// review.own_threads.resolve_fixed_blocking (hivecommons/hive#21666) is off
// by default, owner only, set by PUT /api/config/review sub-object
// own_threads, left alone when the key is absent, and read back by GET.
func TestReviewConfigPut_OwnThreadsResolveFixedBlocking(t *testing.T) {
	s := covApiServer(t)
	if s.deps.Config.Review.OwnThreads.ResolveFixedBlocking {
		t.Fatal("review.own_threads.resolve_fixed_blocking must default off")
	}

	if rec := doPutNoRole(s, "/api/config/review", `{"own_threads":{"resolve_fixed_blocking":true}}`); rec.Code != http.StatusForbidden {
		t.Fatalf("un-gated PUT own_threads: expected 403, got %d", rec.Code)
	}
	if s.deps.Config.Review.OwnThreads.ResolveFixedBlocking {
		t.Fatal("refused write still turned resolve_fixed_blocking on")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"own_threads": map[string]any{"resolve_fixed_blocking": true}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT resolve_fixed_blocking=true: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if !s.deps.Config.Review.OwnThreads.ResolveFixedBlocking {
		t.Fatal("resolve_fixed_blocking=true not applied")
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"own_threads": map[string]any{}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT without the key: expected 200, got %d", rec.Code)
	}
	if !s.deps.Config.Review.OwnThreads.ResolveFixedBlocking {
		t.Fatal("an absent resolve_fixed_blocking key changed the stored value")
	}

	rec := doGetNoRole(s, "/api/config/review")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"own_threads":{"resolve_fixed_blocking":true}`) {
		t.Fatalf("GET review must expose the setting: %d %s", rec.Code, rec.Body.String())
	}

	if rec := doPut(s, "/api/config/review", map[string]any{"own_threads": map[string]any{"resolve_fixed_blocking": false}}); rec.Code != http.StatusOK {
		t.Fatalf("PUT resolve_fixed_blocking=false: expected 200, got %d", rec.Code)
	}
	if s.deps.Config.Review.OwnThreads.ResolveFixedBlocking {
		t.Fatal("resolve_fixed_blocking=false not applied")
	}
}

// Settings → Review Gate has the owner's switch for
// review.own_threads.resolve_fixed_blocking, with its YAML key and a help
// mark, and toggling it stages only that field of the own_threads
// sub-object for the review save.
func TestReviewGateOwnThreadsResolveFixedBlockingControl(t *testing.T) {
	html := indexHTML(t)
	features := extractJSFunction(t, html, "renderGovFeatures")
	for _, want := range []string{
		`data-action="toggleOwnThreadsResolveFixedBlocking"`,
		"rv.own_threads && rv.own_threads.resolve_fixed_blocking",
		"yamlHint('review.own_threads.resolve_fixed_blocking')",
		"settingHelpMark('review-bot-threads', 'resolve-fixed-blocking'",
	} {
		if !strings.Contains(features, want) {
			t.Fatalf("Settings → Review Gate has no %q", want)
		}
	}
	if !strings.Contains(html, "case 'toggleOwnThreadsResolveFixedBlocking': toggleOwnThreadsResolveFixedBlocking(el); break;") {
		t.Fatal("the toggle's data-action is not dispatched")
	}
	runNodeScript(t, parityMarkDirtyStub+jsFunc(t, html, "markDirty")+"\n"+jsFunc(t, html, "toggleOwnThreadsResolveFixedBlocking")+`
global.document = { querySelectorAll: () => [], getElementById: () => null };
const el = { dataset: {}, classList: { on: false, contains(c) { return c === 'on' ? this.on : false; }, toggle(c) { this.on = !this.on; return this.on; } } };
toggleOwnThreadsResolveFixedBlocking(el);
assert.deepEqual(_configState.dirty.review.own_threads, { resolve_fixed_blocking: true });
toggleOwnThreadsResolveFixedBlocking(el);
assert.deepEqual(_configState.dirty.review.own_threads, { resolve_fixed_blocking: false });
`)
}
