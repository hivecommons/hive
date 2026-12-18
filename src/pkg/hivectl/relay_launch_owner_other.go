//go:build !unix

package hivectl

import "io/fs"

// relayOwnedByCurrentUser cannot read the owner off this platform; the
// launcher's stage root is created by this process at mode 0700, so the
// mode check alone stands.
func relayOwnedByCurrentUser(fs.FileInfo) bool { return true }
