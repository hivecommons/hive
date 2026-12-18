package github

import "sync"

// An end-user customer is a person the hive classifies as an end user
// (customers.TagEndUser) and who opened the issue. The classification lives
// in pkg/customers, which this package does not import, so the hive installs
// a resolver at boot (SetEndUserResolver) and the enumeration stamps the
// answer onto every Issue it builds. One derived bit per login, no profile
// data, and the zero value (no resolver) answers false so a hive with
// Customers off marks nothing.
var endUserResolver = struct {
	sync.RWMutex
	fn func(login string) bool
}{}

// SetEndUserResolver installs the "is this GitHub login an end user"
// lookup. nil removes it, and every issue then reads not-an-end-user.
func SetEndUserResolver(fn func(login string) bool) {
	endUserResolver.Lock()
	defer endUserResolver.Unlock()
	endUserResolver.fn = fn
}

// EndUserAuthor reports whether login is an end-user customer's. It fails
// closed: with no resolver installed, or an empty login, the answer is
// false.
func EndUserAuthor(login string) bool {
	if login == "" {
		return false
	}
	endUserResolver.RLock()
	fn := endUserResolver.fn
	endUserResolver.RUnlock()
	if fn == nil {
		return false
	}
	return fn(login)
}
