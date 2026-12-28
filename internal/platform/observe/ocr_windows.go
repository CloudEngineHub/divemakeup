//go:build windows

package observe

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"structs"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/web-casa/divemakeup/internal/domain"
)

const (
	roInitMultithreaded         = 1
	hrFalse              uint32 = 0x00000001
	hrRPCChangedMode     uint32 = 0x80010106
	asyncStatusStarted   int32  = 0
	asyncStatusCompleted int32  = 1
	asyncStatusCanceled  int32  = 2
	asyncStatusError     int32  = 3
	bitmapFormatBgra8    int32  = 87
	bitmapAlphaPremul    int32  = 0
	bitmapBufAccessWrite int32  = 2
	winrtOCRHardBlockCap        = 4096
	winrtOCRPollInterval        = 2 * time.Millisecond
)

// Verified Windows SDK WinRT COM vtable indices (IUnknown=0..2, IInspectable=3..5).
// Verified directly against cached windows-future-0.3.2 and windows-0.62.2 Rust bindings:
// IAsyncOperation<T> inherits IInspectable (0..5) directly, so GetResults is slot 8;
// IOcrEngineStatics::TryCreateFromUserProfileLanguages is slot 10; IOcrLine::get_Text is slot 7.
const (
	vtblIClosableClose = 6

	vtblIOcrEngineStaticsMaxDim              = 6
	vtblIOcrEngineStaticsTryCreateUserProf   = 10
	vtblIOcrEngineRecognizeAsync             = 6
	vtblIOcrResultGetLines                   = 6
	vtblIOcrLineGetWords                     = 6
	vtblIOcrLineGetText                      = 7
	vtblIOcrWordGetBoundingRect              = 6
	vtblIOcrWordGetText                      = 7
	vtblIVectorViewGetAt                     = 6
	vtblIVectorViewGetSize                   = 7
	vtblIAsyncInfoGetStatus                  = 7
	vtblIAsyncInfoGetErrorCode               = 8
	vtblIAsyncInfoCancel                     = 9
	vtblIAsyncInfoClose                      = 10
	vtblIAsyncOperationGetResults            = 8
	vtblISoftwareBitmapFactoryCreateWithAlph = 7
	vtblISoftwareBitmapLockBuffer            = 15
	vtblIBitmapBufferGetPlaneDescription     = 7
	vtblIMemoryBufferCreateReference         = 6
	vtblIMemoryBufferByteAccessGetBuffer     = 3 // inherits IUnknown directly
)

var (
	modCombase                    = windows.NewLazySystemDLL("combase.dll")
	procRoInitialize              = modCombase.NewProc("RoInitialize")
	procRoUninitialize            = modCombase.NewProc("RoUninitialize")
	procRoGetActivationFactory    = modCombase.NewProc("RoGetActivationFactory")
	procWindowsCreateString       = modCombase.NewProc("WindowsCreateString")
	procWindowsDeleteString       = modCombase.NewProc("WindowsDeleteString")
	procWindowsGetStringRawBuffer = modCombase.NewProc("WindowsGetStringRawBuffer")
)

