//go:build windows

package observe

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/privacy"
)

const (
	pwRenderFullContent      = 0x00000002
	printWindowTimeout       = 400 * time.Millisecond
	printWindowMaxConcurrent = 2
)

var (
	procPrintWindow     = modUser32.NewProc("PrintWindow")
	procIsHungAppWindow = modUser32.NewProc("IsHungAppWindow")
	printWindowSem      = make(chan struct{}, printWindowMaxConcurrent)
)

func isHungAppWindow(hwnd uintptr) bool {
	if procIsHungAppWindow.Find() != nil {
		return false
	}
	r, _, _ := procIsHungAppWindow.Call(hwnd)
	return r != 0
}

func captureWindowHWNDRawBounded(ctx context.Context, hwnd uintptr) (*image.RGBA, domain.Rect, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.Rect{}, err
	}
	if isHungAppWindow(hwnd) {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x is hung", hwnd)
	}
	timeout := printWindowTimeout
	if deadline, ok := ctx.Deadline(); ok {
		rem := time.Until(deadline)
		if rem <= 0 {
			return nil, domain.Rect{}, context.DeadlineExceeded
		}
		if rem < timeout {
			timeout = rem
		}
	}
	select {
	case printWindowSem <- struct{}{}:
	default:
		return nil, domain.Rect{}, errors.New("observe: PrintWindow worker pool saturated")
	}
	type pwResult struct {
		img    *image.RGBA
		bounds domain.Rect
		err    error
	}
	resCh := make(chan pwResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				resCh <- pwResult{err: errors.New("observe: PrintWindow worker panicked")}
			}
			<-printWindowSem
		}()
		img, bounds, err := captureWindowHWNDRaw(hwnd)
		resCh <- pwResult{img: img, bounds: bounds, err: err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-resCh:
		return r.img, r.bounds, r.err
	case <-ctx.Done():
		return nil, domain.Rect{}, ctx.Err()
	case <-timer.C:
		return nil, domain.Rect{}, fmt.Errorf("observe: PrintWindow timed out after %s", timeout)
	}
}

func parseWindowsHWND(windowID string) (uintptr, error) {
	s := strings.TrimSpace(windowID)
	if strings.HasPrefix(strings.ToLower(s), "hwnd:") {
		s = strings.TrimSpace(s[5:])
	}
	if s == "" {
		return 0, fmt.Errorf("observe: empty windows hwnd")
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
		return 0, fmt.Errorf("observe: invalid windows hwnd %q", windowID)
	}
	return uintptr(v), nil
}

