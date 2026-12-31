package hivectl

// relayLaunchFallback asks launch to retry with podman. Moved out of
// relay_launch.go by the go-file-size ratchet (hivecommons/hive#29197):
// line move only, no behaviour change.
type relayLaunchFallback struct{}

func (e *relayLaunchFallback) Error() string {
	return "the contributor container exited during startup under docker (permission denied on the mounted config)"
}
