//go:build darwin

package observe

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const (
	vnRecognitionLevelAccurate int64 = 0
	vnRecognitionLevelFast     int64 = 1
	darwinOCRMaxUTF8Bytes            = 4096
)

type darwinVisionSyms struct {
	once    sync.Once
	initErr error

	cgBitmapContextCreateImage func(ctx uintptr) uintptr

	clsNSArray              objc.Class
	clsNSDictionary         objc.Class
	clsVNRecognizeTextReq   objc.Class
	clsVNImageReqHandler    objc.Class
	selArrayWithObject      objc.SEL
	selDictionary           objc.SEL
	selSetRecognitionLevel  objc.SEL
	selSetUsesLangCorrect   objc.SEL
	selInitWithCGImageOpts  objc.SEL
	selPerformRequestsError objc.SEL
	selResults              objc.SEL
	selTopCandidates        objc.SEL
	selString               objc.SEL
	selConfidence           objc.SEL
	selBoundingBox          objc.SEL
}

var globalDarwinVisionSyms darwinVisionSyms

func (v *darwinVisionSyms) init() error {
	v.once.Do(func() {
		if err := globalDarwinSyms.init(); err != nil {
			v.initErr = err
			return
		}
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			v.initErr = fmt.Errorf("darwin vision: dlopen CoreGraphics: %w", err)
			return
		}
		if err := registerLibFuncSafe(&v.cgBitmapContextCreateImage, cg, "CGBitmapContextCreateImage"); err != nil {
			v.initErr = err
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/Vision.framework/Vision", purego.RTLD_LAZY); err != nil {
			v.initErr = ErrNativeOCRUnavailable
			return
		}
		v.clsNSArray = objc.GetClass("NSArray")
		v.clsNSDictionary = objc.GetClass("NSDictionary")
		v.clsVNRecognizeTextReq = objc.GetClass("VNRecognizeTextRequest")
		v.clsVNImageReqHandler = objc.GetClass("VNImageRequestHandler")
		if v.clsNSArray == 0 || v.clsNSDictionary == 0 || v.clsVNRecognizeTextReq == 0 || v.clsVNImageReqHandler == 0 {
			v.initErr = ErrNativeOCRUnavailable
			return
		}

		v.selArrayWithObject = objc.RegisterName("arrayWithObject:")
		v.selDictionary = objc.RegisterName("dictionary")
		v.selSetRecognitionLevel = objc.RegisterName("setRecognitionLevel:")
		v.selSetUsesLangCorrect = objc.RegisterName("setUsesLanguageCorrection:")
		v.selInitWithCGImageOpts = objc.RegisterName("initWithCGImage:options:")
		v.selPerformRequestsError = objc.RegisterName("performRequests:error:")
		v.selResults = objc.RegisterName("results")
		v.selTopCandidates = objc.RegisterName("topCandidates:")
		v.selString = objc.RegisterName("string")
		v.selConfidence = objc.RegisterName("confidence")
		v.selBoundingBox = objc.RegisterName("boundingBox")
	})
	return v.initErr
}

func nsStringToGoMax(nsStr objc.ID, maxBytes int) string {
	if nsStr == 0 || maxBytes <= 0 {
		return ""
	}
	ptr := objc.Send[*byte](nsStr, globalDarwinSyms.selUTF8String)
	if ptr == nil {
		return ""
	}
	var out []byte
	for i := 0; i < maxBytes; i++ {
		b := *(*byte)(unsafe.Add(unsafe.Pointer(ptr), i))
		if b == 0 {
			break
		}
		out = append(out, b)
	}
	return string(out)
}