// CaptureWindowHWND performs a strictly read-only single-window capture via PrintWindow
// (PW_RENDERFULLCONTENT) without modifying focus or z-order. It fails closed on invisible,
// cloaked, minimized, secure-desktop, sensitive, or all-black frames so callers fall back
// cleanly to DXGI/GDI display capture + masking.
func CaptureWindowHWND(hwnd uintptr) (*image.RGBA, domain.Rect, error) {
	if hwnd == 0 {
		return nil, domain.Rect{}, errors.New("observe: invalid zero hwnd")
	}
	if secure, _ := isSecureInputDesktop(); secure {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return nil, domain.Rect{}, errors.New("observe: window is not visible")
	}
	if IsWindowCloaked(hwnd) {
		return nil, domain.Rect{}, errors.New("observe: window is DWM-cloaked")
	}
	win, ok := inspectWindow(hwnd)
	if !ok || win.PID <= 0 {
		return nil, domain.Rect{}, errors.New("observe: unable to inspect target window")
	}
	defaultPol := privacy.MergeWithDefaults(privacy.Policy{})
	if isLockscreenWindow(win) {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	if defaultPol.IsSensitiveWindow(win) {
		cls := defaultPol.ClassifyBlockingWindows(win, nil)
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(cls.Category, cls.ReasonCode)
	}

	img, bounds, err := captureWindowHWNDRawBounded(context.Background(), hwnd)
	if err != nil {
		return nil, domain.Rect{}, err
	}
	// Post-capture TOCTOU guard.
	if secure, _ := isSecureInputDesktop(); secure {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	postWin, ok := inspectWindow(hwnd)
	if !ok || postWin.PID != win.PID || postWin.ProcessStartUnixNano != win.ProcessStartUnixNano {
		return nil, domain.Rect{}, errors.New("observe: target window changed during PrintWindow")
	}
	if isLockscreenWindow(postWin) {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	if defaultPol.IsSensitiveWindow(postWin) {
		cls := defaultPol.ClassifyBlockingWindows(postWin, nil)
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(cls.Category, cls.ReasonCode)
	}
	return img, bounds, nil
}

// CaptureLockedWindow captures a single Windows top-level HWND via PrintWindow(PW_RENDERFULLCONTENT)
// without changing focus or z-order. Returns an error on unsupported/minimized/sensitive/all-black
// frames so callers can fall back to DXGI/GDI display capture + masking.
func (o *Observer) CaptureLockedWindow(ctx context.Context, windowID string) (*image.RGBA, domain.Rect, error) {
	if err := ctx.Err(); err != nil {
		return nil, domain.Rect{}, err
	}
	if o == nil || o.backend == nil {
		return nil, domain.Rect{}, ErrSingleWindowCaptureUnsupported
	}
	if o.closing.Load() {
		return nil, domain.Rect{}, errObserverClosed()
	}
	if _, ok := o.backend.(*windowsBackend); !ok {
		return nil, domain.Rect{}, ErrSingleWindowCaptureUnsupported
	}

	o.capMu.Lock()
	if o.closing.Load() {
		o.capMu.Unlock()
		return nil, domain.Rect{}, errObserverClosed()
	}
	excludePIDs := slices.Clone(o.currentExcludePIDs())
	excludeWindowIDs := slices.Clone(o.excludeWindowIDs)
	pol := o.privacySnapshot()
	allowSensitive := o.allowSensitiveCapture.Load()
	o.capMu.Unlock()

	hwnd, err := parseWindowsHWND(windowID)
	if err != nil {
		return nil, domain.Rect{}, err
	}
	if slices.Contains(excludeWindowIDs, uint64(hwnd)) {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x is excluded", hwnd)
	}
	if secure, _ := isSecureInputDesktop(); secure {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	if vis == 0 {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x is not visible", hwnd)
	}
	if IsWindowCloaked(hwnd) {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x is DWM-cloaked", hwnd)
	}
	win, ok := inspectWindow(hwnd)
	if !ok || win.PID <= 0 {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x unavailable", hwnd)
	}
	if slices.Contains(excludePIDs, win.PID) {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x belongs to excluded pid", hwnd)
	}

	if isLockscreenWindow(win) {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	if !allowSensitive && pol.IsSensitiveWindow(win) {
		cls := pol.ClassifyBlockingWindows(win, nil)
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(cls.Category, cls.ReasonCode)
	}

	if err := ctx.Err(); err != nil {
		return nil, domain.Rect{}, err
	}
	img, bounds, err := captureWindowHWNDRawBounded(ctx, hwnd)
	if err != nil {
		return nil, domain.Rect{}, err
	}
	if o.closing.Load() {
		return nil, domain.Rect{}, errObserverClosed()
	}

	// Post-capture re-verification prevents TOCTOU.
	if secure, _ := isSecureInputDesktop(); secure {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	postWin, ok := inspectWindow(hwnd)
	if !ok || postWin.PID != win.PID || postWin.ProcessStartUnixNano != win.ProcessStartUnixNano {
		return nil, domain.Rect{}, fmt.Errorf("observe: windows hwnd %#x changed during capture", hwnd)
	}
	if isLockscreenWindow(postWin) {
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(privacy.CategorySystemAuthAndLock, "system_auth_or_lock_matched")
	}
	if !allowSensitive && pol.IsSensitiveWindow(postWin) {
		cls := pol.ClassifyBlockingWindows(postWin, nil)
		return nil, domain.Rect{}, privacy.NewSensitiveBlockError(cls.Category, cls.ReasonCode)
	}
	return img, bounds, nil
}

func captureWindowHWNDRaw(hwnd uintptr) (*image.RGBA, domain.Rect, error) {
	ensurePerMonitorDPIAwareness()

	var rc winRect
	if ok, _, err := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc))); ok == 0 {
		return nil, domain.Rect{}, fmt.Errorf("observe: GetWindowRect failed: %w", err)
	}
	if rc.Left == -32000 && rc.Top == -32000 {
		return nil, domain.Rect{}, errors.New("observe: window is minimized")
	}
	w := int(rc.Right - rc.Left)
	h := int(rc.Bottom - rc.Top)
	if w <= 1 || h <= 1 || w > windowsMaxImageDim || h > windowsMaxImageDim {
		return nil, domain.Rect{}, fmt.Errorf("observe: invalid window bounds %dx%d", w, h)
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil, domain.Rect{}, errors.New("observe: GetDC(NULL) failed")
	}
	defer procReleaseDC.Call(0, hdcScreen)

	hdcMem, _, _ := procCreateCompatibleDC.Call(hdcScreen)
	if hdcMem == 0 {
		return nil, domain.Rect{}, errors.New("observe: CreateCompatibleDC failed")
	}
	defer procDeleteDC.Call(hdcMem)

	hBmp, _, _ := procCreateCompatibleBitmap.Call(hdcScreen, uintptr(w), uintptr(h))
	if hBmp == 0 {
		return nil, domain.Rect{}, errors.New("observe: CreateCompatibleBitmap failed")
	}
	defer procDeleteObject.Call(hBmp)

	oldObj, _, selErr := procSelectObject.Call(hdcMem, hBmp)
	if oldObj == 0 {
		return nil, domain.Rect{}, fmt.Errorf("observe: SelectObject failed: %w", selErr)
	}
	selected := true
	restoreOld := func() {
		if selected {
			_, _, _ = procSelectObject.Call(hdcMem, oldObj)
			selected = false
		}
	}
	defer restoreOld()

	ok, _, pwErr := procPrintWindow.Call(hwnd, hdcMem, pwRenderFullContent)
	// Per Microsoft GetDIBits contract, hBmp MUST NOT be selected into any DC during GetDIBits.
	restoreOld()
	if ok == 0 {
		return nil, domain.Rect{}, fmt.Errorf("observe: PrintWindow failed: %w", pwErr)
	}

	var bi bitmapInfo
	bi.Header.Size = uint32(unsafe.Sizeof(bi.Header))
	bi.Header.Width = int32(w)
	bi.Header.Height = -int32(h) // top-down DIB
	bi.Header.Planes = 1
	bi.Header.BitCount = 32
	bi.Header.Compression = biRGB

	buf := make([]byte, w*h*4)
	lines, _, dibErr := procGetDIBits.Call(
		hdcMem,
		hBmp,
		0,
		uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(unsafe.Pointer(&bi)),
		dibRGBColors,
	)
	if lines != uintptr(h) {
		return nil, domain.Rect{}, fmt.Errorf("observe: GetDIBits returned %d/%d lines: %w", lines, h, dibErr)
	}

	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(buf); i += 4 {
		dst.Pix[i] = buf[i+2]   // R
		dst.Pix[i+1] = buf[i+1] // G
		dst.Pix[i+2] = buf[i]   // B
		dst.Pix[i+3] = 255      // A
	}
	if isRGBAAllBlack(dst) {
		return nil, domain.Rect{}, errors.New("observe: PrintWindow returned all-black frame")
	}

	bounds := domain.Rect{
		X:      float64(rc.Left),
		Y:      float64(rc.Top),
		Width:  float64(w),
		Height: float64(h),
	}
	return dst, bounds, nil
}
