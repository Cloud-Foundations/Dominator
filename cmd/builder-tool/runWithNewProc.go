package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/Cloud-Foundations/Dominator/lib/log"
	"github.com/Cloud-Foundations/Dominator/lib/wsyscall"
)

func runWithNewProcSubcommand(args []string, logger log.DebugLogger) error {
	if pid := os.Getpid(); pid != 1 {
		return fmt.Errorf("bad PID: %d", pid)
	}
	chroot := args[0]
	prog, err := exec.LookPath(args[1])
	if err != nil {
		return err
	}
	if err := wsyscall.UnshareMountNamespace(); err != nil {
		return err
	}
	procMount := filepath.Join(chroot, "proc")
	if err := wsyscall.Mount("none", procMount, "proc", 0, ""); err != nil {
		return fmt.Errorf("error mounting /proc: %s", err)
	}
	if err := wsyscall.PivotRoot(chroot); err != nil {
		return err
	}
	if err := syscall.Exec(prog, args[1:], os.Environ()); err != nil {
		return fmt.Errorf("error running: %s: %s", prog, err)
	}
	return nil
}