var (
	iidIOcrEngineStatics = windows.GUID{
		Data1: 0x5bffa85a, Data2: 0x3384, Data3: 0x3540,
		Data4: [8]byte{0x99, 0x40, 0x69, 0x91, 0x20, 0xd4, 0x28, 0xa8},
	}
	iidISoftwareBitmapFactory = windows.GUID{
		Data1: 0xc99feb69, Data2: 0x2d62, Data3: 0x4d47,
		Data4: [8]byte{0xa6, 0xb3, 0x4f, 0xdb, 0x6a, 0x07, 0xfd, 0xf8},
	}
	iidIBitmapBuffer = windows.GUID{
		Data1: 0xa53e04c4, Data2: 0x399c, Data3: 0x438c,
		Data4: [8]byte{0xb2, 0x8f, 0xa6, 0x3a, 0x6b, 0x83, 0xd1, 0xa1},
	}
	iidIMemoryBuffer = windows.GUID{
		Data1: 0xfbc4dd2a, Data2: 0x245b, Data3: 0x11e4,
		Data4: [8]byte{0xaf, 0x98, 0x68, 0x94, 0x23, 0x26, 0x0c, 0xf8},
	}
	iidIMemoryBufferByteAccess = windows.GUID{
		Data1: 0x5b0d3235, Data2: 0x4dba, Data3: 0x4d44,
		Data4: [8]byte{0x86, 0x5e, 0x8f, 0x1d, 0x0e, 0x4f, 0xd0, 0x4d},
	}
	iidIAsyncInfo = windows.GUID{
		Data1: 0x00000036, Data2: 0x0000, Data3: 0x0000,
		Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIClosable = windows.GUID{
		Data1: 0x30d5a829, Data2: 0x7fa4, Data3: 0x4026,
		Data4: [8]byte{0x83, 0xbb, 0xd7, 0x5b, 0xae, 0x4e, 0xa9, 0x9e},
	}
)

type winrtRect struct {
	_      structs.HostLayout
	X      float32
	Y      float32
	Width  float32
	Height float32
}

type bitmapPlaneDescription struct {
	_          structs.HostLayout
	StartIndex int32
	Width      int32
	Height     int32
	Stride     int32
}

var (
	_ [16 - unsafe.Sizeof(winrtRect{})]byte
	_ [unsafe.Sizeof(winrtRect{}) - 16]byte
	_ [16 - unsafe.Sizeof(bitmapPlaneDescription{})]byte
	_ [unsafe.Sizeof(bitmapPlaneDescription{}) - 16]byte
)

func hrFailed(hr uintptr) bool {
	return int32(uint32(hr)) < 0
}

func createHString(s string) (uintptr, error) {
	u16, err := windows.UTF16FromString(s)
	if err != nil || len(u16) == 0 {
		return 0, fmt.Errorf("winrt: invalid HSTRING input: %w", err)
	}
	length := uint32(len(u16) - 1)
	var hs uintptr
	hr, _, _ := procWindowsCreateString.Call(
		uintptr(unsafe.Pointer(&u16[0])),
		uintptr(length),
		uintptr(unsafe.Pointer(&hs)),
	)
	if hrFailed(hr) {
		return 0, fmt.Errorf("winrt: WindowsCreateString failed (hr=0x%08x)", uint32(hr))
	}
	return hs, nil
}

func deleteHString(hs uintptr) {
	if hs != 0 {
		_, _, _ = procWindowsDeleteString.Call(hs)
	}
}

func hstringToGo(hs uintptr) string {
	if hs == 0 {
		return ""
	}
	var length uint32
	ptr, _, _ := procWindowsGetStringRawBuffer.Call(hs, uintptr(unsafe.Pointer(&length)))
	if ptr == 0 || length == 0 {
		return ""
	}
	return windows.UTF16ToString(unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), length))
}

func comQueryInterface(obj uintptr, iid *windows.GUID) (uintptr, error) {
	if obj == 0 || iid == nil {
		return 0, errors.New("winrt: nil COM object or IID")
	}
	var out uintptr
	hr := comCall(obj, vtblIUnknownQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&out)))
	if hrFailed(hr) || out == 0 {
		return 0, fmt.Errorf("winrt: QueryInterface failed (hr=0x%08x)", uint32(hr))
	}
	return out, nil
}

func comCloseAndRelease(obj uintptr) {
	if obj == 0 {
		return
	}
	if closable, err := comQueryInterface(obj, &iidIClosable); err == nil {
		_ = comCall(closable, vtblIClosableClose)
		comRelease(closable)
	}
	comRelease(obj)
}

