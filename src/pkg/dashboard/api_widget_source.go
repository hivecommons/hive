package dashboard

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/hivecommons/hive/pkg/dashboard/ubersichtwidget"
)

// GET /api/widget/source/{name} (Übersicht self-update, RFC #22969 S-51
// follow-up): the current embedded source of one shipped widget, plus its
// release digest.
//
// A widget installs once and then keeps itself current: on start and at most
// once a day its command runner fetches this endpoint, compares the
// X-Hive-Widget-Version response header with the hive-widget-version marker in
// its own file, and only when the two differ carries its configuration block
// into the new source and atomically replaces the file. It also compares the
// X-Hive-Widget-Built-At header (this binary's build time, unix seconds) with
// the WIDGET_BUILT_AT line in its file and only replaces when the served
// build is strictly newer, so a hive running an older build cannot downgrade
// a newer widget. The payload is plain text it never executes; the update is
// a read of this hive, not a write.
//
// Read-only and widget-token admitted: the same X-Hive-Widget-Token the other
// /api/widget/* paths accept, GET/HEAD only, and only a name in the shipped
// allowlist (ubersichtwidget.Known). An unknown name is a 404; the name never
// reaches the filesystem.
const (
	widgetSourcePrefix        = "/api/widget/source/"
	widgetSourceMaxBytes      = 256 << 10 // the largest shipped source is ~30 KB
	widgetSourceVersionHeader = "X-Hive-Widget-Version"
	// widgetSourceBuiltAtHeader is this binary's build time in unix seconds
	// (ubersichtwidget.BuiltAt: Go's embedded vcs.time). The updater only
	// replaces an installed widget when this is strictly newer than the
	// build time the file records, so a hive running an older build can
	// never downgrade a newer install. Omitted when the build carries no
	// time (a non-checkout build), which the widget treats as "unknown".
	widgetSourceBuiltAtHeader = "X-Hive-Widget-Built-At"
	widgetSourceNameHeader    = "X-Hive-Widget-Name"
	widgetSourceContentType   = "text/plain; charset=utf-8"
	// widgetSourceNameMaxLen bounds the path segment; the shipped names are
	// all under this, and a longer one is rejected before any lookup.
	widgetSourceNameMaxLen = 64
)

// widgetSourceNameRE is the shape a source name must have before the handler
// even looks it up: lowercase, digits, hyphens, one segment. It rejects
// traversal and percent-encoded separators outright.
var widgetSourceNameRE = regexp.MustCompile(fmt.Sprintf(`^[a-z][a-z0-9-]{0,%d}$`, widgetSourceNameMaxLen-1))

// widgetSourceName returns the single path segment after the source prefix.
// It is a shape check, not the allowlist: the auth gate admits the shape so an
// authenticated request for a name outside it reaches the handler and gets a
// 404, while a nested or empty segment never authenticates at all.
func widgetSourceName(path string) (string, bool) {
	name, ok := strings.CutPrefix(path, widgetSourcePrefix)
	if !ok || !widgetSourceNameRE.MatchString(name) {
		return "", false
	}
	return name, true
}

func (s *Server) handleWidgetSource(w http.ResponseWriter, r *http.Request) {
	name, ok := widgetSourceName(r.URL.Path)
	if !ok || !ubersichtwidget.Known(name) {
		jsonError(w, "unknown widget", http.StatusNotFound)
		return
	}
	src, digest, ok := ubersichtwidget.SourceFor(name)
	if !ok || src == "" {
		jsonError(w, "unknown widget", http.StatusNotFound)
		return
	}
	// Defence in depth: the shipped sources are small, so an oversized one is
	// a build mistake, never a normal response.
	if len(src) > widgetSourceMaxBytes {
		jsonError(w, "widget source too large", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", widgetSourceContentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set(widgetSourceVersionHeader, "sha256:"+digest)
	if builtAt := ubersichtwidget.BuiltAt(); builtAt > 0 {
		w.Header().Set(widgetSourceBuiltAtHeader, strconv.FormatInt(builtAt, 10))
	}
	w.Header().Set(widgetSourceNameHeader, name)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write([]byte(src))
}
