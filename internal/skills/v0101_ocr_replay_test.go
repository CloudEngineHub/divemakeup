package skills

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/decision/grounding"
	"github.com/web-casa/divemakeup/internal/domain"
)

const ocrOnlySkillYAML = `---
name: ocr-only-sample
description: "Uses native OCR fallback anchor without AX or VLM."
license: Apache-2.0
dive_desktop:
  schema_version: 1
  execution_mode: guide_only
  os: [darwin, windows, linux]
  apps:
    - display_name: "Sample App"
      bundle_ids: ["com.example.Sample"]
  required_capabilities: [screen_read]
  risk_ceiling: L0
  sensitive_policy: default_hard_floor
  steps:
    - id: click-export
      title: "Click Export"
      instruction: "Click the Export PNG label."
      precondition:
        active_app_match: true
        window_not_sensitive: true
      anchor_strategy:
        ocr:
          text_contains: ["Export PNG", "Export"]
          exact_match: false
      visual_cue:
        kind: spotlight
        color: cyan
        label: "Export PNG"
      postcondition_verify:
        mode: any_of
        checks:
          - kind: manual_confirm
---

# ocr-only-sample
`

func TestOCRAnchorValidationAndCatalogBackwardCompat(t *testing.T) {
	// 1. OCR-only skill parses and round-trips through cloneSkillDocument cleanly.
	doc, err := ParseSkillMarkdown([]byte(ocrOnlySkillYAML), TrustUserLocal)
	if err != nil {
		t.Fatalf("ParseSkillMarkdown(ocr-only) failed: %v", err)
	}
	if doc.Desktop.Steps[0].AnchorStrategy.OCR == nil {
		t.Fatal("expected OCR anchor parsed")
	}
	cloned := cloneSkillDocument(doc)
	cloned.Desktop.Steps[0].AnchorStrategy.OCR.TextContains[0] = "MUTATED"
	if doc.Desktop.Steps[0].AnchorStrategy.OCR.TextContains[0] == "MUTATED" {
		t.Fatal("cloneSkillDocument must deep-copy OCR.TextContains")
	}

	// 2. Reject invalid OCR anchors: empty, >8 entries, >120 runes, BiDi/control, secret/PII.
	badCases := []struct {
		name string
		ocr  *OCRAnchor
	}{
		{"empty_list", &OCRAnchor{TextContains: nil}},
		{"blank_entry", &OCRAnchor{TextContains: []string{"   "}}},
		{"too_many_entries", &OCRAnchor{TextContains: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}},
		{"too_long_runes", &OCRAnchor{TextContains: []string{strings.Repeat("x", MaxOCRTextContainsRunes+1)}}},
		{"bidi_rune", &OCRAnchor{TextContains: []string{"Export\u202ePNG"}}},
		{"control_rune", &OCRAnchor{TextContains: []string{"Export\x00PNG"}}},
		{"email_pii", &OCRAnchor{TextContains: []string{"alice@example.com"}}},
		{"private_ipv4", &OCRAnchor{TextContains: []string{"Connect 192.168.1.42"}}},
		{"phone_pii", &OCRAnchor{TextContains: []string{"Call 415-555-0199"}}},
		{"secret_token", &OCRAnchor{TextContains: []string{"sk-proj-1234567890abcdefghij"}}},
		{"jwt_token", &OCRAnchor{TextContains: []string{"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3OCJ9.abcdefghijkl"}}},
	}
	for _, tc := range badCases {
		bad := cloneSkillDocument(doc)
		bad.Desktop.Steps[0].AnchorStrategy = AnchorStrategy{OCR: tc.ocr}
		if err := bad.Validate(); err == nil {
			t.Errorf("case %q: expected Validate() error, got nil", tc.name)
		}
	}

	// 3. Dry-run skill must declare RiskL0 and forbid controlled_input/action_hint.
	dryDoc := cloneSkillDocument(doc)
	dryDoc.Desktop.ExecutionMode = ExecutionModeDryRun
	if err := dryDoc.Validate(); err != nil {
		t.Fatalf("valid dry_run L0 skill failed Validate(): %v", err)
	}
	dryDoc.Desktop.RiskCeiling = RiskL2
	if err := dryDoc.Validate(); err == nil {
		t.Fatal("expected dry_run with RiskL2 to fail Validate()")
	}
	dryDoc.Desktop.RiskCeiling = RiskL0
	dryDoc.Desktop.RequiredCapabilities = []Capability{CapScreenRead, CapControlledInput}
	if err := dryDoc.Validate(); err == nil {
		t.Fatal("expected dry_run with controlled_input to fail Validate()")
	}
	dryDoc.Desktop.RequiredCapabilities = []Capability{CapScreenRead}
	dryDoc.Desktop.Steps[0].ActionHint = &ActionHint{Kind: domain.ActionClick}
	if err := dryDoc.Validate(); err == nil {
		t.Fatal("expected dry_run with action_hint to fail Validate()")
	}

	// 4. All 14 official catalog skills remain strictly guide_only (never auto_replay).
	starterRoot, _ := filepath.Abs("starter")
	catalogRoot, _ := filepath.Abs(filepath.Join("..", "..", "catalog", "skills"))
	allDirs := append(listSkillSubdirs(t, starterRoot), listSkillSubdirs(t, catalogRoot)...)
	if len(allDirs) != 14 {
		t.Fatalf("expected 14 official skills, got %d", len(allDirs))
	}
	for _, dir := range allDirs {
		d, err := ParseSkillDir(dir, TrustRegistrySigned)
		if err != nil {
			t.Fatalf("ParseSkillDir(%s): %v", dir, err)
		}
		if d.Desktop.ExecutionMode != ExecModeGuideOnly {
			t.Fatalf("official skill %q has mode %q, want guide_only", d.Name, d.Desktop.ExecutionMode)
		}
		sess, err := NewSkillSession(d, SessionOptions{M1Only: false})
		if err != nil {
			t.Fatalf("NewSkillSession(%s): %v", d.Name, err)
		}
		if sess.EffectiveMode() != ExecModeGuideOnly {
			t.Fatalf("official skill %q effective mode %q, want guide_only", d.Name, sess.EffectiveMode())
		}
	}
}

