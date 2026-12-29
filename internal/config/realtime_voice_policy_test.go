package config

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/web-casa/divemakeup/internal/domain"
)

func TestSessionPolicyVoiceBoundaryAndPlatformSwitchReset(t *testing.T) {
	// 1. Changing Speech.RealtimeVoice triggers RequiresReauthorization and changes PolicyHash.
	cfg1 := DefaultConfig()
	cfg1.Provider.Active = ProviderGemini
	cfg1.Speech.RealtimeVoice = "Puck"
	p1, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg1, SessionID: "s1", Epoch: 1, PinnedDisplayID: "d1"})
	if err != nil {
		t.Fatalf("BuildSessionPolicy p1: %v", err)
	}
	cfg2 := cfg1.Clone()
	cfg2.Speech.RealtimeVoice = "Aoede"
	p2, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg2, SessionID: "s1", Epoch: 1, PinnedDisplayID: "d1"})
	if err != nil {
		t.Fatalf("BuildSessionPolicy p2: %v", err)
	}
	if need, _ := p1.RequiresReauthorization(p2); !need {
		t.Fatal("changing Speech.RealtimeVoice must require reauthorization")
	}
	if p1.PolicyHash() == p2.PolicyHash() {
		t.Fatal("changing Speech.RealtimeVoice must update PolicyHash")
	}

	// 2. Freezing Provider.DoubaoVoice triggers RequiresReauthorization and changes PolicyHash.
	dCfg1 := DefaultConfig()
	dCfg1.Provider.Active = ProviderDoubao
	dCfg1.Provider.DoubaoVoice = DefaultDoubaoVoice
	dp1, err := BuildSessionPolicy(SessionPolicyInput{Config: dCfg1, SessionID: "s2", Epoch: 1, PinnedDisplayID: "d1"})
	if err != nil {
		t.Fatalf("BuildSessionPolicy dp1: %v", err)
	}
	dCfg2 := dCfg1.Clone()
	dCfg2.Provider.DoubaoVoice = "zh_male_vv_jupiter_bigtts"
	dp2, err := BuildSessionPolicy(SessionPolicyInput{Config: dCfg2, SessionID: "s2", Epoch: 1, PinnedDisplayID: "d1"})
	if err != nil {
		t.Fatalf("BuildSessionPolicy dp2: %v", err)
	}
	if dp2.DoubaoVoice() != "zh_male_vv_jupiter_bigtts" {
		t.Fatalf("DoubaoVoice() = %q, want zh_male_vv_jupiter_bigtts", dp2.DoubaoVoice())
	}
	if need, _ := dp1.RequiresReauthorization(dp2); !need {
		t.Fatal("changing Provider.DoubaoVoice must require reauthorization")
	}
	if dp1.PolicyHash() == dp2.PolicyHash() {
		t.Fatal("changing Provider.DoubaoVoice must update PolicyHash")
	}

	// 3. buildPlatformConfigPatch preserves RealtimeVoice on same provider and resets stale voice on provider switch.
	sameGemini, _, _, err := buildPlatformConfigPatch(cfg2, PlatformGemini, "", "", "", "gemini-3.8-live")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch same Gemini: %v", err)
	}
	if sameGemini.Speech.RealtimeVoice != "Aoede" {
		t.Fatalf("same-provider preset should preserve RealtimeVoice, got %q", sameGemini.Speech.RealtimeVoice)
	}
	switchedQwen, _, _, err := buildPlatformConfigPatch(cfg2, PlatformBailian, "cn", "", "", "")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch Gemini->Bailian: %v", err)
	}
	if switchedQwen.Speech.RealtimeVoice != "" {
		t.Fatalf("cross-provider preset Gemini->Bailian must clear stale RealtimeVoice, got %q", switchedQwen.Speech.RealtimeVoice)
	}
	switchedOpenAI, _, _, err := buildPlatformConfigPatch(cfg2, PlatformOpenAI, "", "", "", "")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch Gemini->OpenAI: %v", err)
	}
	if switchedOpenAI.Speech.RealtimeVoice != DefaultTTSVoice {
		t.Fatalf("cross-provider preset Gemini->OpenAI must reset RealtimeVoice to %q, got %q", DefaultTTSVoice, switchedOpenAI.Speech.RealtimeVoice)
	}
	switchedDoubao, _, _, err := buildPlatformConfigPatch(cfg2, PlatformDoubao, "", "", "", "")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch Gemini->Doubao: %v", err)
	}
	if switchedDoubao.Speech.RealtimeVoice != "" {
		t.Fatalf("cross-provider preset Gemini->Doubao must clear stale RealtimeVoice, got %q", switchedDoubao.Speech.RealtimeVoice)
	}
	if switchedDoubao.Provider.DoubaoVoice != DefaultDoubaoVoice {
		t.Fatalf("cross-provider preset Gemini->Doubao must reset DoubaoVoice to %q, got %q", DefaultDoubaoVoice, switchedDoubao.Provider.DoubaoVoice)
	}
	switchedCustom, _, _, err := buildPlatformConfigPatch(cfg2, PlatformOpenRouter, "", "", "", "")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch Gemini->OpenRouter: %v", err)
	}
	if switchedCustom.Speech.RealtimeVoice != "" {
		t.Fatalf("cross-provider preset Gemini->OpenRouter(Custom) must clear stale Gemini RealtimeVoice, got %q", switchedCustom.Speech.RealtimeVoice)
	}

	// 4. Same-provider Doubao re-apply preserves non-empty custom DoubaoVoice and trims whitespace.
	dCfgCustom := dCfg2.Clone()
	dCfgCustom.Provider.DoubaoVoice = "  zh_male_vv_jupiter_bigtts  "
	sameDoubao, _, _, err := buildPlatformConfigPatch(dCfgCustom, PlatformDoubao, "", "", "", "")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch same Doubao: %v", err)
	}
	if sameDoubao.Provider.DoubaoVoice != "zh_male_vv_jupiter_bigtts" {
		t.Fatalf("same-provider Doubao preset should preserve trimmed custom DoubaoVoice, got %q", sameDoubao.Provider.DoubaoVoice)
	}
	dCfgBlank := dCfg2.Clone()
	dCfgBlank.Provider.DoubaoVoice = "   "
	sameDoubaoBlank, _, _, err := buildPlatformConfigPatch(dCfgBlank, PlatformDoubao, "", "", "", "")
	if err != nil {
		t.Fatalf("buildPlatformConfigPatch same Doubao blank voice: %v", err)
	}
	if sameDoubaoBlank.Provider.DoubaoVoice != DefaultDoubaoVoice {
		t.Fatalf("same-provider Doubao preset with blank voice should reset to %q, got %q", DefaultDoubaoVoice, sameDoubaoBlank.Provider.DoubaoVoice)
	}
}

