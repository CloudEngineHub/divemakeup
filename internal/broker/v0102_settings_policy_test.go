package broker

import (
	"testing"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestV0102SettingsPolicyAndHardFloors(t *testing.T) {
	win := domain.WindowIdentity{AppID: "com.apple.finder", Title: "Desktop"}

	// Standard settings.wifi follows normal ActionOpenApp policy:
	// auto-executes in RelaxedSafe and untainted Standard (RiskL1LowImpact),
	// requires approval for explicit L2 or when the session is web-tainted.
	wifiAct := domain.Action{
		Kind:    domain.ActionOpenApp,
		Text:    "settings.wifi",
		Summary: "Open Wi-Fi settings",
	}
	vRelaxed := ClassifyActionFloor(wifiAct, win, ApprovalTierRelaxedSafe, false)
	if vRelaxed.HardFloor || vRelaxed.NeedsHand || vRelaxed.RequireApproval {
		t.Fatalf("settings.wifi in RelaxedSafe should auto-execute, got %+v", vRelaxed)
	}
	vStd := ClassifyActionFloor(domain.Action{
		Kind:     domain.ActionOpenApp,
		Text:     "settings.wifi",
		Summary:  "Open Wi-Fi settings",
		BaseRisk: domain.RiskL1LowImpact,
	}, win, ApprovalTierStandard, false)
	if vStd.RequireApproval || vStd.HardFloor || vStd.NeedsHand {
		t.Fatalf("untainted settings.wifi (L1) in Standard should auto-execute without hard floor, got %+v", vStd)
	}
	vStdL2 := ClassifyActionFloor(domain.Action{
		Kind:     domain.ActionOpenApp,
		Text:     "settings.wifi",
		Summary:  "Open Wi-Fi settings",
		BaseRisk: domain.RiskL2Interactive,
	}, win, ApprovalTierStandard, false)
	if !vStdL2.RequireApproval || vStdL2.HardFloor {
		t.Fatalf("settings.wifi (L2) in Standard should require non-hard-floor approval, got %+v", vStdL2)
	}
	vStdTainted := ClassifyActionFloor(domain.Action{
		Kind:     domain.ActionOpenApp,
		Text:     "settings.wifi",
		Summary:  "Open Wi-Fi settings",
		BaseRisk: domain.RiskL1LowImpact,
	}, win, ApprovalTierStandard, true)
	if !vStdTainted.RequireApproval || !vStdTainted.HardFloor {
		t.Fatalf("web-tainted settings.wifi in Standard should require hard-floor approval, got %+v", vStdTainted)
	}

	// All 7 security hard-floor topics must ALWAYS escalate in RelaxedSafe, Standard, and Strict.
	hardFloorTopics := []string{
		"settings.firewall",
		"settings.proxy",
		"settings.vpn",
		"settings.privacy",
		"settings.security",
		"settings.accounts",
		"settings.update",
	}
	for _, tier := range []ApprovalTier{ApprovalTierRelaxedSafe, ApprovalTierStandard, ApprovalTierStrict} {
		for _, topic := range hardFloorTopics {
			act := domain.Action{
				Kind:    domain.ActionOpenApp,
				Text:    topic,
				Summary: "Open settings",
			}
			v := ClassifyActionFloor(act, win, tier, false)
			if !v.HardFloor || !v.NeedsHand || !v.RequireApproval || v.EffectiveRisk != domain.RiskL3HighRisk {
				t.Fatalf("hard-floor topic %q in tier %q = %+v, want HardFloor/NeedsHand/RequireApproval/L3", topic, tier, v)
			}
			if err := ValidateApprovalOrigin(v, OriginVoice); err != ErrVoiceApprovalForbidden {
				t.Fatalf("hard-floor topic %q in tier %q must forbid voice approval, got %v", topic, tier, err)
			}
		}
	}

	// FullAuto unattended VM mode remains popup-free for valid allowlisted targets,
	// while still rejecting unknown settings.* targets fail-closed.
	vFullAutoValid := ClassifyActionFloor(domain.Action{
		Kind:    domain.ActionOpenApp,
		Text:    "settings.firewall",
		Summary: "Open firewall settings",
	}, win, ApprovalTierFullAuto, false)
	if vFullAutoValid.RequireApproval || vFullAutoValid.HardFloor {
		t.Fatalf("valid settings.firewall in FullAuto should stay popup-free, got %+v", vFullAutoValid)
	}
	vFullAutoInvalid := ClassifyActionFloor(domain.Action{
		Kind:    domain.ActionOpenApp,
		Text:    "settings.evil",
		Summary: "Open invalid settings",
	}, win, ApprovalTierFullAuto, false)
	if !vFullAutoInvalid.HardFloor || !vFullAutoInvalid.RequireApproval {
		t.Fatalf("invalid settings.evil in FullAuto must fail closed, got %+v", vFullAutoInvalid)
	}

	// Disallowed topics and raw settings URIs fail closed across tiers (including FullAuto).
	invalidTargets := []string{
		"settings.evil",
		"settings.regedit",
		"settings.cmd",
		"settings.unknown",
		"ms-settings:network-proxy",
		"x-apple.systempreferences:foo",
	}
	for _, tier := range []ApprovalTier{ApprovalTierRelaxedSafe, ApprovalTierStandard, ApprovalTierFullAuto} {
		for _, target := range invalidTargets {
			v := ClassifyActionFloor(domain.Action{
				Kind:    domain.ActionOpenApp,
				Text:    target,
				Summary: "Open settings",
			}, win, tier, false)
			if !v.HardFloor || !v.NeedsHand || !v.RequireApproval || v.FloorCategory != "invalid_open_app" {
				t.Fatalf("invalid target %q in tier %q = %+v, want fail-closed invalid_open_app", target, tier, v)
			}
		}
	}

	// ValidateOpenURLTarget must still reject ms-settings: and x-apple.systempreferences:.
	for _, rawURL := range []string{"ms-settings:network-wifi", "x-apple.systempreferences:"} {
		if _, err := domain.ValidateOpenURLTarget(rawURL); err == nil {
			t.Fatalf("ValidateOpenURLTarget(%q) unexpectedly succeeded", rawURL)
		}
	}
}
