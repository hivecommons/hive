//go:build !linux

package dashboard

import "golang.org/x/sys/unix"

const anchorOpenFlag = unix.O_RDONLY
