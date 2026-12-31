//go:build windows

package notes

// syncParentDir is a no-op on Windows because FlushFileBuffers/Sync fails on
// read-only directory handles (see Go runtime syscall_windows.go).
func syncParentDir(string) error {
	return nil
}