func writeRGBAToSoftwareBitmap(softBmp uintptr, img *image.RGBA) error {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	var bmpBuf uintptr
	hr := comCall(softBmp, vtblISoftwareBitmapLockBuffer, uintptr(bitmapBufAccessWrite), uintptr(unsafe.Pointer(&bmpBuf)))
	if hrFailed(hr) || bmpBuf == 0 {
		return fmt.Errorf("winrt: SoftwareBitmap.LockBuffer failed (hr=0x%08x)", uint32(hr))
	}
	defer comCloseAndRelease(bmpBuf)

	bmpBufIface, err := comQueryInterface(bmpBuf, &iidIBitmapBuffer)
	if err != nil {
		return err
	}
	defer comRelease(bmpBufIface)

	var plane bitmapPlaneDescription
	hr = comCall(bmpBufIface, vtblIBitmapBufferGetPlaneDescription, 0, uintptr(unsafe.Pointer(&plane)))
	if hrFailed(hr) {
		return fmt.Errorf("winrt: IBitmapBuffer.GetPlaneDescription failed (hr=0x%08x)", uint32(hr))
	}
	if plane.StartIndex < 0 || plane.Stride < int32(w*4) {
		return fmt.Errorf("winrt: invalid bitmap plane layout (start=%d stride=%d width=%d)", plane.StartIndex, plane.Stride, w)
	}

	memBuf, err := comQueryInterface(bmpBuf, &iidIMemoryBuffer)
	if err != nil {
		return err
	}
	defer comRelease(memBuf)

	var memRef uintptr
	hr = comCall(memBuf, vtblIMemoryBufferCreateReference, uintptr(unsafe.Pointer(&memRef)))
	if hrFailed(hr) || memRef == 0 {
		return fmt.Errorf("winrt: IMemoryBuffer.CreateReference failed (hr=0x%08x)", uint32(hr))
	}
	defer comCloseAndRelease(memRef)

	byteAccess, err := comQueryInterface(memRef, &iidIMemoryBufferByteAccess)
	if err != nil {
		return err
	}
	defer comRelease(byteAccess)

	var dataPtr uintptr
	var capacity uint32
	hr = comCall(byteAccess, vtblIMemoryBufferByteAccessGetBuffer, uintptr(unsafe.Pointer(&dataPtr)), uintptr(unsafe.Pointer(&capacity)))
	if hrFailed(hr) || dataPtr == 0 {
		return fmt.Errorf("winrt: IMemoryBufferByteAccess.GetBuffer failed (hr=0x%08x)", uint32(hr))
	}
	needed := uint64(plane.StartIndex) + uint64(h-1)*uint64(plane.Stride) + uint64(w*4)
	if needed > uint64(capacity) {
		return fmt.Errorf("winrt: bitmap buffer too small (need=%d cap=%d)", needed, capacity)
	}

	dst := unsafe.Slice((*byte)(unsafe.Pointer(dataPtr)), capacity)
	for y := 0; y < h; y++ {
		dRow := int(plane.StartIndex) + y*int(plane.Stride)
		sRow := img.PixOffset(b.Min.X, b.Min.Y+y)
		for x := 0; x < w; x++ {
			si := sRow + x*4
			di := dRow + x*4
			dst[di] = img.Pix[si+2]   // B
			dst[di+1] = img.Pix[si+1] // G
			dst[di+2] = img.Pix[si]   // R
			dst[di+3] = img.Pix[si+3] // A
		}
	}
	return nil
}