func TestResolveStepAnchor_ThreeTierAX_OCR_VLM_ROI(t *testing.T) {
	win := domain.WindowIdentity{
		WindowID: "win-1",
		AppID:    "com.example.Sample",
		Title:    "Sample App",
		Bounds:   domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
	}
	var jpg bytes.Buffer
	_ = jpeg.Encode(&jpg, solidRGBA(image.Rect(0, 0, 1000, 600), color.RGBA{R: 120, G: 130, B: 140, A: 255}), &jpeg.Options{Quality: 85})

	roi := RelativeROI{X: 0.70, Y: 0.10, Width: 0.20, Height: 0.10} // center (800, 90)
	step := SkillStep{
		ID:          "tier-test",
		Title:       "Export",
		Instruction: "Click Export",
		AnchorStrategy: AnchorStrategy{
			AX:          &AXAnchor{Role: "button", NameContains: []string{"Export"}},
			OCR:         &OCRAnchor{TextContains: []string{"Export   PNG"}},
			VLM:         &VLMAnchor{VisualDesc: "Export button", ZoomCropHint: true},
			RelativeROI: &roi,
		},
	}

	vlm := &stubVLMResolver{pt: domain.Point{X: 40, Y: 20}}

	// 1. AX wins over OCR, VLM, and RelativeROI ($0 tokens).
	rect, src, err := ResolveStepAnchor(context.Background(), vlm, step, StepObservation{
		ActiveWindow: win,
		Elements: []grounding.Element{
			{ID: "ax-1", Role: "AXButton", Name: "Export", Bounds: domain.Rect{X: 100, Y: 100, Width: 80, Height: 32}, Enabled: true},
		},
		OCRBlocks: []OCRTextBlock{
			{Text: "Export PNG", Bounds: domain.Rect{X: 760, Y: 70, Width: 80, Height: 28}, Confidence: 0.99},
		},
		FrameJPEG: jpg.Bytes(),
	}, false)
	if err != nil || src != "ax_exact" || rect.X != 100 || vlm.called != 0 {
		t.Fatalf("expected Tier-1 ax_exact (0 VLM calls), got src=%q rect=%+v calls=%d err=%v", src, rect, vlm.called, err)
	}

	// 2. OCR wins over VLM and RelativeROI ($0 tokens, zero network); disambiguates multiple matches by ROI proximity.
	nearROI := domain.Rect{X: 760, Y: 75, Width: 90, Height: 28} // center (805, 89)
	farHigh := domain.Rect{X: 50, Y: 50, Width: 90, Height: 28}  // center (95, 64)
	rect, src, err = ResolveStepAnchor(context.Background(), vlm, step, StepObservation{
		ActiveWindow: win,
		OCRBlocks: []OCRTextBlock{
			{Text: "Export   PNG", Bounds: domain.Rect{X: 760, Y: 75, Width: 90, Height: 28}, Confidence: 0.20}, // low conf skipped
			{Text: "Export PNG", Bounds: domain.Rect{X: 760, Y: 75, Width: 90, Height: 28}, Confidence: math.NaN()},
			{Text: "Export PNG", Bounds: farHigh, Confidence: 0.99},
			{Text: "export png", Bounds: nearROI, Confidence: 0.80},
			{Text: "Export PNG", Bounds: domain.Rect{X: 1200, Y: 100, Width: 90, Height: 28}, Confidence: 0.99}, // outside window
		},
		FrameJPEG: jpg.Bytes(),
	}, false)
	if err != nil || src != "ocr_native" || rect != nearROI || vlm.called != 0 {
		t.Fatalf("expected Tier-2 ocr_native selecting nearROI with 0 VLM calls, got src=%q rect=%+v calls=%d err=%v", src, rect, vlm.called, err)
	}

	// 3. ExactMatch mode rejects partial substring containment.
	exactStep := step
	exactStep.AnchorStrategy.AX = nil
	exactStep.AnchorStrategy.OCR = &OCRAnchor{TextContains: []string{"Export"}, ExactMatch: true}
	_, src, err = ResolveStepAnchor(context.Background(), nil, exactStep, StepObservation{
		ActiveWindow: win,
		OCRBlocks: []OCRTextBlock{
			{Text: "Export PNG", Bounds: nearROI, Confidence: 0.95},
		},
	}, false)
	if err != nil || src != "relative_roi" {
		t.Fatalf("expected ExactMatch mismatch to fall through to relative_roi, got src=%q err=%v", src, err)
	}

	// 4. Sensitive rect overlap fails closed when only matching OCR block is sensitive.
	sensStep := exactStep
	sensStep.AnchorStrategy.OCR = &OCRAnchor{TextContains: []string{"Export"}}
	_, _, err = ResolveStepAnchor(context.Background(), vlm, sensStep, StepObservation{
		ActiveWindow: win,
		OCRBlocks: []OCRTextBlock{
			{Text: "Export", Bounds: domain.Rect{X: 200, Y: 200, Width: 60, Height: 24}, Confidence: 0.95},
		},
		SensitiveRects: []domain.Rect{{X: 190, Y: 190, Width: 80, Height: 44}},
		FrameJPEG:      jpg.Bytes(),
	}, false)
	if !errors.Is(err, grounding.ErrHitTestSensitiveTarget) {
		t.Fatalf("expected ErrHitTestSensitiveTarget when OCR match overlaps SensitiveRects, got: %v", err)
	}
	if vlm.called != 0 {
		t.Fatal("VLM must NOT be called when OCR hit failed closed on SensitiveRects")
	}

	// 5. No OCR match -> falls through to VLM ZoomCrop -> RelativeROI.
	_, src, err = ResolveStepAnchor(context.Background(), vlm, step, StepObservation{
		ActiveWindow: win,
		OCRBlocks: []OCRTextBlock{
			{Text: "Unrelated label", Bounds: nearROI, Confidence: 0.95},
		},
		FrameJPEG: jpg.Bytes(),
	}, false)
	if err != nil || src != "vlm_zoom" || vlm.called != 1 {
		t.Fatalf("expected Tier-3 vlm_zoom fallback, got src=%q calls=%d err=%v", src, vlm.called, err)
	}

	// 6. strict_ax_only skips Tier-2 OCR (and Tier-3 VLM) even when OCRBlocks match.
	vlmStrict := &stubVLMResolver{pt: domain.Point{X: 40, Y: 20}}
	strictStep := step
	strictStep.AnchorStrategy.AX = nil
	_, src, err = ResolveStepAnchor(context.Background(), vlmStrict, strictStep, StepObservation{
		ActiveWindow: win,
		OCRBlocks: []OCRTextBlock{
			{Text: "Export PNG", Bounds: nearROI, Confidence: 0.99},
		},
		FrameJPEG: jpg.Bytes(),
	}, true)
	if err != nil || src != "relative_roi" || vlmStrict.called != 0 {
		t.Fatalf("strict_ax_only MUST skip OCR Tier 2 and VLM Tier 3, got src=%q calls=%d err=%v", src, vlmStrict.called, err)
	}
	noROIStrict := strictStep
	noROIStrict.AnchorStrategy.RelativeROI = nil
	if _, _, err := ResolveStepAnchor(context.Background(), vlmStrict, noROIStrict, StepObservation{
		ActiveWindow: win,
		OCRBlocks: []OCRTextBlock{
			{Text: "Export PNG", Bounds: nearROI, Confidence: 0.99},
		},
		FrameJPEG: jpg.Bytes(),
	}, true); !errors.Is(err, grounding.ErrNoGroundingSource) {
		t.Fatalf("strict_ax_only without AX or RelativeROI expected ErrNoGroundingSource even with matching OCR, got: %v", err)
	}
}

