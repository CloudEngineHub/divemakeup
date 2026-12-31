package ui

import (
	"errors"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/control"
)

// OnboardingHelpMode is the user's answer to "How should it help you?" on the Welcome step.
type OnboardingHelpMode string

const (
	// HelpModeGuide only points and explains; it maps to read-only execution.
	HelpModeGuide OnboardingHelpMode = "guide"
	// HelpModeOperate lets the AI click and type through the controlled execution plane.
	HelpModeOperate OnboardingHelpMode = "operate"
)

// errAINotConnected reports that a real question was asked while only the offline practice
// provider is configured, so nothing could answer it.
var errAINotConnected = errors.New("no AI provider connected")

// helpModeFromConfig preselects the Welcome choice so re-running onboarding shows the mode
// already in use. Direct fresh installs start in AI Auto and preselect HelpModeOperate.
func helpModeFromConfig(execCfg config.ExecutionConfig) OnboardingHelpMode {
	if execCfg.EffectiveStartupMode() == config.ExecutionModeReadOnly {
		return HelpModeGuide
	}
	return HelpModeOperate
}

// resolveHelpModePolicy maps the Welcome choice onto an execution policy. changed is false when
// the saved mode already matches, so an existing approval mode or tier is never overwritten.
// Choosing HelpModeOperate never enters Full Auto.
func resolveHelpModePolicy(choice OnboardingHelpMode, execCfg config.ExecutionConfig) (mode config.ExecutionStartupMode, tier config.ApprovalPolicyTier, changed bool) {
	if choice != HelpModeOperate {
		choice = HelpModeGuide
	}
	if choice == helpModeFromConfig(execCfg) {
		return execCfg.EffectiveStartupMode(), execCfg.EffectiveApprovalTier(), false
	}
	if choice == HelpModeGuide {
		return config.ExecutionModeReadOnly, execCfg.EffectiveApprovalTier(), true
	}
	mode, tier = resolveRestoreExecPolicy(execCfg)
	return mode, tier, true
}

// syncHelpModeFromConfig refreshes the Welcome choice. Call it on the onboarding UI thread.
func (st *OnboardingUIState) syncHelpModeFromConfig(execCfg config.ExecutionConfig) {
	if st == nil || st.HelpMode == nil || st.FullAutoSaved == nil {
		return
	}
	st.HelpMode.Set(helpModeFromConfig(execCfg))
	st.FullAutoSaved.Set(execCfg.EffectiveStartupMode() == config.ExecutionModeAuto &&
		execCfg.EffectiveApprovalTier() == config.ApprovalPolicyFullAuto)
}

func (st *OnboardingUIState) wantsOperate() bool {
	return !buildflags.DisableControlledExecution && st.HelpMode != nil && st.HelpMode.Get() == HelpModeOperate
}

func renderHelpModeChoice(state *OnboardingUIState, lang Language) {
	selected := state.HelpMode.Get()
	operateBody := firstRunLabel(lang, "help_operate_body")
	card := func(mode OnboardingHelpMode, title, body string) {
		active := selected == mode
		if state.FullAutoSaved.Get() && mode == HelpModeOperate && selected == HelpModeOperate {
			body = firstRunLabel(lang, "floor_full_body")
		}
		bg, border := tokSurface, tokBorder
		if active {
			bg, border = tokAccentSoft, tokAccent
		}
		ui.Column().Style(
			s.Grow(1), s.Basis(0), s.MinWidth(0),
			s.Padding(s.Pad(11, 14)), s.Gap(5), s.Radius(12),
			s.Background(bg), s.BorderWidth(1.5), s.BorderColor(border),
			s.Cursor(s.CursorPointer), motionState,
		).Label(title).AccessSelected(active).OnClick(func() {
			state.HelpMode.Set(mode)
		}).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(title).Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(tokInkPrimary), s.Grow(1), s.MinWidth(0))
				if active {
					ui.Icon(iconCheck).Style(s.Width(16), s.Height(16), s.TextColor(tokAccentInk), s.NoShrink(true))
				}
			})
			ui.Text(body).Style(s.FontSize(MinBodyFontSize), s.TextColor(tokInkSecondary))
		})
	}
	ui.Column().Style(s.Width(s.Fill), s.MaxWidth(560), s.Gap(8), s.Align(s.Center)).Children(func() {
		ui.Text(firstRunLabel(lang, "help_heading")).Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(tokInkPrimary))
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Stretch)).Children(func() {
			card(HelpModeOperate, firstRunLabel(lang, "help_operate_title"), operateBody)
			card(HelpModeGuide, firstRunLabel(lang, "help_guide_title"), firstRunLabel(lang, "help_guide_body"))
		})
		ui.Text(firstRunLabel(lang, "help_change_later")).Style(s.FontSize(MinBodyFontSize), s.TextColor(tokInkMuted), s.TextAlign(s.Center))
	})
}

