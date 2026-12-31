//go:build !windows

package main

// acquireDesktopGUIMutex is a no-op on non-Windows platforms.
func acquireDesktopGUIMutex() (release func(), alreadyRunning bool, err error) {
	return func() {}, false, nil
}
