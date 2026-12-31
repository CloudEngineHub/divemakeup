package ui

import (
	"runtime"
	"sync"
	"testing"

	"github.com/egoist/mygo"
)

func TestContentProtectionEnabledInDefaultBuild(t *testing.T) {
	if qaVisibleForBlackbox {
		t.Fatalf("qa_visible_for_blackbox build tag MUST NOT be active in default or release builds")
	}
}

func TestWindowProtectionLatchDeduplication(t *testing.T) {
	var latch windowProtectionLatch

	if latch.shouldApply(nil, true) {
		t.Fatal("nil window must never apply")
	}

	w1 := new(mygo.Window)
	w2 := new(mygo.Window)

	if !latch.shouldApply(w1, true) {
		t.Fatal("first apply for w1=true should return true")
	}
	if latch.shouldApply(w1, true) {
		t.Fatal("repeated apply for w1=true should be skipped")
	}
	if !latch.shouldApply(w2, true) {
		t.Fatal("distinct window w2=true should apply independently")
	}
	if !latch.shouldApply(w1, false) {
		t.Fatal("transition w1 true->false should apply")
	}
	if latch.shouldApply(w1, false) {
		t.Fatal("repeated apply for w1=false should be skipped")
	}
	if !latch.shouldApply(w1, true) {
		t.Fatal("transition w1 false->true should apply")
	}

	latch.clearWindow(w1)
	if !latch.shouldApply(w1, true) {
		t.Fatal("after clearWindow, w1=true should re-apply")
	}
}

func TestWindowProtectionLatchBoundedEviction(t *testing.T) {
	var latch windowProtectionLatch
	wins := make([]*mygo.Window, maxWindowProtectionCacheEntries+1)
	for i := range wins {
		wins[i] = new(mygo.Window)
		if !latch.shouldApply(wins[i], true) {
			t.Fatalf("window %d initial apply should return true", i)
		}
	}
	if len(latch.state) > maxWindowProtectionCacheEntries {
		t.Fatalf("latch exceeded bound: got %d, max %d", len(latch.state), maxWindowProtectionCacheEntries)
	}
	// FIFO single-entry eviction: oldest window (0) evicted, live windows (1..63) stay cached.
	if latch.shouldApply(wins[1], true) {
		t.Fatal("live window 1 should remain latched after single-entry FIFO eviction")
	}
	if latch.shouldApply(wins[maxWindowProtectionCacheEntries-1], true) {
		t.Fatal("live window 63 should remain latched after single-entry FIFO eviction")
	}
	if !latch.shouldApply(wins[0], true) {
		t.Fatal("oldest evicted window 0 should re-apply")
	}
}