// renderOnboardingExecPermRows lists the two extra macOS permissions that only HelpModeOperate
// needs. The launcher reports one missing permission at a time, so a permission it has not
// reported on is shown as unconfirmed rather than as granted.
func renderOnboardingExecPermRows(state *OnboardingUIState, lang Language) {
	v76 := v076For(lang)
	openBtn := v070For(lang).QSAccessOpenBtn
	active := state.ExecActive.Get()
	needed := normalizeExactExecPermTarget(state.ExecPermNeeded.Get())
	row := func(label, target string) {
		text, tone := firstRunLabel(lang, "perm_exec_unconfirmed"), toneNeutral
		switch {
		case active:
			text, tone = copyFor(lang).PermGranted, toneOK
		case needed == target || needed == "both":
			text, tone = v070For(lang).QSAccessNotEnabled, toneWarn
		}
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			renderFluentTileCompact(icoNavPrivacy)
			ui.Column().Style(s.Gap(2), s.Align(s.Start), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(label).Style(styleBodyLabel)
				renderStatusPill(func() string { return text }, func() statusTone { return tone })
			})
			ui.Row().Style(styleGhostPillBtn, s.Padding(s.Pad(5, 12))).Label(openBtn + " " + label).OnClick(func() {
				if state.OnOpenExecPermSettings != nil {
					state.OnOpenExecPermSettings(target)
				}
			}).Children(func() {
				ui.Text(openBtn).Style(s.FontSize(MinBodyFontSize), s.FontWeight(s.Medium), s.TextColor(tokAccentInk), s.NoWrap(true))
			})
		})
	}
	row(v76.AccessAccessibilityLabel, "accessibility")
	renderGlacierDivider()
	row(v76.AccessInputMonLabel, "input_monitoring")
	renderGlacierDivider()
}

// safetyFloorCopy describes what the AI can do right now, in the colours of the matching mode
// badge, so the Safety page can never contradict the selected mode.
func safetyFloorCopy(lang Language, execOn bool, tier string) (title, body string, visual execModeBadgeVisualSpec) {
	key := "readonly"
	if execOn {
		switch config.ApprovalPolicyTier(strings.ToLower(strings.TrimSpace(tier))) {
		case config.ApprovalPolicyFullAuto:
			key = "full"
		case config.ApprovalPolicyStandard, config.ApprovalPolicyStrict:
			key = "approval"
		default:
			key = "auto"
		}
	}
	return firstRunLabel(lang, "floor_"+key+"_title"), firstRunLabel(lang, "floor_"+key+"_body"), execModeBadgeVisual(lang, execOn, tier)
}