func makeAutoReplaySkill(t *testing.T, trust TrustTier) *SkillDocument {
	t.Helper()
	yml := strings.ReplaceAll(minimalValidSkill, "execution_mode: guide_only", "execution_mode: auto_replay")
	yml = strings.ReplaceAll(yml, "risk_ceiling: L0", "risk_ceiling: L2")
	yml = strings.ReplaceAll(yml, "[screen_read, ax_read]", "[screen_read, ax_read, controlled_input]")
	yml = strings.ReplaceAll(yml,
		"visual_cue:",
		"action_hint:\n        kind: click\n        summary: \"Click Save\"\n      visual_cue:")
	doc, err := ParseSkillMarkdown([]byte(yml), trust)
	if err != nil {
		t.Fatalf("ParseSkillMarkdown(auto_replay, %s): %v", trust, err)
	}
	return doc
}

func TestSkillSession_AutoReplayTrustGatesAndDryRunNoWrite(t *testing.T) {
	win := domain.WindowIdentity{
		WindowID: "w-1",
		AppID:    "com.example.Sample",
		Title:    "Sample App",
		Bounds:   domain.Rect{X: 0, Y: 0, Width: 800, Height: 600},
	}
	axObs := StepObservation{
		ActiveWindow: win,
		Elements: []grounding.Element{
			{ID: "btn-1", Role: "AXButton", Name: "Save Document", Bounds: domain.Rect{X: 120, Y: 90, Width: 70, Height: 28}, Enabled: true},
		},
	}

	// 1. Auto-replay strictly downgraded to guide_only on TrustRegistrySigned, TrustWorkspaceUntrusted, TrustBuiltinVerified.
	for _, tc := range []struct {
		name  string
		trust TrustTier
		opts  SessionOptions
	}{
		{"registry_signed", TrustRegistrySigned, SessionOptions{VerifiedLocalState: true}},
		{"builtin_verified", TrustBuiltinVerified, SessionOptions{VerifiedLocalState: true}},
		{"workspace_untrusted", TrustWorkspaceUntrusted, SessionOptions{
			AllowWorkspaceUntrusted: true,
			VerifiedLocalState:      true,
		}},
		{"user_local_m1only", TrustUserLocal, SessionOptions{M1Only: true, VerifiedLocalState: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := makeAutoReplaySkill(t, tc.trust)
			opts := tc.opts
			if tc.trust == TrustWorkspaceUntrusted {
				opts.ApprovedWorkspaceSHA256 = doc.SourceSHA256
			}
			sess, err := NewSkillSession(doc, opts)
			if err != nil {
				t.Fatalf("NewSkillSession(%s): %v", tc.name, err)
			}
			if sess.EffectiveMode() != ExecModeGuideOnly || !sess.DowngradedToGuideOnly() {
				t.Fatalf("expected downgrade to guide_only, got mode=%q downgraded=%v", sess.EffectiveMode(), sess.DowngradedToGuideOnly())
			}
			if _, err := sess.BuildActionProposal(context.Background(), axObs); !errors.Is(err, ErrGuideOnlyMode) {
				t.Fatalf("expected ErrGuideOnlyMode, got: %v", err)
			}
		})
	}

	// 2. DryRun=true previews visual cues and returns ErrDryRunNoWrite (zero OS writes).
	userDoc := makeAutoReplaySkill(t, TrustUserLocal)
	drySess, err := NewSkillSession(userDoc, SessionOptions{DryRun: true, VerifiedLocalState: true})
	if err != nil {
		t.Fatalf("NewSkillSession(DryRun): %v", err)
	}
	if drySess.EffectiveMode() != ExecutionModeDryRun {
		t.Fatalf("expected effectiveMode=dry_run, got %q", drySess.EffectiveMode())
	}
	target, src, err := drySess.ResolveCurrentStepAnchor(context.Background(), axObs)
	if err != nil || src != "ax_exact" {
		t.Fatalf("expected dry-run anchor resolution to work, got src=%q err=%v", src, err)
	}
	cmds, err := BuildVisualCue(userDoc.Desktop.Steps[0], 0, 1, target, win.Bounds, nil, nil)
	if err != nil || len(cmds) == 0 {
		t.Fatalf("expected dry-run visual cues emitted, got len=%d err=%v", len(cmds), err)
	}
	if _, err := drySess.BuildActionProposal(context.Background(), axObs); !errors.Is(err, ErrDryRunNoWrite) {
		t.Fatalf("expected ErrDryRunNoWrite in DryRun mode, got: %v", err)
	}

	// 3. Unverified user_local auto_replay (VerifiedLocalState=false or doc.Unverified=true) downgrades to guide_only;
	// verified user_local (Unverified=false && VerifiedLocalState=true) stays auto_replay with RequireExplicitApproval=false (still SkillTaint=true!).
	verifiedUserDoc := cloneSkillDocument(userDoc)
	verifiedUserDoc.Unverified = false

	unverSess, err := NewSkillSession(verifiedUserDoc, SessionOptions{VerifiedLocalState: false})
	if err != nil {
		t.Fatalf("NewSkillSession(unverified VerifiedLocalState=false): %v", err)
	}
	if unverSess.EffectiveMode() != ExecModeGuideOnly || !unverSess.DowngradedToGuideOnly() {
		t.Fatalf("expected VerifiedLocalState=false downgrade to guide_only, got mode=%q downgraded=%v", unverSess.EffectiveMode(), unverSess.DowngradedToGuideOnly())
	}
	if _, err := unverSess.BuildActionProposal(context.Background(), axObs); !errors.Is(err, ErrGuideOnlyMode) {
		t.Fatalf("expected ErrGuideOnlyMode when VerifiedLocalState=false, got: %v", err)
	}

	flaggedDoc := cloneSkillDocument(userDoc)
	flaggedDoc.Unverified = true
	flaggedSess, err := NewSkillSession(flaggedDoc, SessionOptions{VerifiedLocalState: true})
	if err != nil {
		t.Fatalf("NewSkillSession(doc.Unverified=true): %v", err)
	}
	if flaggedSess.EffectiveMode() != ExecModeGuideOnly || !flaggedSess.DowngradedToGuideOnly() {
		t.Fatalf("expected doc.Unverified=true downgrade to guide_only, got mode=%q downgraded=%v", flaggedSess.EffectiveMode(), flaggedSess.DowngradedToGuideOnly())
	}
	if _, err := flaggedSess.BuildActionProposal(context.Background(), axObs); !errors.Is(err, ErrGuideOnlyMode) {
		t.Fatalf("expected ErrGuideOnlyMode when doc.Unverified=true, got: %v", err)
	}

	verSess, err := NewSkillSession(verifiedUserDoc, SessionOptions{VerifiedLocalState: true})
	if err != nil {
		t.Fatalf("NewSkillSession(verified): %v", err)
	}
	verProp, err := verSess.BuildActionProposal(context.Background(), axObs)
	if err != nil {
		t.Fatalf("BuildActionProposal(verified): %v", err)
	}
	if verProp.RequireExplicitApproval || !verProp.SkillTaint || verProp.Action.TargetPID != 0 {
		t.Fatalf("verified user_local auto_replay MUST set RequireExplicitApproval=false while keeping SkillTaint=true and TargetPID=0: %+v", verProp)
	}
}

