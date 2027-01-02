package tmuxcompat

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// processName is the name of a running program, or "".
func processName(pid int) string {
	comm, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(comm))
}
