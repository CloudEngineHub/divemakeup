//go:build !windows && !mas && !msstore

package runtimehost

import (
	"os"
	"syscall"
)

func killTestProcess(pid int) error {
	return syscall.Kill(pid, syscall.SIGKILL)
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}
