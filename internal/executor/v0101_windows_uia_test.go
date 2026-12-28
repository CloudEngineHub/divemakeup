package executor

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestV0101IsUIADirectInvokeAllowed(t *testing.T) {
	allowed := []struct {
		name string
		typ  int32
	}{
		{"Button", UIAButtonControlTypeID},
		{"CheckBox", UIACheckBoxControlTypeID},
		{"Hyperlink", UIAHyperlinkControlTypeID},
		{"MenuItem", UIAMenuItemControlTypeID},
		{"RadioButton", UIARadioButtonControlTypeID},
		{"TabItem", UIATabItemControlTypeID},
	}
	for _, tc := range allowed {
		if !IsUIADirectInvokeAllowed(tc.typ, false, true) {
			t.Fatalf("expected %s (%d) to be allowed when enabled and non-password", tc.name, tc.typ)
		}
		if IsUIADirectInvokeAllowed(tc.typ, true, true) {
			t.Fatalf("expected %s (%d) to be rejected when isPassword=true", tc.name, tc.typ)
		}
		if IsUIADirectInvokeAllowed(tc.typ, false, false) {
			t.Fatalf("expected %s (%d) to be rejected when isEnabled=false", tc.name, tc.typ)
		}
	}

	denied := []struct {
		name string
		typ  int32
	}{
		{"ListItem", UIAListItemControlTypeID},
		{"TreeItem", UIATreeItemControlTypeID},
		{"DataItem", UIADataItemControlTypeID},
		{"Edit", UIAEditControlTypeID},
		{"Unknown", 59999},
	}
	for _, tc := range denied {
		if IsUIADirectInvokeAllowed(tc.typ, false, true) {
			t.Fatalf("expected %s (%d) to be excluded from blind UIA direct invoke", tc.name, tc.typ)
		}
	}
}

func TestV0101IsUIADirectSetValueAllowed(t *testing.T) {
	if !isUIADirectSetValueAllowed(UIAEditControlTypeID, false, true, false, "") {
		t.Fatal("expected empty enabled non-password writable Edit control to be allowed")
	}
	if isUIADirectSetValueAllowed(UIAEditControlTypeID, false, true, false, "existing") {
		t.Fatal("must not clobber non-empty Edit control")
	}
	if isUIADirectSetValueAllowed(UIAEditControlTypeID, true, true, false, "") {
		t.Fatal("must reject password Edit control")
	}
	if isUIADirectSetValueAllowed(UIAEditControlTypeID, false, false, false, "") {
		t.Fatal("must reject disabled Edit control")
	}
	if isUIADirectSetValueAllowed(UIAEditControlTypeID, false, true, true, "") {
		t.Fatal("must reject read-only Edit control")
	}
	if isUIADirectSetValueAllowed(UIAButtonControlTypeID, false, true, false, "") {
		t.Fatal("must reject non-Edit control type for ValuePattern")
	}
}

func TestV0101ParseWindowsHWNDString(t *testing.T) {
	valid := []struct {
		raw  string
		want uint64
	}{
		{"1a2b3c", 0x1a2b3c},
		{"0x1a2b3c", 0x1a2b3c},
		{"0X1A2B3C", 0x1a2b3c},
		{"hwnd:1a2b3c", 0x1a2b3c},
		{"HWND:0x1a2b3c", 0x1a2b3c},
		{"  hwnd: 12345  ", 0x12345},
		{"12345", 0x12345},
	}
	for _, tc := range valid {
		got, err := parseWindowsHWNDString(tc.raw)
		if err != nil || got != tc.want {
			t.Errorf("parseWindowsHWNDString(%q) = (%#x, %v), want (%#x, nil)", tc.raw, got, err, tc.want)
		}
	}

	invalid := []string{"", "   ", "0", "0x0", "hwnd:", "hwnd:0", "0x", "xyz", "fffffffffffffffff"}
	for _, raw := range invalid {
		if got, err := parseWindowsHWNDString(raw); err == nil {
			t.Errorf("parseWindowsHWNDString(%q) expected error, got %#x", raw, got)
		}
	}
}

