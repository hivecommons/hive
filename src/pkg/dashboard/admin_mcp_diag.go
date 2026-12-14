package dashboard

import (
	"net/http"
	"net/http/httptest"

	"github.com/hivecommons/hive/pkg/adminmcp"
)

// adminMCPOwnerVerified reports whether this hive's own authentication marked
// r as a verified owner (dashboard token, internal token or a verified owner
// session). authenticate deletes any inbound marker before deciding, so a
// client cannot set it, and a role claimed in X-Hive-Role alone never counts.
func adminMCPOwnerVerified(r *http.Request) bool {
	return isOwnerRole(r.Header.Get("X-Hive-Role")) && r.Header.Get(ownerRoleVerifiedHeader) == "true"
}

// readDiag serves one diagnostic read (hivecommons/hive#11943) through the
// /api/diag routes as the caller. The results bound themselves, so CapResult
// and the shared limit do not apply. The configuration read is refused with
// the typed adminmcp.ErrOwnerUnverified before any request unless the outer
// request was verified as owner by this hive. The verified-owner marker is
// copied onto the inner request whenever this hive's own authentication set
// it, because a wrapped endpoint that treats an unverified owner as
// read-only (GET /api/kick-outcomes) asks for it.
func (p dashboardAdminMCPProvider) readDiag(tool string, args map[string]any) (any, error) {
	path, err := adminmcp.DiagReadPath(tool, args)
	if err != nil {
		return nil, err
	}
	if err := adminmcp.CheckRequestPath(path); err != nil {
		return nil, err
	}
	owner := adminmcp.DiagOwnerTool(tool)
	if owner && !p.ownerVerified {
		return nil, adminmcp.ErrOwnerUnverified
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if p.user != "" {
		req.Header.Set("X-Hive-User", p.user)
	}
	if p.role != "" {
		req.Header.Set("X-Hive-Role", p.role)
	}
	// Carry this hive's verified-owner marker for every diagnostic read, as
	// getVerified does for the other tools. Most wrapped endpoints look only
	// at the role; GET /api/kick-outcomes also asks whether the owner is
	// verified before showing detail (viewerHasWriteAccess), so dropping the
	// marker would hide detail from a real owner. The marker is set only when
	// this hive's own authentication verified the outer request.
	if p.ownerVerified && isOwnerRole(p.role) {
		req.Header.Set(ownerRoleVerifiedHeader, "true")
	}
	p.server.mux.ServeHTTP(rec, req)
	if rec.Code < http.StatusOK || rec.Code >= http.StatusMultipleChoices {
		return nil, adminmcp.DiagHTTPError(tool, rec.Code)
	}
	return decodeAdminMCPJSON(rec.Body.Bytes())
}