// missingAccessLabels names every permission the current setup still lacks. Accessibility and
// Input Monitoring only appear once the launcher reports that operating the computer needs them.
func (st *QuickSettingsState) missingAccessLabels(lang Language) []string {
	v, v76 := v070For(lang), v076For(lang)
	var missing []string
	if st.ScreenPermissionOK == nil || !st.ScreenPermissionOK.Get() {
		missing = append(missing, v.QSAccessScreenLabel)
	}
	voiceOff := st.VoiceEnabled != nil && !st.VoiceEnabled.Get()
	if !voiceOff && (st.MicPermissionOK == nil || !st.MicPermissionOK.Get()) {
		missing = append(missing, v.QSAccessMicLabel)
	}
	if buildflags.DisableControlledExecution || st.ExecPermNeeded == nil {
		return missing
	}
	target := normalizeExecPermTarget(st.ExecPermNeeded.Get())
	if target == "accessibility" || target == "both" {
		missing = append(missing, v76.AccessAccessibilityLabel)
	}
	if target == "input_monitoring" || target == "both" {
		missing = append(missing, v76.AccessInputMonLabel)
	}
	return missing
}

func renderAINotConnectedCard(state *QuickInputState, rad RadiusSpec) {
	lang := state.Lang.Get()
	button := func(label string, primary bool, onClick func()) {
		style, fg := styleGhostPillBtn, tokInkPrimary
		if primary {
			style, fg = stylePrimaryPillBtn, tokOnPrimary
		}
		ui.Row().Style(style, s.Padding(s.Pad(5, 12)), s.Radius(rad.Button), s.NoShrink(true)).Label(label).OnClick(func() {
			state.AINotConnected.Set(false)
			if onClick != nil {
				onClick()
			}
		}).Children(func() {
			ui.Text(label).Style(s.FontSize(CaptionFontSize), s.FontWeight(s.Semibold), s.TextColor(fg), s.NoWrap(true))
		})
	}
	ui.Column().Style(
		quickInputDrawerShell,
		s.Radius(rad.Card),
		s.Padding(s.Pad(10, 12)),
		s.Gap(6),
	).Material(glacierGlassMaterial(false)).Children(func() {
		ui.Text(firstRunLabel(lang, "no_ai_title")).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(tokInkPrimary))
		ui.Text(firstRunLabel(lang, "no_ai_body")).Style(s.FontSize(CaptionFontSize), s.TextColor(tokInkSecondary))
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			button(firstRunLabel(lang, "no_ai_connect"), true, state.OnConnectAI)
			button(firstRunLabel(lang, "no_ai_practice"), false, state.OnOpenPractice)
		})
	})
}

// hasActiveDirectCLIBridge reports whether a Direct-build CLI subscription bridge is configured
// and authorized (Tier-2 bridges require explicit CLIBridgeTier2OptIn).
func hasActiveDirectCLIBridge(cfg config.Config) bool {
	if buildflags.IsStoreBuild() {
		return false
	}
	kind := cfg.Planner.CLIBridge
	if kind == "" || kind == config.CLIBridgeNone {
		return false
	}
	if kind.IsTier2() && !cfg.Planner.CLIBridgeTier2OptIn {
		return false
	}
	return true
}

// aiNotConnected reports whether a question typed or spoken now would only reach the offline
// practice provider. Questions asked while the practice window is open are practice.
func (a *DesktopApp) aiNotConnected() bool {
	if a == nil || a.Core == nil || a.sandboxVisible.Load() {
		return false
	}
	cfg := a.Core.Config()
	if hasActiveDirectCLIBridge(cfg) {
		return false
	}
	if pol, active := a.Core.ActivePolicy(); active && a.Core.ActiveSandboxID() == "" {
		if pol.Provider() != config.ProviderMock {
			return false
		}
		if a.isExecModeActive() {
			return !cfg.Planner.Enabled
		}
		return true
	}
	if cfg.Provider.Active != config.ProviderMock {
		return false
	}
	if a.isExecModeActive() {
		return !cfg.Planner.Enabled
	}
	return true
}

// showAINotConnected opens the prompt sheet with the "no AI connected" card.
func (a *DesktopApp) showAINotConnected() {
	if a == nil || a.QuickInput == nil || a.Dispatcher == nil {
		return
	}
	if fn, ok := a.onShowAINotConnectedFunc.Load().(func()); ok && fn != nil {
		fn()
		return
	}
	a.Dispatcher.Post(WindowRoleQuickInput, func() {
		a.QuickInput.AINotConnected.Set(true)
	})
}