func TestSanitizeVoiceForProviderTransitionMatrix(t *testing.T) {
	cases := []struct {
		name  string
		prev  ProviderID
		next  ProviderID
		voice string
		want  string
	}{
		// Same-provider transitions always trim and preserve.
		{name: "same gemini trims", prev: ProviderGemini, next: ProviderGemini, voice: "  Aoede  ", want: "Aoede"},
		{name: "same openai trims", prev: ProviderOpenAI, next: ProviderOpenAI, voice: "  shimmer ", want: "shimmer"},
		{name: "same openai empty stays empty", prev: ProviderOpenAI, next: ProviderOpenAI, voice: "   ", want: ""},
		{name: "same qwen trims", prev: ProviderQwen, next: ProviderQwen, voice: " Tina ", want: "Tina"},
		{name: "same doubao trims", prev: ProviderDoubao, next: ProviderDoubao, voice: " zh_male_vv_jupiter_bigtts ", want: "zh_male_vv_jupiter_bigtts"},
		{name: "same custom trims", prev: ProviderCustom, next: ProviderCustom, voice: " my-voice ", want: "my-voice"},

		// To OpenAI: keep OpenAI presets (case-insensitive), reset empty/foreign/custom to DefaultTTSVoice.
		{name: "gemini->openai foreign preset", prev: ProviderGemini, next: ProviderOpenAI, voice: "Aoede", want: DefaultTTSVoice},
		{name: "qwen->openai foreign preset", prev: ProviderQwen, next: ProviderOpenAI, voice: "Tina", want: DefaultTTSVoice},
		{name: "doubao->openai default doubao", prev: ProviderDoubao, next: ProviderOpenAI, voice: DefaultDoubaoVoice, want: DefaultTTSVoice},
		{name: "custom->openai empty", prev: ProviderCustom, next: ProviderOpenAI, voice: "  ", want: DefaultTTSVoice},
		{name: "custom->openai custom id", prev: ProviderCustom, next: ProviderOpenAI, voice: "custom-voice-42", want: DefaultTTSVoice},
		{name: "gemini->openai keeps valid openai preset", prev: ProviderGemini, next: ProviderOpenAI, voice: "  Coral ", want: "Coral"},
		{name: "qwen->openai keeps alloy", prev: ProviderQwen, next: ProviderOpenAI, voice: "alloy", want: "alloy"},

		// Cross-provider matrix: Gemini <-> Qwen <-> Doubao <-> Custom <-> OpenAI.
		{name: "gemini->qwen clears Aoede", prev: ProviderGemini, next: ProviderQwen, voice: "Aoede", want: ""},
		{name: "gemini->qwen clears lowercase puck", prev: ProviderGemini, next: ProviderQwen, voice: "puck", want: ""},
		{name: "gemini->qwen clears alloy", prev: ProviderGemini, next: ProviderQwen, voice: "alloy", want: ""},
		{name: "gemini->qwen keeps custom id", prev: ProviderGemini, next: ProviderQwen, voice: "qwen-custom-voice", want: "qwen-custom-voice"},
		{name: "gemini->doubao clears Aoede", prev: ProviderGemini, next: ProviderDoubao, voice: "Aoede", want: ""},
		{name: "gemini->doubao clears alloy", prev: ProviderGemini, next: ProviderDoubao, voice: "alloy", want: ""},
		{name: "gemini->doubao keeps custom id", prev: ProviderGemini, next: ProviderDoubao, voice: "zh_male_vv_jupiter_bigtts", want: "zh_male_vv_jupiter_bigtts"},
		{name: "gemini->doubao keeps target default", prev: ProviderGemini, next: ProviderDoubao, voice: DefaultDoubaoVoice, want: DefaultDoubaoVoice},
		{name: "gemini->custom clears Aoede", prev: ProviderGemini, next: ProviderCustom, voice: "Aoede", want: ""},

		{name: "qwen->gemini clears Tina", prev: ProviderQwen, next: ProviderGemini, voice: "Tina", want: ""},
		{name: "qwen->gemini clears Chelsie", prev: ProviderQwen, next: ProviderGemini, voice: "chelsie", want: ""},
		{name: "qwen->gemini clears alloy", prev: ProviderQwen, next: ProviderGemini, voice: "alloy", want: ""},
		{name: "qwen->gemini keeps target preset", prev: ProviderQwen, next: ProviderGemini, voice: "Kore", want: "Kore"},
		{name: "qwen->doubao clears Tina", prev: ProviderQwen, next: ProviderDoubao, voice: "Tina", want: ""},
		{name: "qwen->custom clears Cherry", prev: ProviderQwen, next: ProviderCustom, voice: "Cherry", want: ""},

		{name: "openai->gemini clears alloy", prev: ProviderOpenAI, next: ProviderGemini, voice: "alloy", want: ""},
		{name: "openai->gemini clears shimmer", prev: ProviderOpenAI, next: ProviderGemini, voice: "shimmer", want: ""},
		{name: "openai->qwen clears verse", prev: ProviderOpenAI, next: ProviderQwen, voice: "verse", want: ""},
		{name: "openai->doubao clears ballad", prev: ProviderOpenAI, next: ProviderDoubao, voice: "ballad", want: ""},
		{name: "openai->custom clears sage", prev: ProviderOpenAI, next: ProviderCustom, voice: "sage", want: ""},
		{name: "openai->custom clears alloy", prev: ProviderOpenAI, next: ProviderCustom, voice: "ALLOY", want: ""},

		{name: "doubao->gemini clears default doubao", prev: ProviderDoubao, next: ProviderGemini, voice: DefaultDoubaoVoice, want: ""},
		{name: "doubao->qwen clears default doubao", prev: ProviderDoubao, next: ProviderQwen, voice: DefaultDoubaoVoice, want: ""},
		{name: "doubao->custom clears default doubao", prev: ProviderDoubao, next: ProviderCustom, voice: DefaultDoubaoVoice, want: ""},
		{name: "doubao->gemini keeps custom id", prev: ProviderDoubao, next: ProviderGemini, voice: "my-gemini-voice", want: "my-gemini-voice"},

		{name: "custom->gemini clears empty", prev: ProviderCustom, next: ProviderGemini, voice: "", want: ""},
		{name: "custom->gemini clears alloy", prev: ProviderCustom, next: ProviderGemini, voice: DefaultTTSVoice, want: ""},
		{name: "custom->gemini keeps Zephyr", prev: ProviderCustom, next: ProviderGemini, voice: "Zephyr", want: "Zephyr"},
		{name: "custom->qwen keeps Serena", prev: ProviderCustom, next: ProviderQwen, voice: "Serena", want: "Serena"},
		{name: "custom->doubao clears Orus", prev: ProviderCustom, next: ProviderDoubao, voice: "Orus", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := SanitizeVoiceForProviderTransition(tc.prev, tc.next, tc.voice); got != tc.want {
				t.Fatalf("SanitizeVoiceForProviderTransition(%q, %q, %q) = %q, want %q", tc.prev, tc.next, tc.voice, got, tc.want)
			}
		})
	}
}

