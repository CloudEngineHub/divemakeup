package ui

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/config"
)

// CustomModelPreset describes one 1-click preset for the Custom Multimodal Model provider.
type CustomModelPreset struct {
	ID       string
	Label    string
	Protocol config.CustomProtocol
	BaseURL  string
	Model    string
}

// CustomModelPresets returns the built-in quick presets for OpenAI/Anthropic-compatible endpoints (vision-primary, verified 2026 IDs).
func CustomModelPresets(c Copy) []CustomModelPreset {
	return []CustomModelPreset{
		{ID: "deepseek", Label: "DeepSeek V4.1 Flash", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-flash"},
		{ID: "claude", Label: "Claude Sonnet 5.6", Protocol: config.CustomProtocolAnthropic, BaseURL: "https://api.anthropic.com/v1", Model: "claude-sonnet-5-6"},
		{ID: "openai", Label: "GPT-6.3 Astra", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-6.3-astra"},
		{ID: "gemini_free", Label: "Gemini 3.8 Flash", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-3.8-flash"},
		{ID: "bigmodel", Label: "Zhipu GLM-5.4", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://open.bigmodel.cn/api/paas/v4", Model: "glm-5.4"},
		{ID: "siliconflow", Label: "SiliconFlow Free", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.siliconflow.cn/v1", Model: "Qwen/Qwen3-VL-8B-Instruct"},
		{ID: "volc_ark", Label: "Volcengine Ark", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://ark.cn-beijing.volces.com/api/v3", Model: "doubao-seed-2.0-lite"},
		{ID: "ollama", Label: c.PresetOllamaLabel, Protocol: config.CustomProtocolOpenAI, BaseURL: "http://127.0.0.1:11434/v1", Model: config.DefaultOllamaVisionModel},
	}
}

// PlannerPresets returns built-in 2026 presets for the independent L3 General Planner LLM.
func PlannerPresets(c Copy) []CustomModelPreset {
	return []CustomModelPreset{
		{ID: "deepseek", Label: "DeepSeek V4.1 Flash", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-flash"},
		{ID: "deepseek_pro", Label: c.PresetDeepSeekProLabel, Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-v4-pro"},
		{ID: "claude", Label: "Claude Sonnet 5.6", Protocol: config.CustomProtocolAnthropic, BaseURL: "https://api.anthropic.com/v1", Model: "claude-sonnet-5-6"},
		{ID: "openai", Label: "GPT-6.3 Astra", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-6.3-astra"},
		{ID: "gemini_free", Label: "Gemini 3.8 Flash", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-3.8-flash"},
		{ID: "qwen4", Label: "Bailian Qwen4-Max", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Model: "qwen4-max"},
		{ID: "bigmodel", Label: "Zhipu GLM-5.4", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://open.bigmodel.cn/api/paas/v4", Model: "glm-5.4"},
		{ID: "ollama", Label: c.PresetOllamaLabel, Protocol: config.CustomProtocolOpenAI, BaseURL: "http://127.0.0.1:11434/v1", Model: config.DefaultOllamaPlannerModel},
	}
}

// DecisionStructuredPresets returns quick 2026 presets for fast L1/L2 OpenAI-compatible structured deciders.
func DecisionStructuredPresets(c Copy) []CustomModelPreset {
	return []CustomModelPreset{
		{ID: "deepseek", Label: "DeepSeek Flash", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.deepseek.com/v1", Model: "deepseek-flash"},
		{ID: "gemini_lite", Label: "Gemini 3.5 Flash-Lite", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://generativelanguage.googleapis.com/v1beta/openai", Model: "gemini-3.5-flash-lite"},
		{ID: "qwen38_flash", Label: "Qwen3.8 Flash", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Model: "qwen3.8-flash"},
		{ID: "groq", Label: "Groq Llama 3.3", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.groq.com/openai/v1", Model: "llama-3.3-70b-versatile"},
		{ID: "siliconflow", Label: "SiliconFlow", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://api.siliconflow.cn/v1", Model: "Qwen/Qwen3-VL-8B-Instruct"},
		{ID: "openrouter", Label: "OpenRouter Free", Protocol: config.CustomProtocolOpenAI, BaseURL: "https://openrouter.ai/api/v1", Model: "openrouter/free"},
		{ID: "ollama", Label: c.PresetOllamaLabel, Protocol: config.CustomProtocolOpenAI, BaseURL: "http://127.0.0.1:11434/v1", Model: config.DefaultOllamaVisionModel},
	}
}

// SelectPrimaryLocalEngine switches the Primary model view to the unified Local Engine mode
// (preserving any cloud Custom draft in memory so switching back never loses cloud settings; Codex P1-3).
func (st *SettingsState) SelectPrimaryLocalEngine(mode config.LocalRuntimeMode) {
	if st == nil {
		return
	}
	if mode == "" && st.LocalLLM != nil {
		mode = st.LocalLLM.EffectiveMode()
	}
	if mode == "" {
		mode = config.LocalRuntimeEmbedded
	}
	// Snapshot cloud Custom draft before overwriting CustomBaseURL/Model with local loopback.
	curURL := strings.TrimSpace(signalStr(st.CustomBaseURL))
	if st.PrimaryLocalMode == nil || !st.PrimaryLocalMode.Get() {
		if curURL != "" && !config.IsLoopbackEndpoint(curURL) {
			st.cloudCustomProtocol = defaultIfEmpty(strings.TrimSpace(signalStr(st.CustomProtocol)), string(config.CustomProtocolOpenAI))
			st.cloudCustomURL = curURL
			st.cloudCustomModel = defaultIfEmpty(strings.TrimSpace(signalStr(st.CustomModel)), config.DefaultCustomModel)
		}
	}
	if st.LocalLLM != nil {
		st.LocalLLM.RuntimeMode.Set(string(mode))
		if mode == config.LocalRuntimeEmbedded {
			st.LocalLLM.Enabled.Set(true)
		}
	}
	baseURL, model, _ := st.LocalLLM.ResolvedEndpointAndModel(mode)
	if model == "" {
		model = config.DefaultOllamaVisionModel
	}
	st.Provider.Set(string(config.ProviderCustom))
	st.sanitizeVoiceForProviderTransition(config.ProviderCustom)
	if st.PrimaryLocalMode != nil {
		st.PrimaryLocalMode.Set(true)
	}
	if st.CustomProtocol != nil {
		st.CustomProtocol.Set(string(config.CustomProtocolOpenAI))
	}
	if st.CustomBaseURL != nil {
		st.CustomBaseURL.Set(baseURL)
	}
	if st.CustomModel != nil {
		st.CustomModel.Set(model)
	}
	st.setConnResult("", false)
	st.refreshAllKeyStatuses()
}

// SelectPrimaryCustomCloud switches the Primary model view to Custom Cloud API mode, restoring the
// user's last non-local cloud Custom draft whenever currently pointing at a managed local endpoint
// (including across intermediate hops like Custom -> Local Engine -> Qwen -> Custom; Codex P1-4 / Pi P2-1).
func (st *SettingsState) SelectPrimaryCustomCloud() {
	if st == nil {
		return
	}
	wasLocal := st.PrimaryLocalMode != nil && st.PrimaryLocalMode.Get()
	_, curIsManagedLocal := st.currentLocalLLMConfig().MatchManagedLocalMode(signalStr(st.CustomBaseURL))
	st.Provider.Set(string(config.ProviderCustom))
	st.sanitizeVoiceForProviderTransition(config.ProviderCustom)
	if st.PrimaryLocalMode != nil {
		st.PrimaryLocalMode.Set(false)
	}
	if wasLocal || curIsManagedLocal {
		proto := defaultIfEmpty(st.cloudCustomProtocol, string(config.CustomProtocolOpenAI))
		url := defaultIfEmpty(st.cloudCustomURL, config.DefaultCustomBaseURL)
		mod := defaultIfEmpty(st.cloudCustomModel, config.DefaultCustomModel)
		if st.CustomProtocol != nil {
			st.CustomProtocol.Set(proto)
		}
		if st.CustomBaseURL != nil {
			st.CustomBaseURL.Set(url)
		}
		if st.CustomModel != nil {
			st.CustomModel.Set(mod)
		}
	}
	st.setConnResult("", false)
	st.refreshAllKeyStatuses()
}

// SyncPrimaryModelIfMatchingLocalMode keeps Primary CustomModel synchronized when the user picks
// a different model for the local backend that Primary is already using (Codex P2-5).
func (st *SettingsState) SyncPrimaryModelIfMatchingLocalMode(mode config.LocalRuntimeMode, model string) {
	if st == nil || strings.TrimSpace(model) == "" {
		return
	}
	if config.ProviderID(signalStr(st.Provider)) != config.ProviderCustom {
		return
	}
	if matched, ok := st.currentLocalLLMConfig().MatchManagedLocalMode(signalStr(st.CustomBaseURL)); ok && matched == mode {
		if st.CustomModel != nil {
			st.CustomModel.Set(strings.TrimSpace(model))
		}
	}
}

// ApplyLocalEngineToRole points an optional role ("decision", "planner", "grounding") at the
// requested local runtime mode WITHOUT mutating shared LocalLLM.RuntimeMode (Pi P1-2), so Primary's
// local runtime state can never drift out of sync with CustomBaseURL.
func (st *SettingsState) ApplyLocalEngineToRole(role string, mode config.LocalRuntimeMode) {
	if st == nil {
		return
	}
	if mode == "" && st.LocalLLM != nil {
		mode = st.LocalLLM.EffectiveMode()
	}
	if mode == "" {
		mode = config.LocalRuntimeEmbedded
	}
	baseURL, model, _ := st.LocalLLM.ResolvedEndpointAndModel(mode)
	if model == "" {
		model = config.DefaultOllamaVisionModel
	}
	switch role {
	case "decision":
		st.DecisionBackend.Set(string(config.DecisionBackendStructured))
		st.DecisionStructuredURL.Set(baseURL)
		st.DecisionStructuredModel.Set(model)
		st.setDecisionConnResult("", false)
	case "planner":
		st.PlannerProtocol.Set(string(config.CustomProtocolOpenAI))
		st.PlannerBaseURL.Set(baseURL)
		st.PlannerModel.Set(model)
		st.setPlannerConnResult("", false)
	case "grounding":
		if st.V030 != nil {
			st.V030.GroundingBaseURL.Set(baseURL)
			st.V030.GroundingModel.Set(model)
		}
	}
	st.refreshAllKeyStatuses()
}

// ActiveSecretKey returns the allowlisted OS SecretKey for the currently selected provider.
func (st *SettingsState) ActiveSecretKey() config.SecretKey {
	switch config.ProviderID(st.Provider.Get()) {
	case config.ProviderQwen:
		return config.SecretKeyQwenAPIKey
	case config.ProviderGemini:
		return config.SecretKeyGeminiAPIKey
	case config.ProviderOpenAI:
		return config.SecretKeyOpenAIAPIKey
	case config.ProviderDoubao:
		return config.SecretKeyDoubaoAPIKey
	case config.ProviderCustom:
		return config.SecretKeyCustomAPIKey
	default:
		return ""
	}
}

// ActiveDecisionSecretKey returns the OS Keychain slot for the selected L1 Decision backend.
func (st *SettingsState) ActiveDecisionSecretKey() config.SecretKey {
	if st.DecisionBackend == nil {
		return ""
	}
	switch config.DecisionBackend(st.DecisionBackend.Get()) {
	case config.DecisionBackendGemini:
		return config.SecretKeyDecisionGeminiAPIKey
	case config.DecisionBackendClef:
		return config.SecretKeyDecisionClefAPIKey
	case config.DecisionBackendStructured:
		return config.SecretKeyDecisionCustomAPIKey
	case config.DecisionBackendOpenAI:
		return config.SecretKeyDecisionOpenAIAPIKey
	case config.DecisionBackendJev:
		return config.SecretKeyDecisionJevAPIKey
	default:
		return ""
	}
}

// ApplyCustomPreset fills CustomProtocol, CustomBaseURL, and CustomModel from a quick preset.
// Clears only unsaved drafts when switching hosts; persisted credentials are reconciled on Save Changes.
func (st *SettingsState) ApplyCustomPreset(p CustomModelPreset) {
	if st.CustomBaseURL != nil && normalizedOriginFromURL(st.CustomBaseURL.Get()) != normalizedOriginFromURL(p.BaseURL) {
		st.clearDraftForSlot(config.SecretKeyCustomAPIKey)
	}
	if st.CustomProtocol != nil {
		st.CustomProtocol.Set(string(p.Protocol))
	}
	if st.CustomBaseURL != nil {
		st.CustomBaseURL.Set(p.BaseURL)
	}
	if st.CustomModel != nil {
		st.CustomModel.Set(p.Model)
	}
	st.setConnResult("", false)
	st.refreshAllKeyStatuses()
}

// ApplyDecisionStructuredPreset fills DecisionStructuredURL and DecisionStructuredModel from a quick preset.
func (st *SettingsState) ApplyDecisionStructuredPreset(p CustomModelPreset) {
	if st.DecisionStructuredURL != nil && normalizedOriginFromURL(st.DecisionStructuredURL.Get()) != normalizedOriginFromURL(p.BaseURL) {
		st.clearDraftForSlot(config.SecretKeyDecisionCustomAPIKey)
	}
	if st.DecisionStructuredURL != nil {
		st.DecisionStructuredURL.Set(p.BaseURL)
	}
	if st.DecisionStructuredModel != nil {
		st.DecisionStructuredModel.Set(p.Model)
	}
	st.setDecisionConnResult("", false)
	st.refreshAllKeyStatuses()
}

// ApplyPlannerPreset fills PlannerProtocol, PlannerBaseURL, and PlannerModel from a quick preset.
func (st *SettingsState) ApplyPlannerPreset(p CustomModelPreset) {
	if st.PlannerBaseURL != nil && normalizedOriginFromURL(st.PlannerBaseURL.Get()) != normalizedOriginFromURL(p.BaseURL) {
		st.clearDraftForSlot(config.SecretKeyPlannerAPIKey)
	}
	if st.PlannerProtocol != nil {
		st.PlannerProtocol.Set(string(p.Protocol))
	}
	if st.PlannerBaseURL != nil {
		st.PlannerBaseURL.Set(p.BaseURL)
	}
	if st.PlannerModel != nil {
		st.PlannerModel.Set(p.Model)
	}
	st.setPlannerConnResult("", false)
	st.refreshAllKeyStatuses()
}

func activeAIPlatformDisplay(state *SettingsState, lang Language, c Copy) (title string, connected bool) {
	if state == nil {
		return c.ProviderMockName, false
	}
	if state.PrimaryLocalMode != nil && state.PrimaryLocalMode.Get() {
		model := strings.TrimSpace(state.CustomModel.Get())
		if model == "" {
			model = config.DefaultOllamaVisionModel
		}
		return v090Label(lang, "cc_local_engine") + " · " + model, true
	}
	prov := strings.ToLower(strings.TrimSpace(state.Provider.Get()))
	configured := state.KeyConfigured != nil && state.KeyConfigured.Get()
	joinPlatformModel := func(name, model string) string {
		model = strings.TrimSpace(model)
		if model == "" {
			return name
		}
		return name + " · " + model
	}
	switch prov {
	case string(config.ProviderQwen):
		return joinPlatformModel(c.ProviderQwenName, state.QwenModel.Get()), configured
	case string(config.ProviderGemini):
		return joinPlatformModel(c.ProviderGeminiName, state.GeminiModel.Get()), configured
	case string(config.ProviderOpenAI):
		return joinPlatformModel(c.ProviderOpenAIName, state.OpenAIModel.Get()), configured
	case string(config.ProviderDoubao):
		return joinPlatformModel(v070PlatformLabel(config.PlatformDoubao, lang), state.DoubaoModel.Get()), configured
	case string(config.ProviderCustom):
		model := strings.TrimSpace(state.CustomModel.Get())
		base := strings.TrimSpace(state.CustomBaseURL.Get())
		if base != "" {
			return joinPlatformModel(c.ProviderCustomName, model), configured || config.IsKeylessLocalEndpoint(base, state.allowLANPlaintextHTTP())
		}
		return joinPlatformModel(c.ProviderCustomName, model), configured
	default:
		return c.ProviderMockName, false
	}
}

// renderAIVoiceConsolidatedTab renders the clean Terminal Wayfinding "AI & Voice" tab:
// 1 prominent active AI platform card + 1 simple voice toggle + 1 collapsible advanced disclosure
// holding the full multi-role model routing, local engine, CLI bridge, key vault, and voice setup.
func renderAIVoiceConsolidatedTab(ctx *ui.Context, state *SettingsState, lang Language, c Copy, openURL func(string)) {
	advOpen := state.AdvancedAIExpanded != nil && state.AdvancedAIExpanded.Get()
	if state.ModelsSub != nil && state.ModelsSub.Get() != ModelsSubRealtime {
		advOpen = true
	}

	// When expanded (user clicked "Change" or "Expand advanced settings"), give the full multi-role
	// model configuration the entire top-of-fold viewport with a slim 1-row Wayfinding collapse strip.
	if advOpen {
		ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
			hideLbl := v090Label(lang, "cc_adv_ai_hide")
			advTitle := v090Label(lang, "cc_adv_ai_title")
			ui.Row().Style(
				s.Width(s.Fill),
				s.Padding(s.Pad(2, 6)),
				s.Gap(8),
				s.Align(s.Center),
			).Children(func() {
				ui.Text(advTitle).Style(
					s.FontSize(12),
					s.FontWeight(s.Medium),
					s.TextColor(tokInkMuted),
					s.Grow(1),
					s.MinWidth(0),
					s.SingleLine(true),
					s.Ellipsis("…"),
				)
				ui.Row().Style(
					styleTextLinkBtn,
					s.Padding(s.Pad(2, 8)),
					s.NoShrink(true),
				).Label(hideLbl).OnClick(func() {
					if state.ModelsSub != nil {
						state.ModelsSub.Set(ModelsSubRealtime)
					}
					if state.AdvancedAIExpanded != nil {
						state.AdvancedAIExpanded.Set(false)
					}
				}).Children(func() {
					ui.Text(hideLbl).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(tokInkPrimary), s.NoWrap(true))
				})
			})
			renderModelsTab(ctx, state, c, openURL)
			renderGlacierDivider()
			renderVoiceTab(state, c)
		})
		return
	}

	ui.Column().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
		ui.Text(v090Label(lang, "cc_tab_ai_voice")).Style(stylePageTitle)

		platformTitle, connected := activeAIPlatformDisplay(state, lang, c)
		statusText := v090Label(lang, "cc_active_unconfigured")
		statusT := toneWarn
		if connected {
			statusText = v090Label(lang, "cc_active_connected")
			statusT = toneOK
		}

		// 1. Prominent Active AI Platform Card
		ui.Column().Style(styleCard, s.Padding(s.Pad(16, 18)), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
				renderFluentTile(icoNavModels)
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(v090Label(lang, "cc_active_using")).Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(tokInkMuted))
						renderStatusPill(func() string { return statusText }, func() statusTone { return statusT })
					})
					ui.Text(platformTitle).Style(
						s.FontSize(16),
						s.FontWeight(s.Semibold),
						s.TextColor(tokInkPrimary),
						s.SingleLine(true),
						s.Ellipsis("…"),
					)
				})
				changeLbl := v090Label(lang, "cc_active_change")
				ui.Row().Style(stylePrimaryPillBtn, s.Padding(s.Pad(7, 16)), s.NoShrink(true)).Label(changeLbl).OnClick(func() {
					if state.ModelsSub != nil {
						state.ModelsSub.Set(ModelsSubRealtime)
					}
					if state.AdvancedAIExpanded != nil {
						state.AdvancedAIExpanded.Set(true)
					}
				}).Children(func() {
					ui.Text(changeLbl).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(tokOnPrimary), s.NoWrap(true))
				})
			})
		})

		// 2. Simple Voice Input & Playback Card
		ui.Column().Style(styleCard, s.Padding(s.Pad(14, 18)), s.Gap(10)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
				renderFluentTile(icoNavVoice)
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(v090Label(lang, "cc_voice_simple_title")).Style(styleBodyLabel)
					ui.Text(v090Label(lang, "cc_voice_simple_sub")).Style(styleMutedCaption)
				})
				if state.MicEnabled != nil {
					ui.Switch(state.MicEnabled, "").Label(v090Label(lang, "cc_voice_simple_title"))
				}
			})
			if state.VoiceAckCue != nil {
				renderGlacierDivider()
				ackTitle := v092Label(lang, "voice_ack_cue_title")
				ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(ackTitle).Style(styleBodyLabel)
						ui.Text(v092Label(lang, "voice_ack_cue_desc")).Style(styleMutedCaption)
					})
					ui.Switch(state.VoiceAckCue, "").Label(ackTitle)
				})
			}
		})

		// 3. Collapsible Advanced AI & Voice Settings Disclosure
		advTitle := v090Label(lang, "cc_adv_ai_title")
		toggleLbl := v090Label(lang, "cc_adv_ai_show")
		ui.Column().Style(styleCard, s.Padding(s.Pad(14, 18)), s.Gap(14)).Children(func() {
			ui.Row().Style(
				s.Width(s.Fill),
				s.Gap(10),
				s.Align(s.Center),
				s.Cursor(s.CursorPointer),
			).Label(advTitle).OnClick(func() {
				if state.AdvancedAIExpanded != nil {
					state.AdvancedAIExpanded.Set(true)
				}
			}).Children(func() {
				ui.Text(advTitle).Style(
					s.FontSize(14),
					s.FontWeight(s.Semibold),
					s.TextColor(tokInkPrimary),
					s.Grow(1),
					s.MinWidth(0),
				)
				ui.Row().Style(
					s.Padding(s.Pad(4, 10)),
					s.Radius(999),
					s.Background(tokSurfaceSubtle),
					s.BorderWidth(1),
					s.BorderColor(tokBorder),
					s.NoShrink(true),
				).Children(func() {
					ui.Text(toggleLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkSecondary), s.NoWrap(true))
				})
			})
		})
	})
}

func renderModelsTab(ctx *ui.Context, state *SettingsState, c Copy, openURL func(string)) {
	renderModelsTabV042(ctx, state, c, openURL)
}
