package osutil

import (
	"os/exec"
	"time"

	"github.com/Cloud-Foundations/Dominator/lib/log"
)

// HardReboot will try to sync file-system data and then issues a reboot system
// call. It will not block indefinitely on syncing. It doesn't depend on a
// working "reboot" programme. This is a reboot of last resort.
func HardReboot(logger log.Logger) error {
	return hardReboot(logger)
}

// RunCommand will run a command, returning true on success. If there is an
// error, a message is logged and false is returned.
// The name of the command to run must be specified by name.
func RunCommand(logger log.Logger, name string, args ...string) bool {
	return runCommand(logger, name, args...)
}

// RunCommandBackground will run a command in a goroutine and returns a channel
// that will receive a message if the command fails. No message is received if
// the command succeeds. Errors are logged.
// This is useful for commands that start asynchronous work where you will wait
// for completion but want failures to trigger a cancellation on waiting.
func RunCommandBackground(logger log.Logger, name string,
	args ...string) <-chan struct{} {
	return runCommandBackground(logger, name, args...)
}

// RunCommandWithFileOutput will run the specified command using the specified
// filenames to write stdandard outout and standard error to. After the command
// completes, the contents of the files are read and will be returned.
// If deleteAfter is true then the files are deleted after being read.
func RunCommandWithFileOutput(cmd *exec.Cmd,
	stdoutFilename, stderrFilename string, deleteAfter bool) (
	stdoutData, stderrData []byte, err error) {
	return runCommandWithFileOutput(cmd, stdoutFilename, stderrFilename,
		deleteAfter)
}

// SyncTimeout will try to sync file-system data and then waits up to the
// specified timeout for it to complete. It returns an error on failure/timeout.
func SyncTimeout(timeout time.Duration) error {
	return syncTimeout(timeout)
}

// WaitForDeviceEventsProcessed will wait for device events (such as when
// partitioning block devices or loopback mounting a file) to finish processing.
// This is needed on Linux systems with udev, as creation of device nodes is
// processed asynchronously in user-space.
// The time to wait is specified by timeout; a negative timeout will wait the
// default time (typically 120 seconds).
func WaitForDeviceEventsProcessed(timeout time.Duration) error {
	return waitForDeviceEventsProcessed(timeout)
}