func recognizeTextBlocksPlatform(ctx context.Context, img *image.RGBA, opts OCROptions) ([]OCRBlock, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := globalDarwinVisionSyms.init(); err != nil {
		return nil, err
	}
	d := &globalDarwinSyms
	v := &globalDarwinVisionSyms

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	// Copy into a tight, immutable premultiplied RGBA buffer pinned for the entire Vision call.
	rowBytes := w * 4
	rgbaBuf := make([]byte, rowBytes*h)
	for y := 0; y < h; y++ {
		srcStart := img.PixOffset(b.Min.X, b.Min.Y+y)
		copy(rgbaBuf[y*rowBytes:(y+1)*rowBytes], img.Pix[srcStart:srcStart+rowBytes])
	}

	var pinner runtime.Pinner
	pinner.Pin(&rgbaBuf[0])
	defer pinner.Unpin()

	cs := d.cgColorSpaceCreateDeviceRGB()
	if cs == 0 {
		return nil, errors.New("darwin vision: CGColorSpaceCreateDeviceRGB failed")
	}
	defer d.cgColorSpaceRelease(cs)

	bmpCtx := d.cgBitmapContextCreate(
		unsafe.Pointer(&rgbaBuf[0]),
		uintptr(w),
		uintptr(h),
		8,
		uintptr(rowBytes),
		cs,
		kCGImageAlphaPremultipliedLast|kCGBitmapByteOrder32Big,
	)
	if bmpCtx == 0 {
		return nil, errors.New("darwin vision: CGBitmapContextCreate failed")
	}
	defer d.cgContextRelease(bmpCtx)

	cgImg := v.cgBitmapContextCreateImage(bmpCtx)
	if cgImg == 0 {
		return nil, errors.New("darwin vision: CGBitmapContextCreateImage failed")
	}
	defer d.cgImageRelease(cgImg)

	var blocks []OCRBlock
	runErr := d.withAutoreleasePool(func() error {
		req := objc.ID(v.clsVNRecognizeTextReq).Send(d.selAlloc).Send(d.selInit)
		if req == 0 {
			return ErrNativeOCRUnavailable
		}
		defer req.Send(d.selRelease)

		level := vnRecognitionLevelFast
		if opts.Accurate {
			level = vnRecognitionLevelAccurate
		}
		req.Send(v.selSetRecognitionLevel, level)
		req.Send(v.selSetUsesLangCorrect, false)

		reqArr := objc.ID(v.clsNSArray).Send(v.selArrayWithObject, req)
		if reqArr == 0 {
			return errors.New("darwin vision: failed to create request NSArray")
		}
		emptyOpts := objc.ID(v.clsNSDictionary).Send(v.selDictionary)
		if emptyOpts == 0 {
			return errors.New("darwin vision: failed to create options NSDictionary")
		}

		handler := objc.ID(v.clsVNImageReqHandler).Send(d.selAlloc).Send(v.selInitWithCGImageOpts, cgImg, emptyOpts)
		if handler == 0 {
			return errors.New("darwin vision: VNImageRequestHandler initWithCGImage:options: failed")
		}
		defer handler.Send(d.selRelease)

		var nsErr objc.ID
		if ok := objc.Send[bool](handler, v.selPerformRequestsError, reqArr, &nsErr); !ok {
			if nsErr != 0 {
				return fmt.Errorf("darwin vision: performRequests failed: %s", d.nsErrorString(nsErr))
			}
			return errors.New("darwin vision: performRequests failed")
		}

		results := req.Send(v.selResults)
		if results == 0 {
			return nil
		}
		count := objc.Send[uint64](results, d.selCount)
		if count == 0 {
			return nil
		}
		blocks = make([]OCRBlock, 0, min(int(count), opts.MaxBlocks))
		for i := uint64(0); i < count; i++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			obs := objc.Send[objc.ID](results, d.selObjectAtIndex, i)
			if obs == 0 {
				continue
			}
			cands := objc.Send[objc.ID](obs, v.selTopCandidates, uint64(1))
			if cands == 0 || objc.Send[uint64](cands, d.selCount) == 0 {
				continue
			}
			top := objc.Send[objc.ID](cands, d.selObjectAtIndex, uint64(0))
			if top == 0 {
				continue
			}
			text := nsStringToGoMax(top.Send(v.selString), darwinOCRMaxUTF8Bytes)
			if text == "" {
				continue
			}
			conf := float64(objc.Send[float32](top, v.selConfidence))
			normBox := objc.Send[cgRect](obs, v.selBoundingBox)
			pxBox := ConvertVisionNormalizedBox(normBox.Origin.X, normBox.Origin.Y, normBox.Size.Width, normBox.Size.Height, w, h)
			if !pxBox.Valid() {
				continue
			}
			blocks = append(blocks, OCRBlock{
				Text:       text,
				Bounds:     pxBox,
				Confidence: conf,
			})
		}
		return nil
	})
	if runErr != nil {
		return nil, runErr
	}
	return blocks, nil
}
