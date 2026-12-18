//go:build !linux

package datajanitor

// These constants are Linux-specific filesystem magic numbers.
// On non-Linux platforms they are not available in golang.org/x/sys/unix,
// so we define them here to allow the code to compile. The isNetworkFS
// function will never return true on non-Linux platforms since statfs
// is not used there.
const (
	nfsSuperMagic  = 0x6969
	smbSuperMagic  = 0x517b
	smb2SuperMagic = 0xfe534d42
	cifsSuperMagic = 0xff534d42
)
