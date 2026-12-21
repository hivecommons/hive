package serve

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/api"
)

// resolve resolves the {name} path value and reports whether the runtime
// positively holds that agent; when it does not, a 404 has been written.
//
// A lookup that cannot answer — a busy manager, a failed read over the
// wire — is not a verdict (hivecommons/hive#25424): the request proceeds
// and the action method surfaces the real failure, instead of the route
// guessing "not found" for an agent it merely failed to see.
func (s *Server) resolve(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := s.Runtime.ResolveAgent(r.PathValue("name"))
	p, err := s.Runtime.GetStatusFast(name)
	if errors.Is(err, crux.ErrAgentNotFound) || (err == nil && p == nil) {
		s.writeError(w, http.StatusNotFound, api.CodeNotFound, fmt.Sprintf("agent %q not found", name))
		return name, false
	}
	return name, true
}