func recognizeTextBlocksPlatform(ctx context.Context, img *image.RGBA, opts OCROptions) ([]OCRBlock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := procRoInitialize.Find(); err != nil {
		return nil, ErrNativeOCRUnavailable
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	roHR, _, _ := procRoInitialize.Call(roInitMultithreaded)
	if uint32(roHR) == hrOK || uint32(roHR) == hrFalse {
		defer procRoUninitialize.Call()
	} else if uint32(roHR) != hrRPCChangedMode {
		return nil, ErrNativeOCRUnavailable
	}

	hsOcrClass, err := createHString("Windows.Media.Ocr.OcrEngine")
	if err != nil {
		return nil, err
	}
	defer deleteHString(hsOcrClass)

	var ocrStatics uintptr
	hr, _, _ := procRoGetActivationFactory.Call(
		hsOcrClass,
		uintptr(unsafe.Pointer(&iidIOcrEngineStatics)),
		uintptr(unsafe.Pointer(&ocrStatics)),
	)
	if hrFailed(hr) || ocrStatics == 0 {
		return nil, ErrNativeOCRUnavailable
	}
	defer comRelease(ocrStatics)

	var maxDim uint32
	if !hrFailed(comCall(ocrStatics, vtblIOcrEngineStaticsMaxDim, uintptr(unsafe.Pointer(&maxDim)))) && maxDim > 0 {
		b := img.Bounds()
		if uint32(b.Dx()) > maxDim || uint32(b.Dy()) > maxDim {
			return nil, fmt.Errorf("winrt ocr: image %dx%d exceeds MaxImageDimension %d", b.Dx(), b.Dy(), maxDim)
		}
	}

	var ocrEngine uintptr
	hr = comCall(ocrStatics, vtblIOcrEngineStaticsTryCreateUserProf, uintptr(unsafe.Pointer(&ocrEngine)))
	if hrFailed(hr) || ocrEngine == 0 {
		return nil, ErrNativeOCRUnavailable
	}
	defer comRelease(ocrEngine)

	hsBmpClass, err := createHString("Windows.Graphics.Imaging.SoftwareBitmap")
	if err != nil {
		return nil, err
	}
	defer deleteHString(hsBmpClass)

	var bmpFactory uintptr
	hr, _, _ = procRoGetActivationFactory.Call(
		hsBmpClass,
		uintptr(unsafe.Pointer(&iidISoftwareBitmapFactory)),
		uintptr(unsafe.Pointer(&bmpFactory)),
	)
	if hrFailed(hr) || bmpFactory == 0 {
		return nil, ErrNativeOCRUnavailable
	}
	defer comRelease(bmpFactory)

	b := img.Bounds()
	var softBmp uintptr
	hr = comCall(
		bmpFactory,
		vtblISoftwareBitmapFactoryCreateWithAlph,
		uintptr(bitmapFormatBgra8),
		uintptr(int32(b.Dx())),
		uintptr(int32(b.Dy())),
		uintptr(bitmapAlphaPremul),
		uintptr(unsafe.Pointer(&softBmp)),
	)
	if hrFailed(hr) || softBmp == 0 {
		return nil, fmt.Errorf("winrt ocr: SoftwareBitmap.CreateWithAlpha failed (hr=0x%08x)", uint32(hr))
	}
	defer comCloseAndRelease(softBmp)

	// Exclusive BitmapBuffer lock is acquired, populated, and strictly closed before RecognizeAsync.
	if err := writeRGBAToSoftwareBitmap(softBmp, img); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var asyncOp uintptr
	hr = comCall(ocrEngine, vtblIOcrEngineRecognizeAsync, softBmp, uintptr(unsafe.Pointer(&asyncOp)))
	if hrFailed(hr) || asyncOp == 0 {
		return nil, fmt.Errorf("winrt ocr: RecognizeAsync failed (hr=0x%08x)", uint32(hr))
	}
	defer comRelease(asyncOp)

	asyncInfo, err := comQueryInterface(asyncOp, &iidIAsyncInfo)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = comCall(asyncInfo, vtblIAsyncInfoClose)
		comRelease(asyncInfo)
	}()

	for {
		var status int32
		hr = comCall(asyncInfo, vtblIAsyncInfoGetStatus, uintptr(unsafe.Pointer(&status)))
		if hrFailed(hr) {
			return nil, fmt.Errorf("winrt ocr: IAsyncInfo.get_Status failed (hr=0x%08x)", uint32(hr))
		}
		switch status {
		case asyncStatusCompleted:
			goto completed
		case asyncStatusCanceled:
			return nil, context.Canceled
		case asyncStatusError:
			var errCode uint32
			_ = comCall(asyncInfo, vtblIAsyncInfoGetErrorCode, uintptr(unsafe.Pointer(&errCode)))
			return nil, fmt.Errorf("winrt ocr: RecognizeAsync failed (hr=0x%08x)", errCode)
		case asyncStatusStarted:
		default:
			return nil, fmt.Errorf("winrt ocr: unexpected async status %d", status)
		}
		if err := ctx.Err(); err != nil {
			_ = comCall(asyncInfo, vtblIAsyncInfoCancel)
			return nil, err
		}
		time.Sleep(winrtOCRPollInterval)
	}

completed:
	var ocrResult uintptr
	hr = comCall(asyncOp, vtblIAsyncOperationGetResults, uintptr(unsafe.Pointer(&ocrResult)))
	if hrFailed(hr) || ocrResult == 0 {
		return nil, fmt.Errorf("winrt ocr: GetResults failed (hr=0x%08x)", uint32(hr))
	}
	defer comRelease(ocrResult)

	var linesView uintptr
	hr = comCall(ocrResult, vtblIOcrResultGetLines, uintptr(unsafe.Pointer(&linesView)))
	if hrFailed(hr) || linesView == 0 {
		return nil, fmt.Errorf("winrt ocr: OcrResult.get_Lines failed (hr=0x%08x)", uint32(hr))
	}
	defer comRelease(linesView)

	var lineCount uint32
	hr = comCall(linesView, vtblIVectorViewGetSize, uintptr(unsafe.Pointer(&lineCount)))
	if hrFailed(hr) {
		return nil, fmt.Errorf("winrt ocr: lines get_Size failed (hr=0x%08x)", uint32(hr))
	}

	blocks := make([]OCRBlock, 0, min(int(lineCount)*4, opts.MaxBlocks))
	for i := uint32(0); i < lineCount && len(blocks) < winrtOCRHardBlockCap; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var ocrLine uintptr
		hr = comCall(linesView, vtblIVectorViewGetAt, uintptr(i), uintptr(unsafe.Pointer(&ocrLine)))
		if hrFailed(hr) || ocrLine == 0 {
			continue
		}
		var wordsView uintptr
		wHR := comCall(ocrLine, vtblIOcrLineGetWords, uintptr(unsafe.Pointer(&wordsView)))
		if !hrFailed(wHR) && wordsView != 0 {
			var wordCount uint32
			if !hrFailed(comCall(wordsView, vtblIVectorViewGetSize, uintptr(unsafe.Pointer(&wordCount)))) {
				wordBlocks := make([]OCRBlock, 0, min(int(wordCount), winrtOCRHardBlockCap-len(blocks)))
				var (
					hasUnion   bool
					minX, minY float64
					maxX, maxY float64
				)
				for j := uint32(0); j < wordCount && len(blocks)+len(wordBlocks) < winrtOCRHardBlockCap; j++ {
					var ocrWord uintptr
					if hrFailed(comCall(wordsView, vtblIVectorViewGetAt, uintptr(j), uintptr(unsafe.Pointer(&ocrWord)))) || ocrWord == 0 {
						continue
					}
					var rc winrtRect
					rHR := comCall(ocrWord, vtblIOcrWordGetBoundingRect, uintptr(unsafe.Pointer(&rc)))
					var hText uintptr
					tHR := comCall(ocrWord, vtblIOcrWordGetText, uintptr(unsafe.Pointer(&hText)))
					if !hrFailed(rHR) && !hrFailed(tHR) && hText != 0 {
						text := hstringToGo(hText)
						if text != "" {
							bRect := domain.Rect{
								X:      float64(rc.X),
								Y:      float64(rc.Y),
								Width:  float64(rc.Width),
								Height: float64(rc.Height),
							}
							wordBlocks = append(wordBlocks, OCRBlock{
								Text:       text,
								Bounds:     bRect,
								Confidence: 1.0,
							})
							if !hasUnion {
								minX, minY = bRect.X, bRect.Y
								maxX, maxY = bRect.X+bRect.Width, bRect.Y+bRect.Height
								hasUnion = true
							} else {
								minX = min(minX, bRect.X)
								minY = min(minY, bRect.Y)
								maxX = max(maxX, bRect.X+bRect.Width)
								maxY = max(maxY, bRect.Y+bRect.Height)
							}
						}
					}
					deleteHString(hText)
					comRelease(ocrWord)
				}
				if wordCount > 1 && hasUnion && len(blocks) < winrtOCRHardBlockCap {
					var hLineText uintptr
					ltHR := comCall(ocrLine, vtblIOcrLineGetText, uintptr(unsafe.Pointer(&hLineText)))
					if !hrFailed(ltHR) && hLineText != 0 {
						lineText := hstringToGo(hLineText)
						if lineText != "" {
							blocks = append(blocks, OCRBlock{
								Text: lineText,
								Bounds: domain.Rect{
									X:      minX,
									Y:      minY,
									Width:  maxX - minX,
									Height: maxY - minY,
								},
								Confidence: 1.0,
							})
						}
					}
					deleteHString(hLineText)
				}
				for _, wb := range wordBlocks {
					if len(blocks) >= winrtOCRHardBlockCap {
						break
					}
					blocks = append(blocks, wb)
				}
			}
			comRelease(wordsView)
		}
		comRelease(ocrLine)
	}
	return blocks, nil
}