func TestWindowProtectionLatchConcurrentRace(t *testing.T) {
	var latch windowProtectionLatch
	wins := []*mygo.Window{new(mygo.Window), new(mygo.Window), new(mygo.Window)}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				w := wins[(id+i)%len(wins)]
				target := (id+i)%2 == 0
				_ = latch.shouldApply(w, target)
				if i%25 == 0 {
					latch.clearWindow(w)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestProtectedWindowRegistryLifecycle(t *testing.T) {
	type call struct {
		w      *mygo.Window
		target bool
	}
	var mu sync.Mutex
	var calls []call
	orig := setWindowContentProtection
	setWindowContentProtection = func(w *mygo.Window, target bool) {
		mu.Lock()
		calls = append(calls, call{w: w, target: target})
		mu.Unlock()
	}
	defer func() { setWindowContentProtection = orig }()

	var nilApp *DesktopApp
	nilApp.registerProtectedWindow(new(mygo.Window), false)
	nilApp.unregisterProtectedWindow(new(mygo.Window))

	app := &DesktopApp{}
	app.hideFromScreenShare.Store(false)
	app.liveSharingActive.Store(false)

	// nil window safety
	app.registerProtectedWindow(nil, false)
	app.registerProtectedWindow(nil, true)
	app.unregisterProtectedWindow(nil)
	if got := app.protectedWindows.snapshot(); len(got) != 0 {
		t.Fatalf("expected empty registry after nil ops, got %d", len(got))
	}
	if len(calls) != 0 {
		t.Fatalf("expected no protection calls for nil ops, got %d", len(calls))
	}

	normalWin := new(mygo.Window)
	overlayWin := new(mygo.Window)
	defer func() {
		app.unregisterProtectedWindow(normalWin)
		app.unregisterProtectedWindow(overlayWin)
	}()

	// Register normal window synchronously applies normal policy.
	app.registerProtectedWindow(normalWin, false)
	if len(calls) != 1 || calls[0].w != normalWin || calls[0].target != false {
		t.Fatalf("unexpected normal initial calls: %+v", calls)
	}

	// Idempotent re-register keeps single entry and skips redundant SetContentProtection.
	app.registerProtectedWindow(normalWin, false)
	if got := app.protectedWindows.snapshot(); len(got) != 1 {
		t.Fatalf("expected 1 registered window after idempotent register, got %d", len(got))
	}
	if len(calls) != 1 {
		t.Fatalf("expected latch deduplication on idempotent re-register, got %d calls", len(calls))
	}

	// Register overlay window applies overlay policy.
	wantOverlay := true
	if runtime.GOOS == "darwin" {
		wantOverlay = false
	}
	app.registerProtectedWindow(overlayWin, true)
	if len(calls) != 2 || calls[1].w != overlayWin || calls[1].target != wantOverlay {
		t.Fatalf("unexpected overlay initial calls: %+v (want target=%v)", calls, wantOverlay)
	}

	// Live capture transition updates windows via snapshot iteration.
	// On non-darwin, overlayWin is already latched at target=true, so only normalWin updates.
	wantAfterHideTrue := 3
	if runtime.GOOS == "darwin" {
		wantAfterHideTrue = 4
	}
	app.hideFromScreenShare.Store(true)
	for _, entry := range app.protectedWindows.snapshot() {
		app.applyWindowProtection(entry.window, entry.isOverlay, true, true)
	}
	if len(calls) != wantAfterHideTrue {
		t.Fatalf("expected %d total calls after hide=true transition, got %d: %+v", wantAfterHideTrue, len(calls), calls)
	}

	// Unregister removes from registry and clears latch cache so re-register reapplies.
	app.unregisterProtectedWindow(normalWin)
	if snap := app.protectedWindows.snapshot(); len(snap) != 1 || snap[0].window != overlayWin {
		t.Fatalf("expected only overlayWin after unregister, got %+v", snap)
	}
	prevCalls := len(calls)
	app.registerProtectedWindow(normalWin, false)
	if len(calls) != prevCalls+1 || calls[len(calls)-1].w != normalWin || calls[len(calls)-1].target != true {
		t.Fatalf("expected re-register after unregister to re-apply protection, calls=%+v", calls)
	}
}

func TestProtectedWindowRegistrySnapshotIsolationAndRace(t *testing.T) {
	orig := setWindowContentProtection
	setWindowContentProtection = func(_ *mygo.Window, _ bool) {}
	defer func() { setWindowContentProtection = orig }()

	app := &DesktopApp{}
	w1 := new(mygo.Window)
	w2 := new(mygo.Window)
	defer func() {
		app.unregisterProtectedWindow(w1)
		app.unregisterProtectedWindow(w2)
	}()

	app.registerProtectedWindow(w1, false)
	snap := app.protectedWindows.snapshot()
	if len(snap) != 1 || snap[0].window != w1 {
		t.Fatalf("unexpected snapshot: %+v", snap)
	}

	// Mutating registry or returned snapshot must not affect the other.
	app.registerProtectedWindow(w2, true)
	if len(snap) != 1 {
		t.Fatalf("snapshot mutated after register: %+v", snap)
	}
	snap[0].isOverlay = true
	for _, e := range app.protectedWindows.snapshot() {
		if e.window == w1 && e.isOverlay {
			t.Fatal("mutating snapshot must not mutate registry state")
		}
	}

	// Concurrent register / unregister / snapshot race check.
	wins := make([]*mygo.Window, 8)
	for i := range wins {
		wins[i] = new(mygo.Window)
		defer clearWindowProtectionCache(wins[i])
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				w := wins[(id+i)%len(wins)]
				if i%3 == 0 {
					app.unregisterProtectedWindow(w)
				} else {
					app.registerProtectedWindow(w, (id+i)%2 == 0)
				}
				for _, entry := range app.protectedWindows.snapshot() {
					app.applyWindowProtection(entry.window, entry.isOverlay, i%2 == 0, id%2 == 0)
				}
			}
		}(g)
	}
	wg.Wait()
}