func TestV0101RunBoundedUIACore(t *testing.T) {
	t.Run("timeout wins CAS(0,1) before commit so late worker never executes side effect", func(t *testing.T) {
		sem := make(chan struct{}, 1)
		release := make(chan struct{})
		workerDone := make(chan struct{})
		var committed atomic.Bool

		status := runBoundedUIACore(sem, 20*time.Millisecond, func(tryCommit func() bool) bool {
			defer close(workerDone)
			<-release
			if !tryCommit() {
				return false
			}
			committed.Store(true)
			return true
		})
		if status != uiaStatusNotHandled {
			t.Fatalf("expected uiaStatusNotHandled when timeout wins, got %d", status)
		}
		close(release)
		<-workerDone
		if committed.Load() {
			t.Fatal("late worker must NOT execute commit after timeout won CAS(0,1)")
		}
	})

	t.Run("worker wins CAS(0,2) before timeout returns uiaStatusUncertainTimeout", func(t *testing.T) {
		var lastStatus uiaExecStatus
		for _, timeout := range []time.Duration{120 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond} {
			sem := make(chan struct{}, 1)
			release := make(chan struct{})
			workerDone := make(chan struct{})
			var committed atomic.Bool

			status := runBoundedUIACore(sem, timeout, func(tryCommit func() bool) bool {
				defer close(workerDone)
				if !tryCommit() {
					return false
				}
				committed.Store(true)
				<-release
				return true
			})
			// Release worker strictly AFTER runBoundedUIACore returns so timeout always wins while committed.
			close(release)
			<-workerDone

			lastStatus = status
			if status == uiaStatusUncertainTimeout {
				if !committed.Load() {
					t.Fatal("expected worker to have committed when returning uiaStatusUncertainTimeout")
				}
				return
			}
			if status == uiaStatusSucceeded {
				t.Fatalf("expected uiaStatusUncertainTimeout while worker blocked on release, got uiaStatusSucceeded (%d)", status)
			}
		}
		t.Fatalf("expected uiaStatusUncertainTimeout when worker already committed, got %d across retries", lastStatus)
	})

	t.Run("worker commits and succeeds before timeout", func(t *testing.T) {
		sem := make(chan struct{}, 1)
		status := runBoundedUIACore(sem, 200*time.Millisecond, func(tryCommit func() bool) bool {
			return tryCommit()
		})
		if status != uiaStatusSucceeded {
			t.Fatalf("expected uiaStatusSucceeded, got %d", status)
		}
	})

	t.Run("panic recovery before and after commit", func(t *testing.T) {
		sem := make(chan struct{}, 1)
		st1 := runBoundedUIACore(sem, 200*time.Millisecond, func(tryCommit func() bool) bool {
			panic("boom before commit")
		})
		if st1 != uiaStatusNotHandled {
			t.Fatalf("expected uiaStatusNotHandled for panic before commit, got %d", st1)
		}

		st2 := runBoundedUIACore(sem, 200*time.Millisecond, func(tryCommit func() bool) bool {
			if !tryCommit() {
				return false
			}
			panic("boom after commit")
		})
		if st2 != uiaStatusUncertainTimeout {
			t.Fatalf("expected uiaStatusUncertainTimeout for panic after commit, got %d", st2)
		}
	})

	t.Run("saturated semaphore fails closed without invoking worker", func(t *testing.T) {
		sem := make(chan struct{}, 1)
		sem <- struct{}{}
		var ran atomic.Bool
		status := runBoundedUIACore(sem, 50*time.Millisecond, func(tryCommit func() bool) bool {
			ran.Store(true)
			return tryCommit()
		})
		if status != uiaStatusNotHandled || ran.Load() {
			t.Fatalf("expected uiaStatusNotHandled and worker skipped, got status=%d ran=%v", status, ran.Load())
		}
	})
}
