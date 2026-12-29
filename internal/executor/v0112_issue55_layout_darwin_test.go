//go:build darwin

package executor

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
)

func TestDarwinKeycodeForCurrentLayoutBackgroundGoroutinesNoTrap(t *testing.T) {
	if err := globalDarwinExec.init(); err != nil {
		t.Fatalf("globalDarwinExec.init: %v", err)
	}
	if globalDarwinExec.dispatchMainQ == 0 {
		t.Fatal("expected _dispatch_main_q symbol address to resolve")
	}
	if globalDarwinExec.darwinMainThunk == 0 {
		t.Fatal("expected darwinMainThunk callback to register once")
	}
	if globalDarwinExec.cfDataGetTypeID == nil {
		t.Fatal("expected CFDataGetTypeID symbol to resolve")
	}

	tokens := []struct {
		tok  string
		want uint16
	}{
		{"a", 0x00},
		{"v", 0x09},
		{"z", 0x06},
		{"1", 0x12},
		{"0", 0x1D},
		{";", 0x29},
		{"/", 0x2C},
		{"enter", 0x24},
		{"cmd", 0x37},
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			for i := 0; i < 8; i++ {
				for _, tc := range tokens {
					kc, ok := darwinKeycodeForCurrentLayout(tc.tok)
					if !ok {
						t.Errorf("darwinKeycodeForCurrentLayout(%q) returned ok=false", tc.tok)
						return
					}
					if kc != tc.want {
						// Only enforce exact ANSI code when no non-US layout is prewarmed.
						globalDarwinExec.layoutMu.Lock()
						hasCache := globalDarwinExec.layoutEverCached
						globalDarwinExec.layoutMu.Unlock()
						if !hasCache {
							t.Errorf("darwinKeycodeForCurrentLayout(%q) = 0x%02x, want 0x%02x", tc.tok, kc, tc.want)
							return
						}
					}
				}
			}
		}()
	}
	wg.Wait()
}

func TestDarwinTranslateCurrentLayoutRefusesOffMainThreadAndThunkCleansUp(t *testing.T) {
	var tisCalled atomic.Bool
	d := &darwinExecSyms{
		pthreadMainNP: func() int32 { return 0 },
		tisCopyCurrentKeyboardLayout: func() uintptr {
			tisCalled.Store(true)
			return 0x1
		},
		tisGetInputSourceProperty: func(uintptr, uintptr) uintptr {
			tisCalled.Store(true)
			return 0x1
		},
		propUnicodeKeyLayoutData: 1,
		ucKeyTranslate: func(uintptr, uint16, uint16, uint32, uint32, uint32, *uint32, uint64, *uint64, *uint16) int32 {
			tisCalled.Store(true)
			return 0
		},
		cfDataGetBytePtr: func(uintptr) uintptr { return 0 },
		cfDataGetLength:  func(uintptr) int64 { return 0 },
		cfRelease:        func(uintptr) {},
	}
	if _, ok := d.translateCurrentLayoutOnMainThread(); ok {
		t.Fatal("expected translateCurrentLayoutOnMainThread to refuse when pthread_main_np() != 1")
	}
	if tisCalled.Load() {
		t.Fatal("TIS symbols must never be called when pthread_main_np() != 1")
	}
	if got := d.copyLayoutBytesFromSource(0x1); got != nil {
		t.Fatalf("copyLayoutBytesFromSource must return nil off main thread, got len=%d", len(got))
	}

	// Verify pending request registration, completion, and cleanup through darwinLayoutMainQueueThunk.
	if err := globalDarwinExec.init(); err != nil {
		t.Fatalf("globalDarwinExec.init: %v", err)
	}
	done := make(chan struct{})
	skippedMain := false
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if globalDarwinExec.pthreadMainNP != nil && globalDarwinExec.pthreadMainNP() == 1 {
			skippedMain = true
			return
		}
		reqID := darwinLayoutReqSeq.Add(1)
		ch := make(chan darwinLayoutResult, 1)
		darwinLayoutPendingMu.Lock()
		darwinLayoutPending[reqID] = ch
		darwinLayoutPendingMu.Unlock()

		darwinLayoutMainQueueThunk(reqID)
		res := <-ch
		if res.ok {
			t.Errorf("expected ok=false when thunk runs off main thread")
		}
		darwinLayoutPendingMu.Lock()
		_, stillPresent := darwinLayoutPending[reqID]
		darwinLayoutPendingMu.Unlock()
		if stillPresent {
			t.Errorf("expected reqID %d removed from darwinLayoutPending", reqID)
		}
	}()
	<-done
	if skippedMain {
		t.Skip("background goroutine was scheduled on macOS main OS thread")
	}
}
