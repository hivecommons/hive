package dashboard

import (
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// readFailureAsksAfter is how long the lane must have failed to read what
	// it judges before a person is asked to look. The lanes read it again
	// every few minutes, so this is several failed reads in a row.
	readFailureAsksAfter = 30 * time.Minute
	// readFailureForgetAfter is how long a failure no row build mentions any
	// more (its pull request closed) is remembered.
	readFailureForgetAfter = 24 * time.Hour
)

// readFailureClock remembers since when a head's facts could not be read. The
// row says how long it has stood in its stage, which on a pull request parked
// for days says nothing about the read. It starts empty with the process, so
// the failures of a restart are read again before anybody is asked.
type readFailureClock struct {
	mu    sync.Mutex
	heads map[string]readFailure
}

type readFailure struct{ first, last time.Time }

var readFailures = &readFailureClock{heads: map[string]readFailure{}}

func readFailureKey(it StageTrackerItem) string {
	return strings.ToLower(it.Repo) + "#" + strconv.Itoa(it.Number) + "@" + it.Head
}

// stands notes that key cannot be read at now and reports whether that has
// lasted readFailureAsksAfter.
func (c *readFailureClock) stands(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	f, known := c.heads[key]
	if !known {
		for k, old := range c.heads {
			if now.Sub(old.last) > readFailureForgetAfter {
				delete(c.heads, k)
			}
		}
		f.first = now
	}
	f.last = now
	c.heads[key] = f
	return now.Sub(f.first) >= readFailureAsksAfter
}

// clear forgets key: its facts were read.
func (c *readFailureClock) clear(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.heads, key)
}
