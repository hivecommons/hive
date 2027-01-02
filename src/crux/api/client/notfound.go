package client

import (
	"errors"
	"net/http"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/crux/api"
)

// agentNotFound re-materializes crux.ErrAgentNotFound from the 404 +
// CodeNotFound the snapshot route answers for an undefined agent, so
// errors.Is works for a sidecar host as it does in-process (hivecommons/crux#701). A 503
// (the runtime could not answer) passes through untouched. It is scoped to
// the agent snapshot route: 404/not_found also names other missing
// resources, so r.call must not translate it.
func agentNotFound(name string, err error) error {
	var se *api.StatusError
	if errors.As(err, &se) && se.Status == http.StatusNotFound && se.Body.Code == api.CodeNotFound {
		return notFoundError{name: name, se: se}
	}
	return err
}

// notFoundError is both crux.AgentNotFoundError (errors.Is / errors.As) and
// the wire *api.StatusError (api.IsNotFound), and reads like the in-process
// error.
type notFoundError struct {
	name string
	se   *api.StatusError
}

func (e notFoundError) Error() string { return crux.AgentNotFoundError{Name: e.name}.Error() }
func (e notFoundError) Unwrap() []error {
	return []error{crux.AgentNotFoundError{Name: e.name}, e.se}
}
