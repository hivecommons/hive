//go:build linux

package datajanitor

// These constants are defined in golang.org/x/sys/unix for Linux.
// We re-export them here for clarity.
const (
	nfsSuperMagic  = 0x6969     // unix.NFS_SUPER_MAGIC
	smbSuperMagic  = 0x517b     // unix.SMB_SUPER_MAGIC
	smb2SuperMagic = 0xfe534d42 // unix.SMB2_SUPER_MAGIC
	cifsSuperMagic = 0xff534d42 // unix.CIFS_SUPER_MAGIC
)
