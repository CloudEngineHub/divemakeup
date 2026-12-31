//go:build windows

package main

import (
	"errors"
	"fmt"
	"sync"

	"golang.org/x/sys/windows"
)

// acquireDesktopGUIMutex creates a per-user named kernel mutex scoped to the local
// logon session so only one desktop GUI instance of Dive Makeup runs per Windows user.
// Callers MUST invoke this only in normal desktop GUI mode, never for --mcp-stdio
// or headless CLI commands.
func acquireDesktopGUIMutex() (release func(), alreadyRunning bool, err error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return nil, false, fmt.Errorf("query current user SID for desktop mutex: %w", err)
	}
	sidStr := tu.User.Sid.String()
	name := `Local\WebCasa.DiveMakeup.DesktopUI_` + sidStr
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, fmt.Errorf("encode desktop mutex name: %w", err)
	}
	handle, err := windows.CreateMutex(nil, false, namePtr)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if handle != 0 {
			_ = windows.CloseHandle(handle)
		}
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("CreateMutex(%s): %w", name, err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = windows.CloseHandle(handle)
		})
	}, false, nil
}
