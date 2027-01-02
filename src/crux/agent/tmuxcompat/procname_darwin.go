package tmuxcompat

import "golang.org/x/sys/unix"

// processName is the name of a running program, or "".
func processName(pid int) string {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return ""
	}
	return unix.ByteSliceToString(info.Proc.P_comm[:])
}
