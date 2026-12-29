package runtimehost

import (
	"context"
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0111D3ActionTextPostVerify(t *testing.T) {
	baseFrame := makePostVerifyJPEG(t, 320, 240, nil)
	before := basePostVerifyObs(baseFrame)
	before.TargetRevision = 10
	sameAfter := basePostVerifyObs(baseFrame)
	sameAfter.TargetRevision = 10

	noopCapture := func(context.Context) (domain.ObservationSnapshot, error) {
		t.Fatal("ActionText soft-unchanged must not resample unnecessarily")
		return sameAfter, nil
	}

	// 1. Unchanged editable ActionText with TargetPoint -> OK: true, SoftUnchanged: true.
	textWithTarget := domain.Action{
		Kind:        domain.ActionText,
		TargetPoint: domain.Point{X: 150, Y: 112},
		Text:        "hello",
		BaseRisk:    domain.RiskL1LowImpact,
	}
	resUnchanged := runClassicPostVerifierEx(
		context.Background(), before, sameAfter, textWithTarget,
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resUnchanged.OK || !resUnchanged.SoftUnchanged || resUnchanged.Detail != postVerifyTextUnchangedDetail {
		t.Fatalf("expected OK=true SoftUnchanged=true for static targeted ActionText, got %+v", resUnchanged)
	}

	// 2. Unchanged ActionText with identical non-empty TargetRegionDigest (even with zero TargetPoint) -> SoftUnchanged: true.
	beforeDig := basePostVerifyObs(baseFrame)
	beforeDig.TargetRegionDigest = "sha256:same-region"
	afterDig := basePostVerifyObs(baseFrame)
	afterDig.TargetRegionDigest = "sha256:same-region"
	resSameDigest := runClassicPostVerifierEx(
		context.Background(), beforeDig, afterDig, domain.Action{Kind: domain.ActionText, Text: "hello"},
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resSameDigest.OK || !resSameDigest.SoftUnchanged || resSameDigest.Detail != postVerifyTextUnchangedDetail {
		t.Fatalf("expected OK=true SoftUnchanged=true for unchanged TargetRegionDigest ActionText, got %+v", resSameDigest)
	}

	// 3. Tiny 2px blinking caret alone still reports SoftUnchanged: true.
	caretFrame := makePostVerifyJPEG(t, 320, 240, func(img *image.RGBA) {
		for y := 102; y < 120; y++ {
			for x := 150; x < 152; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 10, G: 10, B: 10, A: 255})
			}
		}
	})
	afterCaret := basePostVerifyObs(caretFrame)
	afterCaret.TargetRevision = 10
	resCaret := runClassicPostVerifierEx(
		context.Background(), before, afterCaret, textWithTarget,
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resCaret.OK || !resCaret.SoftUnchanged {
		t.Fatalf("expected 2px caret blink alone to stay SoftUnchanged=true on ActionText, got %+v", resCaret)
	}

	// 4. Changed local ROI around TargetPoint (even if below global threshold) -> OK: true, SoftUnchanged: false.
	localROIFrame := makePostVerifyJPEG(t, 320, 240, func(img *image.RGBA) {
		for y := 108; y < 120; y++ {
			for x := 142; x < 168; x++ {
				img.SetRGBA(x, y, color.RGBA{R: 25, G: 25, B: 30, A: 255})
			}
		}
	})
	afterROI := basePostVerifyObs(localROIFrame)
	afterROI.TargetRevision = 10
	resROI := runClassicPostVerifierEx(
		context.Background(), before, afterROI, textWithTarget,
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resROI.OK || resROI.SoftUnchanged || resROI.Detail != "post-action observation confirmed local target visual change" {
		t.Fatalf("expected changed local ROI to verify ActionText with SoftUnchanged=false, got %+v", resROI)
	}

	// 5. Changed TargetRegionDigest -> OK: true, SoftUnchanged: false.
	afterDigChanged := basePostVerifyObs(baseFrame)
	afterDigChanged.TargetRegionDigest = "sha256:new-region"
	resDigChanged := runClassicPostVerifierEx(
		context.Background(), beforeDig, afterDigChanged, domain.Action{Kind: domain.ActionText, Text: "hello"},
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resDigChanged.OK || resDigChanged.SoftUnchanged {
		t.Fatalf("expected changed TargetRegionDigest to verify ActionText with SoftUnchanged=false, got %+v", resDigChanged)
	}

	// 6. Changed TargetRevision -> OK: true, SoftUnchanged: false.
	afterRevChanged := basePostVerifyObs(baseFrame)
	afterRevChanged.TargetRevision = 11
	resRevChanged := runClassicPostVerifierEx(
		context.Background(), before, afterRevChanged, textWithTarget,
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resRevChanged.OK || resRevChanged.SoftUnchanged {
		t.Fatalf("expected changed TargetRevision to verify ActionText with SoftUnchanged=false, got %+v", resRevChanged)
	}

	// 7. ActionText with no images or no target/digest preserves subtle OK=true, SoftUnchanged=false.
	resNoTarget := runClassicPostVerifierEx(
		context.Background(), before, sameAfter, domain.Action{Kind: domain.ActionText, Text: "https://google.com"},
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resNoTarget.OK || resNoTarget.SoftUnchanged {
		t.Fatalf("expected ActionText without target or digest to stay SoftUnchanged=false, got %+v", resNoTarget)
	}
	resNoImg := runClassicPostVerifierEx(
		context.Background(), basePostVerifyObs(nil), basePostVerifyObs(nil), textWithTarget,
		func() bool { return true }, func() bool { return true }, noopCapture,
		time.Millisecond, time.Millisecond,
	)
	if !resNoImg.OK || resNoImg.SoftUnchanged {
		t.Fatalf("expected ActionText without images to stay SoftUnchanged=false, got %+v", resNoImg)
	}

	// 8. Missing after screenshot, self-pollution, revoked epoch, and degraded exclusion stay fail-closed.
	polluted := basePostVerifyObs(baseFrame)
	polluted.TargetRevision = 10
	polluted.SelfPolluted = true
	for name, res := range map[string]struct {
		ok   bool
		soft bool
	}{
		"missing_after": func() struct {
			ok   bool
			soft bool
		} {
			r := runClassicPostVerifierEx(context.Background(), before, basePostVerifyObs(nil), textWithTarget, func() bool { return true }, func() bool { return true }, noopCapture, time.Millisecond, time.Millisecond)
			return struct {
				ok   bool
				soft bool
			}{r.OK, r.SoftUnchanged}
		}(),
		"self_polluted": func() struct {
			ok   bool
			soft bool
		} {
			r := runClassicPostVerifierEx(context.Background(), before, polluted, textWithTarget, func() bool { return true }, func() bool { return true }, noopCapture, time.Millisecond, time.Millisecond)
			return struct {
				ok   bool
				soft bool
			}{r.OK, r.SoftUnchanged}
		}(),
		"revoked_epoch": func() struct {
			ok   bool
			soft bool
		} {
			r := runClassicPostVerifierEx(context.Background(), before, sameAfter, textWithTarget, func() bool { return false }, func() bool { return true }, noopCapture, time.Millisecond, time.Millisecond)
			return struct {
				ok   bool
				soft bool
			}{r.OK, r.SoftUnchanged}
		}(),
		"unhealthy_observer": func() struct {
			ok   bool
			soft bool
		} {
			r := runClassicPostVerifierEx(context.Background(), before, sameAfter, textWithTarget, func() bool { return true }, func() bool { return false }, noopCapture, time.Millisecond, time.Millisecond)
			return struct {
				ok   bool
				soft bool
			}{r.OK, r.SoftUnchanged}
		}(),
	} {
		if res.ok || res.soft {
			t.Fatalf("%s MUST fail closed (OK=false, SoftUnchanged=false), got %+v", name, res)
		}
	}
}
