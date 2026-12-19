package client

import (
	"errors"
	"net/http"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/api"
)

// agentNotFoundOr carries a server's not-defined verdict (404 not_found) over
// the wire as crux.AgentNotFoundError, so callers can tell a missing agent from
// a lookup that could not answer (hivecommons/hive#25097). Any other error is
// returned unchanged.
func agentNotFoundOr(name string, err error) error {
	var se *api.StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound && se.Body.Code == api.CodeNotFound {
		return crux.AgentNotFoundError{Name: name}
	}
	return err
}