func TestRecorder_OCRBlocksScrubbingAndCoalesceAttachment(t *testing.T) {
	now := time.Now()
	rec := NewSkillRecorder(RecorderOptions{
		NowFn: func() time.Time { return now },
	})
	rec.Start()

	win := domain.WindowIdentity{
		WindowID: "w-rec",
		AppID:    "com.example.Editor",
		Title:    "Editor",
		Bounds:   domain.Rect{X: 0, Y: 0, Width: 1000, Height: 600},
	}
	cursor := domain.Point{X: 250, Y: 150}
	sensitiveRect := domain.Rect{X: 600, Y: 100, Width: 200, Height: 40}
	secret := "sk-proj-SUPERSECRET1234567890"
	email := "alice@example.com"

	ev, err := rec.ObserveFrame(RecordObservationInput{
		ObservedAt:     now,
		ActiveWindow:   win,
		CursorPos:      &cursor,
		SensitiveRects: []domain.Rect{sensitiveRect},
		OCRBlocks: []OCRTextBlock{
			{Text: "Export for " + email + " key " + secret, Bounds: domain.Rect{X: 200, Y: 130, Width: 220, Height: 40}, Confidence: 0.94},
			{Text: "Password SecretValue", Bounds: domain.Rect{X: 610, Y: 105, Width: 160, Height: 28}, Confidence: 0.99},
			{Text: "LowConf", Bounds: domain.Rect{X: 220, Y: 140, Width: 60, Height: 20}, Confidence: 0.15},
		},
	})
	if err != nil {
		t.Fatalf("ObserveFrame failed: %v", err)
	}
	if len(ev.OCRBlocks) != 1 {
		t.Fatalf("expected only 1 safe scrubbed OCR block retained, got %+v", ev.OCRBlocks)
	}
	if strings.Contains(ev.OCRBlocks[0].Text, email) || strings.Contains(ev.OCRBlocks[0].Text, secret) || strings.Contains(ev.OCRBlocks[0].Text, "Password SecretValue") {
		t.Fatalf("raw PII/secret leaked into RecordedFrameEvent.OCRBlocks: %q", ev.OCRBlocks[0].Text)
	}

	// BuildDraft attaches scrubbed OCRAnchor alongside AX/RelativeROI and round-trips through SKILL.md!
	draft, err := rec.BuildDraft("ocr-recorded-skill", "Recorded OCR anchor test")
	if err != nil {
		t.Fatalf("BuildDraft failed: %v", err)
	}
	if len(draft.Steps) != 1 || draft.Steps[0].OCR == nil || len(draft.Steps[0].OCR.TextContains) == 0 {
		t.Fatalf("expected OCRAnchor attached in coalesced draft step, got %+v", draft.Steps)
	}
	ocrVal := draft.Steps[0].OCR.TextContains[0]
	if strings.Contains(ocrVal, email) || strings.Contains(ocrVal, secret) {
		t.Fatalf("raw PII/secret leaked into draft OCR anchor: %q", ocrVal)
	}
	if !strings.Contains(ocrVal, "Export for") {
		t.Fatalf("expected safe prefix preserved in scrubbed OCR anchor, got %q", ocrVal)
	}

	md, err := RenderSkillMarkdown(draft)
	if err != nil {
		t.Fatalf("RenderSkillMarkdown failed: %v", err)
	}
	if strings.Contains(md, email) || strings.Contains(md, secret) {
		t.Fatalf("raw PII/secret leaked into rendered SKILL.md:\n%s", md)
	}
	parsed, err := ParseSkillMarkdown([]byte(md), TrustUserLocal)
	if err != nil {
		t.Fatalf("ParseSkillMarkdown round-trip failed: %v", err)
	}
	if parsed.Desktop.Steps[0].AnchorStrategy.OCR == nil || len(parsed.Desktop.Steps[0].AnchorStrategy.OCR.TextContains) == 0 {
		t.Fatalf("expected parsed SKILL.md to preserve anchor_strategy.ocr, got %+v", parsed.Desktop.Steps[0].AnchorStrategy)
	}

	// SensitiveOmitted=true MUST prevent attaching any OCR anchor even if OCRBlocks were supplied directly to CoalesceToDraft.
	noLeakDraft, err := CoalesceToDraft("no-leak-ocr", "Skip sensitive AX OCR", []RecordedFrameEvent{
		{
			Seq:              1,
			ObservedAt:       now,
			ActiveWindow:     win,
			CursorRelPos:     &domain.Point{X: 0.25, Y: 0.25},
			SensitiveOmitted: true,
			OCRBlocks:        []OCRTextBlock{{Text: "Sensitive Field Label", Bounds: domain.Rect{X: 200, Y: 130, Width: 150, Height: 40}, Confidence: 0.99}},
		},
	}, nil, RecorderPrivacyReport{}, DefaultSettleWindow)
	if err != nil {
		t.Fatalf("CoalesceToDraft failed: %v", err)
	}
	if noLeakDraft.Steps[0].OCR != nil {
		t.Fatalf("expected nil OCR anchor when SensitiveOmitted=true, got %+v", noLeakDraft.Steps[0].OCR)
	}
}