// applyOnboardingHelpMode persists the Welcome choice and starts or stops controlled execution.
func (a *DesktopApp) applyOnboardingHelpMode(choice OnboardingHelpMode) {
	if a == nil || a.Core == nil || buildflags.DisableControlledExecution {
		return
	}
	if mode, tier, changed := resolveHelpModePolicy(choice, a.Core.Config().Execution); changed {
		a.applyExecutionPolicy(mode, tier)
	}
}

// retryOnboardingExecution re-checks the operate permissions after the user returns from
// System Settings. It does nothing unless the launcher previously reported one missing.
func (a *DesktopApp) retryOnboardingExecution() {
	if a == nil || a.Core == nil || a.isExecModeActive() || a.currentExecPermNeeded() == "" {
		return
	}
	if a.Onboarding != nil && a.Onboarding.HelpMode != nil && a.Onboarding.HelpMode.Peek() != HelpModeOperate {
		return
	}
	execCfg := a.Core.Config().Execution
	if helpModeFromConfig(execCfg) != HelpModeOperate {
		return
	}
	a.applyExecutionPolicy(execCfg.EffectiveStartupMode(), execCfg.EffectiveApprovalTier())
}

// waveB2Labels holds temporary 8-locale copy for Wave B.2 Onboarding v2, zero-key auto-discovery,
// OpenRouter OAuth PKCE, capability-scoped permissions, and strict microphone diagnosis so the
// main session can consolidate them cleanly into i18n*.go without breaking parallel edits.
var waveB2Labels = map[string]locale8{
	"zero_key_banner_title": {
		zh: "已检测到本机 AI · 零密钥一键启用",
		tw: "已偵測到本機 AI · 零金鑰一鍵啟用",
		en: "Detected local AI · Enable with zero API key",
		ja: "ローカル AI を検出 · API キー不要で有効化",
		de: "Lokale KI erkannt · Ohne API-Schlüssel aktivieren",
		ko: "로컬 AI 감지됨 · API 키 없이 활성화",
		es: "IA local detectada · Activar sin clave API",
		fr: "IA locale détectée · Activer sans clé API",
	},
	"zero_key_enable_btn": {
		zh: "一键启用并继续",
		tw: "一鍵啟用並繼續",
		en: "Enable & Continue",
		ja: "有効にして続行",
		de: "Aktivieren & weiter",
		ko: "활성화하고 계속",
		es: "Activar y continuar",
		fr: "Activer et continuer",
	},
	"zero_key_cli_tier2_hint": {
		zh: "需在 CLI 页手动确认 Tier 2 权限后启用",
		tw: "需在 CLI 頁手動確認 Tier 2 權限後啟用",
		en: "Confirm Tier 2 opt-in in CLI setup to enable",
		ja: "CLI 設定で Tier 2 を確認してから有効化してください",
		de: "Tier-2-Freigabe im CLI-Setup bestätigen",
		ko: "CLI 설정에서 Tier 2 옵트인을 확인한 뒤 활성화하세요",
		es: "Confirma la opción Tier 2 en CLI para activar",
		fr: "Confirmez l'option Tier 2 dans CLI pour activer",
	},
	"pkce_connect_btn": {
		zh: "一键连接 OpenRouter（免复制密钥）",
		tw: "一鍵連線 OpenRouter（免複製金鑰）",
		en: "Connect OpenRouter (no key copy)",
		ja: "OpenRouter を接続（キーコピー不要）",
		de: "OpenRouter verbinden (ohne Schlüsselkopie)",
		ko: "OpenRouter 연결 (키 복사 없음)",
		es: "Conectar OpenRouter (sin copiar clave)",
		fr: "Connecter OpenRouter (sans copier de clé)",
	},
	"pkce_waiting": {
		zh: "正在等待浏览器完成授权…",
		tw: "正在等待瀏覽器完成授權…",
		en: "Waiting for browser authorization…",
		ja: "ブラウザでの認証を待っています…",
		de: "Warte auf Browser-Autorisierung…",
		ko: "브라우저 인증 대기 중…",
		es: "Esperando autorización en el navegador…",
		fr: "En attente d'autorisation dans le navigateur…",
	},
	"pkce_open_link": {
		zh: "重新打开授权页",
		tw: "重新開啟授權頁",
		en: "Open auth page",
		ja: "認証ページを開く",
		de: "Autorisierungsseite öffnen",
		ko: "인증 페이지 열기",
		es: "Abrir página",
		fr: "Ouvrir la page",
	},
	"pkce_cancel_btn": {
		zh: "取消",
		tw: "取消",
		en: "Cancel",
		ja: "キャンセル",
		de: "Abbrechen",
		ko: "취소",
		es: "Cancelar",
		fr: "Annuler",
	},
	"pkce_connected": {
		zh: "已通过 OAuth 连接 OpenRouter",
		tw: "已透過 OAuth 連線 OpenRouter",
		en: "Connected to OpenRouter via OAuth",
		ja: "OAuth で OpenRouter に接続しました",
		de: "Per OAuth mit OpenRouter verbunden",
		ko: "OAuth로 OpenRouter에 연결됨",
		es: "Conectado a OpenRouter por OAuth",
		fr: "Connecté à OpenRouter via OAuth",
	},
	"pkce_failed": {
		zh: "OpenRouter 授权未完成，可直接粘贴密钥",
		tw: "OpenRouter 授權未完成，可直接貼上金鑰",
		en: "OpenRouter sign-in did not finish — you can paste a key below",
		ja: "認証が完了しませんでした。キーを貼り付けてください",
		de: "Anmeldung fehlgeschlagen — Schlüssel unten einfügen",
		ko: "인증이 완료되지 않았습니다. 아래에 키를 붙여넣으세요",
		es: "El acceso no terminó — puedes pegar la clave abajo",
		fr: "Connexion inachevée — collez une clé ci-dessous",
	},
	"pkce_manual_guide": {
		zh: "获取密钥：openrouter.ai/settings/keys",
		tw: "取得金鑰：openrouter.ai/settings/keys",
		en: "Get a key at openrouter.ai/settings/keys",
		ja: "キー取得：openrouter.ai/settings/keys",
		de: "Schlüssel unter openrouter.ai/settings/keys",
		ko: "키 발급: openrouter.ai/settings/keys",
		es: "Obtén una clave en openrouter.ai/settings/keys",
		fr: "Obtenir une clé sur openrouter.ai/settings/keys",
	},
	"cap_voice_title": {
		zh: "语音卡片",
		tw: "語音卡片",
		en: "Voice Card",
		ja: "音声カード",
		de: "Sprachkarte",
		ko: "음성 카드",
		es: "Tarjeta de voz",
		fr: "Carte vocale",
	},
	"cap_voice_desc": {
		zh: "仅需麦克风，无需屏幕录制或辅助功能",
		tw: "僅需麥克風，無需螢幕錄製或輔助使用",
		en: "Mic only — no Screen Recording or Accessibility",
		ja: "マイクのみ（画面収録・アクセシビリティ不要）",
		de: "Nur Mikrofon — ohne Bildschirmaufnahme/Bedienungshilfen",
		ko: "마이크만 필요 (화면 기록·손쉬운 사용 불필요)",
		es: "Solo micrófono — sin pantalla ni accesibilidad",
		fr: "Micro seul — sans écran ni accessibilité",
	},
	"cap_guide_title": {
		zh: "看屏引导",
		tw: "看螢幕引導",
		en: "Screen Guide",
		ja: "画面ガイド",
		de: "Bildschirmhilfe",
		ko: "화면 안내",
		es: "Guía en pantalla",
		fr: "Guide écran",
	},
	"cap_guide_desc": {
		zh: "麦克风 + 屏幕录制，无需辅助功能",
		tw: "麥克風 + 螢幕錄製，無需輔助使用",
		en: "Mic + Screen Recording — no Accessibility",
		ja: "マイク＋画面収録（アクセシビリティ不要）",
		de: "Mikrofon + Bildschirmaufnahme — ohne Bedienungshilfen",
		ko: "마이크 + 화면 기록 (손쉬운 사용 불필요)",
		es: "Micrófono + pantalla — sin accesibilidad",
		fr: "Micro + écran — sans accessibilité",
	},
	"cap_operate_title": {
		zh: "帮我操作",
		tw: "幫我操作",
		en: "Operate",
		ja: "操作サポート",
		de: "Bedienen",
		ko: "직접 조작",
		es: "Operar",
		fr: "Agir",
	},
	"cap_operate_desc": {
		zh: "需麦克风、屏幕录制与辅助功能",
		tw: "需麥克風、螢幕錄製與輔助使用",
		en: "Mic + Screen Recording + Accessibility",
		ja: "マイク＋画面収録＋アクセシビリティ",
		de: "Mikrofon + Bildschirmaufnahme + Bedienungshilfen",
		ko: "마이크 + 화면 기록 + 손쉬운 사용",
		es: "Micrófono + pantalla + accesibilidad",
		fr: "Micro + écran + accessibilité",
	},
	"cap_mic_required": {
		zh: "请先开启麦克风权限，或切换为仅文字模式",
		tw: "請先開啟麥克風權限，或切換為僅文字模式",
		en: "Allow Microphone access first, or switch to text-only",
		ja: "先にマイク権限を許可するか、テキストのみにしてください",
		de: "Bitte zuerst Mikrofon erlauben oder Nur-Text wählen",
		ko: "먼저 마이크 권한을 허용하거나 텍스트 전용으로 전환하세요",
		es: "Permite el micrófono o cambia a solo texto",
		fr: "Autorisez le micro ou passez en texte seul",
	},
	"mic_diag_unavailable": {
		zh: "所选麦克风不可用或已断开（未自动切换为默认设备）",
		tw: "所選麥克風不可用或已中斷連線（未自動切換為預設裝置）",
		en: "Selected microphone is unavailable (not switched to default)",
		ja: "選択したマイクは利用できません（既定には切替しません）",
		de: "Gewähltes Mikrofon nicht verfügbar (kein Wechsel auf Standard)",
		ko: "선택한 마이크를 사용할 수 없습니다 (기본값으로 전환 안 함)",
		es: "El micrófono elegido no está disponible (sin cambio automático)",
		fr: "Micro sélectionné indisponible (pas de bascule auto)",
	},
	"mic_diag_bt_switch": {
		zh: "蓝牙耳机可能正在切换 HFP/A2DP 通话模式，请稍后重试",
		tw: "藍牙耳機可能正在切換 HFP/A2DP 通話模式，請稍後重試",
		en: "Bluetooth headset may be switching HFP/A2DP mode — retry in a moment",
		ja: "Bluetooth の HFP/A2DP 切替中の可能性があります。少し待って再試行してください",
		de: "Bluetooth-Headset wechselt evtl. HFP/A2DP — gleich erneut testen",
		ko: "블루투스 HFP/A2DP 모드 전환 중일 수 있습니다. 잠시 후 다시 시도하세요",
		es: "El auricular Bluetooth puede estar cambiando HFP/A2DP — reintenta",
		fr: "Le casque Bluetooth bascule peut-être en HFP/A2DP — réessayez",
	},
	"mic_diag_zero_frames": {
		zh: "麦克风未返回音频帧 — 可能已静音、被占用或蓝牙 HFP/A2DP 切换中",
		tw: "麥克風未回傳音訊影格 — 可能已靜音、被佔用或藍牙 HFP/A2DP 切換中",
		en: "No audio frames received — check mute, app lock, or Bluetooth HFP/A2DP",
		ja: "音声フレームがありません。ミュートや Bluetooth HFP/A2DP を確認してください",
		de: "Keine Audiodaten — Stummschaltung oder Bluetooth HFP/A2DP prüfen",
		ko: "오디오 프레임 없음 — 음소거 또는 블루투스 HFP/A2DP를 확인하세요",
		es: "Sin audio recibido — revisa silencio o Bluetooth HFP/A2DP",
		fr: "Aucune trame audio — vérifiez muet ou Bluetooth HFP/A2DP",
	},
	"mic_diag_silent_muted": {
		zh: "检测到接近零音量 — 请检查硬件静音键、输入音量或蓝牙 HFP/A2DP 模式",
		tw: "偵測到接近零音量 — 請檢查硬體靜音鍵、輸入音量或藍牙 HFP/A2DP 模式",
		en: "Near-zero signal (RMS ~0) — check mute switch, input gain, or Bluetooth HFP/A2DP",
		ja: "ほぼ無音です — ミュートスイッチ、入力音量、Bluetooth HFP/A2DP を確認してください",
		de: "Nahezu kein Pegel (RMS ~0) — Stummschaltung, Pegel oder HFP/A2DP prüfen",
		ko: "거의 무음 (RMS ~0) — 음소거 스위치, 입력 볼륨, HFP/A2DP를 확인하세요",
		es: "Señal casi nula (RMS ~0) — revisa silencio, volumen o HFP/A2DP",
		fr: "Signal quasi nul (RMS ~0) — vérifiez muet, gain ou HFP/A2DP",
	},
	"mic_diag_perm_denied": {
		zh: "麦克风权限被拒绝，请在系统设置中允许访问",
		tw: "麥克風權限被拒絕，請在系統設定中允許存取",
		en: "Microphone permission denied — allow access in System Settings",
		ja: "マイク権限が拒否されました。システム設定で許可してください",
		de: "Mikrofonberechtigung verweigert — in Systemeinstellungen erlauben",
		ko: "마이크 권한이 거부되었습니다. 시스템 설정에서 허용하세요",
		es: "Permiso de micrófono denegado — actívalo en Ajustes",
		fr: "Autorisation micro refusée — activez-la dans les Réglages",
	},
	"mic_diag_forbidden": {
		zh: "不允许选择系统回环设备作为麦克风输入",
		tw: "不允許選擇系統迴圈裝置作為麥克風輸入",
		en: "System loopback devices cannot be selected as microphone input",
		ja: "システムループバックはマイク入力に選択できません",
		de: "System-Loopback kann nicht als Mikrofon gewählt werden",
		ko: "시스템 루프백 장치는 마이크 입력으로 선택할 수 없습니다",
		es: "No se permite bucle del sistema como micrófono",
		fr: "La boucle système ne peut pas être utilisée comme micro",
	},
	"onb_persist_err": {
		zh: "保存进度失败，已回滚到上一步",
		tw: "儲存進度失敗，已回復至上一步",
		en: "Failed to save onboarding progress; rolled back",
		ja: "進行状況の保存に失敗したため戻しました",
		de: "Fortschritt konnte nicht gespeichert werden; zurückgesetzt",
		ko: "진행 상태 저장 실패로 이전 단계로 되돌렸습니다",
		es: "No se pudo guardar el progreso; se revirtió",
		fr: "Échec de sauvegarde de la progression ; annulé",
	},
}

func waveB2Label(lang Language, key string) string {
	entry, ok := waveB2Labels[key]
	if !ok {
		return key
	}
	return entry.pick(lang)
}

func onboardingCapabilityCopy(lang Language, cap control.OnboardingCapability) (title, desc string) {
	switch cap {
	case control.CapabilityVoiceCard:
		return waveB2Label(lang, "cap_voice_title"), waveB2Label(lang, "cap_voice_desc")
	case control.CapabilityOperate:
		return waveB2Label(lang, "cap_operate_title"), waveB2Label(lang, "cap_operate_desc")
	default:
		return waveB2Label(lang, "cap_guide_title"), waveB2Label(lang, "cap_guide_desc")
	}
}
