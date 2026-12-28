package executor

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// uiaExecStatus reports the outcome of a bounded zero-cursor UIA call with a
// two-phase atomic commit gate so callers never fall back to physical input
// after a mutating COM pattern method may already have executed.
type uiaExecStatus int

const (
	uiaStatusNotHandled uiaExecStatus = iota
	uiaStatusSucceeded
	uiaStatusUncertainTimeout
)

// Windows UI Automation control type and pattern identifiers (UIAutomationClient.h).
const (
	UIAButtonControlTypeID      int32 = 50000
	UIACheckBoxControlTypeID    int32 = 50002
	UIAEditControlTypeID        int32 = 50004
	UIAHyperlinkControlTypeID   int32 = 50005
	UIAListItemControlTypeID    int32 = 50007
	UIAMenuItemControlTypeID    int32 = 50011
	UIARadioButtonControlTypeID int32 = 50013
	UIATabItemControlTypeID     int32 = 50019
	UIATreeItemControlTypeID    int32 = 50024
	UIADataItemControlTypeID    int32 = 50029

	UIAInvokePatternID        int32 = 10000
	UIAValuePatternID         int32 = 10002
	UIASelectionItemPatternID int32 = 10010
	UIATogglePatternID        int32 = 10015
)

// parseWindowsHWNDString parses a Windows HWND formatted as hex (matching windows_observe.go),
// accepting an optional case-insensitive "hwnd:" prefix and/or "0x"/"0X" prefix.
// Empty, zero, non-hex, and overflowing values are rejected.
func parseWindowsHWNDString(raw string) (uint64, error) {
	s := strings.TrimSpace(raw)
	if len(s) >= 5 && strings.EqualFold(s[:5], "hwnd:") {
		s = strings.TrimSpace(s[5:])
	}
	if s == "" {
		return 0, fmt.Errorf("windows hwnd: empty target window id")
	}
	var (
		v   uint64
		err error
	)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		v, err = strconv.ParseUint(s, 0, 64)
	} else {
		v, err = strconv.ParseUint(s, 16, 64)
	}
	if err != nil || v == 0 {
		return 0, fmt.Errorf("windows hwnd: invalid hwnd %q", raw)
	}
	return v, nil
}

// runBoundedUIACore runs fn on a semaphore-bounded worker goroutine guarded by an atomic
// two-phase commit gate (0=probing, 1=timed_out, 2=committed). Workers MUST call tryCommit()
// immediately before executing the mutating pattern method and abort if it returns false.
// Once tryCommit() succeeds, any timeout, panic, or non-zero return yields uiaStatusUncertainTimeout.
func runBoundedUIACore(sem chan struct{}, timeout time.Duration, fn func(tryCommit func() bool) bool) uiaExecStatus {
	const (
		phaseProbing   int32 = 0
		phaseTimedOut  int32 = 1
		phaseCommitted int32 = 2
	)
	select {
	case sem <- struct{}{}:
	default:
		return uiaStatusNotHandled
	}
	var phase atomic.Int32
	tryCommit := func() bool {
		return phase.CompareAndSwap(phaseProbing, phaseCommitted)
	}
	done := make(chan bool, 1)
	go func() {
		ok := false
		defer func() {
			if recover() != nil {
				ok = false
			}
			done <- ok
			<-sem
		}()
		ok = fn(tryCommit)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case ok := <-done:
		if ok {
			return uiaStatusSucceeded
		}
		if phase.Load() == phaseCommitted {
			return uiaStatusUncertainTimeout
		}
		return uiaStatusNotHandled
	case <-timer.C:
		if phase.CompareAndSwap(phaseProbing, phaseTimedOut) {
			return uiaStatusNotHandled
		}
		select {
		case ok := <-done:
			if ok {
				return uiaStatusSucceeded
			}
			return uiaStatusUncertainTimeout
		default:
			return uiaStatusUncertainTimeout
		}
	}
}

// IsUIADirectInvokeAllowed reports whether direct zero-cursor UIA invocation is permitted
// for a control. Fails closed on password fields, disabled controls, and ambiguous container
// item types (ListItem, TreeItem, DataItem, Edit, etc.).
func IsUIADirectInvokeAllowed(controlType int32, isPassword, isEnabled bool) bool {
	if isPassword || !isEnabled {
		return false
	}
	switch controlType {
	case UIAButtonControlTypeID,
		UIACheckBoxControlTypeID,
		UIAHyperlinkControlTypeID,
		UIAMenuItemControlTypeID,
		UIARadioButtonControlTypeID,
		UIATabItemControlTypeID:
		return true
	default:
		return false
	}
}

// isUIADirectSetValueAllowed permits ValuePattern.SetValue strictly on enabled, non-password,
// non-read-only Edit controls whose current value is empty so existing text is never clobbered.
func isUIADirectSetValueAllowed(controlType int32, isPassword, isEnabled, isReadOnly bool, currentValue string) bool {
	if controlType != UIAEditControlTypeID {
		return false
	}
	if isPassword || !isEnabled || isReadOnly {
		return false
	}
	return currentValue == ""
}