func TestSpeakingSpeedHotReloadVsCustomReauth(t *testing.T) {
	// Realtime providers: TTSSpeed changes hot-reload without reauthorization or PolicyHash drift.
	for _, prov := range []ProviderID{ProviderGemini, ProviderOpenAI, ProviderQwen, ProviderDoubao} {
		t.Run("realtime_"+string(prov), func(t *testing.T) {
			cfg1 := DefaultConfig()
			cfg1.Provider.Active = prov
			cfg1.Speech.TTSSpeed = 1.0
			p1, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg1, SessionID: "sp1", Epoch: 1, PinnedDisplayID: "d1"})
			if err != nil {
				t.Fatalf("BuildSessionPolicy p1: %v", err)
			}
			cfg2 := cfg1.Clone()
			cfg2.Speech.TTSSpeed = 1.5
			p2, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg2, SessionID: "sp1", Epoch: 1, PinnedDisplayID: "d1"})
			if err != nil {
				t.Fatalf("BuildSessionPolicy p2: %v", err)
			}
			if need, diffs := p1.RequiresReauthorization(p2); need {
				t.Fatalf("provider %s: changing Speech.TTSSpeed must hot-reload without reauth, got diffs=%v", prov, diffs)
			}
			if p1.PolicyHash() != p2.PolicyHash() {
				t.Fatalf("provider %s: changing Speech.TTSSpeed must not drift PolicyHash", prov)
			}
			// Changing Speech.RealtimeVoice on the same Realtime provider MUST still require reauth.
			cfg3 := cfg1.Clone()
			cfg3.Speech.RealtimeVoice = "Aoede"
			if prov == ProviderGemini {
				cfg3.Speech.RealtimeVoice = "Zephyr"
			}
			p3, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg3, SessionID: "sp1", Epoch: 1, PinnedDisplayID: "d1"})
			if err != nil {
				t.Fatalf("BuildSessionPolicy p3: %v", err)
			}
			if need, diffs := p1.RequiresReauthorization(p3); !need || !slices.Contains(diffs, "speech_model") {
				t.Fatalf("provider %s: changing Speech.RealtimeVoice must require reauth (need=%v diffs=%v)", prov, need, diffs)
			}
		})
	}

	// Custom provider: HTTP TTS sends "speed" remotely, so TTSSpeed MUST trigger reauth and update PolicyHash.
	t.Run("custom_provider_reauth", func(t *testing.T) {
		cfg1 := DefaultConfig()
		cfg1.Provider.Active = ProviderCustom
		cfg1.Provider.CustomBaseURL = "https://api.example.com/v1"
		cfg1.Provider.CustomModel = "gpt-4o-mini"
		cfg1.Speech.TTSSpeed = 1.0
		p1, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg1, SessionID: "sp-custom", Epoch: 1, PinnedDisplayID: "d1"})
		if err != nil {
			t.Fatalf("BuildSessionPolicy custom p1: %v", err)
		}
		cfg2 := cfg1.Clone()
		cfg2.Speech.TTSSpeed = 1.5
		p2, err := BuildSessionPolicy(SessionPolicyInput{Config: cfg2, SessionID: "sp-custom", Epoch: 1, PinnedDisplayID: "d1"})
		if err != nil {
			t.Fatalf("BuildSessionPolicy custom p2: %v", err)
		}
		if need, diffs := p1.RequiresReauthorization(p2); !need || !slices.Contains(diffs, "speech_model") {
			t.Fatalf("ProviderCustom: changing Speech.TTSSpeed must require reauth (need=%v diffs=%v)", need, diffs)
		}
		if p1.PolicyHash() == p2.PolicyHash() {
			t.Fatal("ProviderCustom: changing Speech.TTSSpeed must update PolicyHash")
		}
	})
}

func collectPolicyLeafFields(t reflect.Type, prefix string) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := f.Name
		if prefix != "" {
			name = prefix + "." + name
		}
		ft := f.Type
		// Treat time.Time and other stdlib/domain atomic value types as leaves.
		if ft.Kind() == reflect.Struct && ft != reflect.TypeOf(time.Time{}) {
			out = append(out, collectPolicyLeafFields(ft, name)...)
			continue
		}
		out = append(out, name)
	}
	return out
}

func TestSessionPolicyFieldClassificationExhaustive(t *testing.T) {
	reauthRequiredLeafFields := map[string]string{
		"provider":                     "provider switch",
		"region":                       "endpoint region",
		"model":                        "active model",
		"doubaoVoice":                  "Doubao voice (when provider==ProviderDoubao)",
		"endpoint":                     "target endpoint",
		"customProtocol":               "wire protocol (when provider==ProviderCustom)",
		"workspaceID":                  "workspace isolation",
		"secretKey":                    "credential slot binding",
		"decisionStrategy":             "decision routing strategy",
		"decisionBackend":              "decision backend",
		"decisionModel":                "decision model",
		"decisionEndpoint":             "decision endpoint",
		"grounding.Enabled":            "L2 grounding toggle",
		"grounding.Mode":               "L2 grounding mode",
		"grounding.Protocol":           "L2 grounding protocol",
		"grounding.BaseURL":            "L2 grounding endpoint",
		"grounding.Model":              "L2 grounding model",
		"speech.STTEnabled":            "standalone STT toggle",
		"speech.STTProvider":           "standalone STT provider",
		"speech.STTBaseURL":            "standalone STT endpoint",
		"speech.STTModel":              "standalone STT model",
		"speech.SpeculativePrestart":   "STT prestart window",
		"speech.TTSEnabled":            "standalone TTS toggle",
		"speech.TTSProvider":           "standalone TTS provider",
		"speech.TTSBaseURL":            "standalone TTS endpoint",
		"speech.TTSModel":              "standalone TTS model",
		"speech.TTSVoice":              "standalone TTS voice",
		"speech.RealtimeTextOnly":      "Realtime text-only modality",
		"speech.RealtimeVoice":         "Realtime voice preset/ID",
		"speech.ServerVADSilenceMS":    "Realtime server VAD silence threshold",
		"speech.ConfirmShortUtterance": "Realtime short utterance confirmation",
		"localLLM.RuntimeMode":         "local LLM runtime mode",
		"localLLM.Port":                "local LLM loopback port",
		"localLLM.OllamaBaseURL":       "local Ollama endpoint",
		"localLLM.LMStudioBaseURL":     "local LM Studio endpoint",
		"localLLM.LemonadeBaseURL":     "local Lemonade endpoint",
		"localLLM.OMLXBaseURL":         "local oMLX endpoint",
		"localLLM.LemonadeModel":       "local Lemonade model",
		"localLLM.OMLXModel":           "local oMLX model",
		"plannerEnabled":               "L3 planner toggle",
		"plannerProtocol":              "L3 planner protocol (when plannerEnabled)",
		"plannerBaseURL":               "L3 planner endpoint (when plannerEnabled)",
		"plannerModel":                 "L3 planner model (when plannerEnabled)",
		"plannerSendImage":             "L3 planner screenshot sharing (when plannerEnabled)",
		"plannerMaxImages":             "L3 planner max images (when plannerSendImage)",
		"plannerMaxImageBytes":         "L3 planner max image bytes (when plannerSendImage)",
		"shareMode":                    "screen share authorization mode",
		"authorizedDisplayIDs":         "authorized display ID allowlist",
		"includeSecondaryTile":         "secondary tile sharing",
		"micAllowed":                   "microphone permission",
		"handsFreeAllowed":             "hands-free continuous listening permission",
		"enableFastTurnJudge":          "fast turn judge toggle",
		"turnJudgeEndpoint":            "fast turn judge endpoint (when enabled)",
		"turnJudgeModel":               "fast turn judge model (when enabled)",
		"protectTerminals":             "terminal privacy protection",
		"allowLANPlaintextHTTP":        "LAN plaintext HTTP opt-in",
		"extraBlockedKeywords":         "extra blocked privacy keywords",
	}

	hotReloadAllowedLeafFields := map[string]string{
		"speech.TTSSpeed":              "Realtime playback rate hot-reloads via StreamingPlayer.SetPlaybackRate; ProviderCustom still requires reauth",
		"disableThinking":              "reasoning mode preference",
		"reasoningEffort":              "reasoning effort preference",
		"decisionVerifyMode":           "verification mode tuning",
		"decisionSecretKey":            "derived from decisionBackend (checked via decisionBackend)",
		"decisionFallbackKey":          "derived from decisionBackend (checked via decisionBackend)",
		"localLLM.Enabled":             "local LLM enable flag not checked in RequiresReauthorization",
		"localLLM.ActiveModelID":       "local LLM embedded model ID",
		"localLLM.OllamaModel":         "local Ollama model name",
		"localLLM.LMStudioModel":       "local LM Studio model name",
		"localLLM.CustomGGUFPath":      "local GGUF path",
		"localLLM.CustomMMProjPath":    "local MMProj path",
		"localLLM.Accelerator":         "local hardware accelerator",
		"localLLM.ContextSize":         "local context size",
		"localLLM.MirrorEnabled":       "local download mirror toggle",
		"preRollMillis":                "audio pre-roll buffer duration",
		"enableExperimentalEchoFilter": "echo filter toggle",
		"turnStyle":                    "response turn style",
		"idleSleepSeconds":             "idle sleep timer",
		"idleTimeoutMinutes":           "idle timeout timer",
		"maxJPEGBytes":                 "frame compression byte budget",
		"maxSessionDuration":           "session duration cap",
		"softCostWarningUSD":           "soft cost warning threshold",
		"hardCostLimitUSD":             "hard cost limit threshold",
		"responseLanguage":             "UI/tutor response language",
	}

	metadataLeafFields := map[string]string{
		"sessionID":  "immutable session identifier",
		"epoch":      "monotonic epoch counter",
		"createdAt":  "snapshot creation timestamp",
		"policyHash": "derived SHA-256 hash",
	}

	leaves := collectPolicyLeafFields(reflect.TypeOf(SessionPolicy{}), "")
	leafSet := make(map[string]bool, len(leaves))
	for _, f := range leaves {
		leafSet[f] = true
	}

	classified := make(map[string]string, len(leaves))
	register := func(bucket string, m map[string]string) {
		for k := range m {
			if prev, dup := classified[k]; dup {
				t.Fatalf("SessionPolicy leaf field %q appears in multiple maps: %s and %s", k, prev, bucket)
			}
			if !leafSet[k] {
				t.Fatalf("classification map %s references unknown SessionPolicy leaf field %q", bucket, k)
			}
			classified[k] = bucket
		}
	}
	register("reauthRequiredLeafFields", reauthRequiredLeafFields)
	register("hotReloadAllowedLeafFields", hotReloadAllowedLeafFields)
	register("metadataLeafFields", metadataLeafFields)

	for _, f := range leaves {
		if _, ok := classified[f]; !ok {
			t.Fatalf("unclassified SessionPolicy leaf field %q: add it to reauthRequiredLeafFields, hotReloadAllowedLeafFields, or metadataLeafFields", f)
		}
	}

	if _, ok := hotReloadAllowedLeafFields["speech.TTSSpeed"]; !ok {
		t.Fatal("speech.TTSSpeed must be classified in hotReloadAllowedLeafFields (exempt for Realtime, reauth for ProviderCustom)")
	}
	if _, ok := reauthRequiredLeafFields["speech.TTSSpeed"]; ok {
		t.Fatal("speech.TTSSpeed must not be classified in reauthRequiredLeafFields")
	}

	// Behavioral verification: every entry in reauthRequiredLeafFields MUST cause RequiresReauthorization to return true.
	baseCfg := DefaultConfig()
	baseCfg.Provider.Active = ProviderGemini
	baseCfg.Share.DefaultShareMode = domain.ShareExplicitDisplays
	baseCfg.Share.AuthorizedDisplayIDs = []string{"d1"}
	baseCfg.Audio.MicEnabled = true
	baseCfg.Audio.HandsFreeEnabled = true
	baseCfg.Audio.EnableFastTurnJudge = true
	baseCfg.Audio.TurnJudgeEndpoint = "https://judge.example.com/v1"
	baseCfg.Audio.TurnJudgeModel = "judge-v1"
	baseCfg.Planner.Enabled = true
	baseCfg.Planner.SendImage = true
	baseCfg.Planner.Protocol = CustomProtocolOpenAI
	baseCfg.Planner.BaseURL = "https://planner.example.com/v1"
	baseCfg.Planner.Model = "planner-v1"
	base, err := BuildSessionPolicy(SessionPolicyInput{
		Config:     baseCfg,
		SessionID:  "exhaustive-base",
		Epoch:      1,
		MicAllowed: true,
	})
	if err != nil {
		t.Fatalf("BuildSessionPolicy base: %v", err)
	}

	doubaoBase := base
	doubaoBase.provider = ProviderDoubao
	doubaoBase.doubaoVoice = DefaultDoubaoVoice

	customBase := base
	customBase.provider = ProviderCustom
	customBase.customProtocol = CustomProtocolOpenAI

	mutators := map[string]func() (SessionPolicy, SessionPolicy){
		"provider": func() (SessionPolicy, SessionPolicy) { n := base; n.provider = ProviderOpenAI; return base, n },
		"region":   func() (SessionPolicy, SessionPolicy) { n := base; n.region = QwenRegionIntl; return base, n },
		"model":    func() (SessionPolicy, SessionPolicy) { n := base; n.model = "other-model"; return base, n },
		"doubaoVoice": func() (SessionPolicy, SessionPolicy) {
			n := doubaoBase
			n.doubaoVoice = "other-voice"
			return doubaoBase, n
		},
		"endpoint": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.endpoint = "https://other.example.com"
			return base, n
		},
		"customProtocol": func() (SessionPolicy, SessionPolicy) {
			n := customBase
			n.customProtocol = CustomProtocolAnthropic
			return customBase, n
		},
		"workspaceID": func() (SessionPolicy, SessionPolicy) { n := base; n.workspaceID = "ws-other"; return base, n },
		"secretKey":   func() (SessionPolicy, SessionPolicy) { n := base; n.secretKey = SecretKeyOpenAIAPIKey; return base, n },
		"decisionStrategy": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.decisionStrategy = DecisionStrategyLocalOnly
			return base, n
		},
		"decisionBackend": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.decisionBackend = DecisionBackendOpenAI
			return base, n
		},
		"decisionModel": func() (SessionPolicy, SessionPolicy) { n := base; n.decisionModel = "other-dec"; return base, n },
		"decisionEndpoint": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.decisionEndpoint = "https://dec.example.com"
			return base, n
		},
		"grounding.Enabled": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.grounding.Enabled = !n.grounding.Enabled
			return base, n
		},
		"grounding.Mode": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.grounding.Mode = GroundingModeAXThenVLM
			return base, n
		},
		"grounding.Protocol": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.grounding.Protocol = CustomProtocolAnthropic
			return base, n
		},
		"grounding.BaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.grounding.BaseURL = "https://g.example.com"
			return base, n
		},
		"grounding.Model": func() (SessionPolicy, SessionPolicy) { n := base; n.grounding.Model = "g-other"; return base, n },
		"speech.STTEnabled": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.STTEnabled = !n.speech.STTEnabled
			return base, n
		},
		"speech.STTProvider": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.STTProvider = SpeechSTTOpenAICompat
			return base, n
		},
		"speech.STTBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.STTBaseURL = "https://stt.example.com"
			return base, n
		},
		"speech.STTModel":            func() (SessionPolicy, SessionPolicy) { n := base; n.speech.STTModel = "stt-other"; return base, n },
		"speech.SpeculativePrestart": func() (SessionPolicy, SessionPolicy) { n := base; n.speech.SpeculativePrestart += 100; return base, n },
		"speech.TTSEnabled": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.TTSEnabled = !n.speech.TTSEnabled
			return base, n
		},
		"speech.TTSProvider": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.TTSProvider = SpeechTTSOpenAICompat
			return base, n
		},
		"speech.TTSBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.TTSBaseURL = "https://tts.example.com"
			return base, n
		},
		"speech.TTSModel": func() (SessionPolicy, SessionPolicy) { n := base; n.speech.TTSModel = "tts-other"; return base, n },
		"speech.TTSVoice": func() (SessionPolicy, SessionPolicy) { n := base; n.speech.TTSVoice = "shimmer"; return base, n },
		"speech.RealtimeTextOnly": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.RealtimeTextOnly = !n.speech.RealtimeTextOnly
			return base, n
		},
		"speech.RealtimeVoice":      func() (SessionPolicy, SessionPolicy) { n := base; n.speech.RealtimeVoice = "Aoede"; return base, n },
		"speech.ServerVADSilenceMS": func() (SessionPolicy, SessionPolicy) { n := base; n.speech.ServerVADSilenceMS = 800; return base, n },
		"speech.ConfirmShortUtterance": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.speech.ConfirmShortUtterance = !n.speech.ConfirmShortUtterance
			return base, n
		},
		"localLLM.RuntimeMode": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.localLLM.RuntimeMode = LocalRuntimeOllama
			return base, n
		},
		"localLLM.Port": func() (SessionPolicy, SessionPolicy) { n := base; n.localLLM.Port = 18089; return base, n },
		"localLLM.OllamaBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.localLLM.OllamaBaseURL = "http://127.0.0.1:11435/v1"
			return base, n
		},
		"localLLM.LMStudioBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.localLLM.LMStudioBaseURL = "http://127.0.0.1:1235/v1"
			return base, n
		},
		"localLLM.LemonadeBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.localLLM.LemonadeBaseURL = "http://127.0.0.1:13305/api/v1"
			return base, n
		},
		"localLLM.OMLXBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.localLLM.OMLXBaseURL = "http://127.0.0.1:8001/v1"
			return base, n
		},
		"localLLM.LemonadeModel": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.localLLM.LemonadeModel = "lem-other"
			return base, n
		},
		"localLLM.OMLXModel": func() (SessionPolicy, SessionPolicy) { n := base; n.localLLM.OMLXModel = "omlx-other"; return base, n },
		"plannerEnabled":     func() (SessionPolicy, SessionPolicy) { n := base; n.plannerEnabled = false; return base, n },
		"plannerProtocol": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.plannerProtocol = CustomProtocolAnthropic
			return base, n
		},
		"plannerBaseURL": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.plannerBaseURL = "https://planner2.example.com"
			return base, n
		},
		"plannerModel":         func() (SessionPolicy, SessionPolicy) { n := base; n.plannerModel = "planner-other"; return base, n },
		"plannerSendImage":     func() (SessionPolicy, SessionPolicy) { n := base; n.plannerSendImage = false; return base, n },
		"plannerMaxImages":     func() (SessionPolicy, SessionPolicy) { n := base; n.plannerMaxImages += 1; return base, n },
		"plannerMaxImageBytes": func() (SessionPolicy, SessionPolicy) { n := base; n.plannerMaxImageBytes += 1024; return base, n },
		"shareMode":            func() (SessionPolicy, SessionPolicy) { n := base; n.shareMode = domain.ShareDisabled; return base, n },
		"authorizedDisplayIDs": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.authorizedDisplayIDs = []string{"d2"}
			return base, n
		},
		"includeSecondaryTile": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.includeSecondaryTile = !n.includeSecondaryTile
			return base, n
		},
		"micAllowed":          func() (SessionPolicy, SessionPolicy) { n := base; n.micAllowed = false; return base, n },
		"handsFreeAllowed":    func() (SessionPolicy, SessionPolicy) { n := base; n.handsFreeAllowed = false; return base, n },
		"enableFastTurnJudge": func() (SessionPolicy, SessionPolicy) { n := base; n.enableFastTurnJudge = false; return base, n },
		"turnJudgeEndpoint": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.turnJudgeEndpoint = "https://judge2.example.com"
			return base, n
		},
		"turnJudgeModel": func() (SessionPolicy, SessionPolicy) { n := base; n.turnJudgeModel = "judge-v2"; return base, n },
		"protectTerminals": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.protectTerminals = !n.protectTerminals
			return base, n
		},
		"allowLANPlaintextHTTP": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.allowLANPlaintextHTTP = !n.allowLANPlaintextHTTP
			return base, n
		},
		"extraBlockedKeywords": func() (SessionPolicy, SessionPolicy) {
			n := base
			n.extraBlockedKeywords = []string{"secretword"}
			return base, n
		},
	}

	for field := range reauthRequiredLeafFields {
		fn, ok := mutators[field]
		if !ok {
			t.Fatalf("missing behavioral mutator for reauthRequiredLeafFields entry %q", field)
		}
		a, b := fn()
		if need, _ := a.RequiresReauthorization(b); !need {
			t.Fatalf("reauth-required field %q did NOT trigger RequiresReauthorization", field)
		}
	}
}
