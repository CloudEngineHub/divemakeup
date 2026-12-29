package ui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/domain"
	"github.com/web-casa/divemakeup/internal/telemetry"
)

func (st *SettingsState) currentDisplays() []DisplayChoice {
	if ptr := st.Displays.Get(); ptr != nil {
		return *ptr
	}
	return nil
}

func (st *SettingsState) currentShareConfig() config.ShareConfig {
	if ptr := st.ShareConfig.Get(); ptr != nil {
		return *ptr
	}
	return config.ShareConfig{AuthorizedDisplayIDs: []string{}}
}

func (st *SettingsState) isDisplaySelected(displayID string) bool {
	share := st.currentShareConfig()
	if share.DefaultShareMode == domain.ShareFollowActive && share.AuthorizedDisplayIDs == nil {
		return true
	}
	for _, id := range share.AuthorizedDisplayIDs {
		if id == displayID {
			return true
		}
	}
	return false
}

func displayChoiceIDs(choices []DisplayChoice) []string {
	ids := make([]string, 0, len(choices))
	for _, ch := range choices {
		ids = append(ids, ch.ID)
	}
	return ids
}

func needsStaleDisplaySync(share config.ShareConfig) bool {
	return share.DefaultShareMode == domain.SharePinnedDisplay ||
		share.DefaultShareMode == domain.ShareExplicitDisplays ||
		(share.DefaultShareMode == domain.ShareFollowActive && share.AuthorizedDisplayIDs != nil)
}

func staleDisplaysNoticeText(lang Language, count int) string {
	switch lang {
	case LangZH:
		return fmt.Sprintf("检测到 %d 个已断开的旧显示器授权记录；点击“保存更改”将自动同步为当前可见且已选中的显示器。", count)
	case LangZHTW:
		return fmt.Sprintf("偵測到 %d 個已中斷連線的舊顯示器授權記錄；點擊「儲存變更」將自動同步為目前可見且已選取的顯示器。", count)
	case LangJA:
		return fmt.Sprintf("切断済みの古いディスプレイ許可 ID が %d 件見つかりました。「変更を保存」をクリックすると、現在表示中で選択済みのディスプレイに同期されます。", count)
	case LangKO:
		return fmt.Sprintf("연결이 해제된 이전 디스플레이 승인 ID %d개가 감지되었습니다. '변경 사항 저장'을 클릭하면 현재 표시되고 선택된 디스플레이로 동기화됩니다.", count)
	case LangDE:
		return fmt.Sprintf("%d zuvor autorisierte, getrennte Display-ID(s) erkannt. Klicken Sie auf „Änderungen speichern“, um mit den aktuell sichtbaren ausgewählten Displays zu synchronisieren.", count)
	case LangFR:
		return fmt.Sprintf("%d identifiant(s) d'écran déconnecté(s) précédemment autorisé(s) détecté(s). Cliquez sur « Enregistrer les modifications » pour synchroniser avec les écrans visibles sélectionnés.", count)
	case LangES:
		return fmt.Sprintf("Se detectaron %d ID(s) de pantalla desconectada autorizada(s) previamente. Haga clic en «Guardar cambios» para sincronizar con las pantallas visibles seleccionadas.", count)
	default:
		return fmt.Sprintf("Detected %d previously authorized disconnected display ID(s). Click Save Changes to sync to the currently selected visible display(s).", count)
	}
}

func sameShareConfig(a, b config.ShareConfig) bool {
	return a.DefaultShareMode == b.DefaultShareMode &&
		a.IncludeSecondaryTile == b.IncludeSecondaryTile &&
		(a.AuthorizedDisplayIDs == nil) == (b.AuthorizedDisplayIDs == nil) &&
		slices.Equal(a.AuthorizedDisplayIDs, b.AuthorizedDisplayIDs)
}

// ToggleDisplay updates ShareConfig strictly through config.ApplyDisplaySelection so nil
// ShareFollowActive privilege escalation and SharePinnedDisplay silent ignores are impossible.
func (st *SettingsState) ToggleDisplay(displayID string, selected bool) config.ShareConfig {
	visibleIDs := displayChoiceIDs(st.currentDisplays())
	st.displaysEdited = true
	next, _ := config.ApplyDisplaySelection(st.currentShareConfig(), visibleIDs, displayID, selected)
	st.ShareConfig.Set(&next)
	return next
}

func permStatusTone(raw string) statusTone {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "granted", "not_required":
		return toneOK
	case "denied", "not_determined":
		return toneWarn
	default:
		return toneNeutral
	}
}

func parseResolutionToken(tok string) (string, bool) {
	clean := strings.Trim(strings.ToLower(strings.TrimSpace(tok)), "()[]")
	parts := strings.Split(clean, "x")
	if len(parts) != 2 {
		return "", false
	}
	w, err1 := strconv.Atoi(parts[0])
	h, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 {
		return "", false
	}
	return fmt.Sprintf("%d × %d", w, h), true
}

func splitDisplayMeta(choice DisplayChoice, c Copy) (name, meta string) {
	lbl := strings.TrimSpace(choice.Label)
	var res string
	if choice.Width > 0 && choice.Height > 0 {
		res = fmt.Sprintf("%d × %d", choice.Width, choice.Height)
	}
	if idx := strings.LastIndex(lbl, "("); idx > 0 && strings.HasSuffix(lbl, ")") {
		inner := strings.TrimSpace(lbl[idx+1 : len(lbl)-1])
		if parsed, ok := parseResolutionToken(inner); ok {
			if res == "" {
				res = parsed
			}
		}
		lbl = strings.TrimSpace(lbl[:idx])
	}
	if fields := strings.Fields(lbl); len(fields) >= 2 {
		kept := make([]string, 0, len(fields))
		for _, f := range fields {
			if parsed, ok := parseResolutionToken(f); ok {
				if res == "" {
					res = parsed
				}
				continue
			}
			kept = append(kept, f)
		}
		if len(kept) > 0 {
			lbl = strings.Join(kept, " ")
		}
	}
	if lbl == "" || strings.HasPrefix(strings.ToLower(lbl), "display ") || strings.HasPrefix(lbl, `\\.\DISPLAY`) {
		if choice.Primary {
			name = c.DisplayPrimaryLabel
		} else {
			name = c.DisplayExternalLabel
		}
	} else {
		name = lbl
	}
	role := c.DisplayExternalLabel
	if choice.Primary {
		role = c.DisplayPrimaryLabel
	}
	if res != "" {
		return name, role + " · " + res
	}
	return name, role
}

func renderGeneralTab(ctx *ui.Context, state *SettingsState, c Copy) {
	ui.Text(c.NavGeneral).Style(stylePageTitle)

	ui.Column().Style(styleCard).Children(func() {
		// Language Picker (Follow System + 8 native languages) as one row, so everyday settings stay above the fold.
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsLangLabel).Style(styleBodyLabel)
			ui.Spacer()
			curPref := state.Lang.Get()
			if state.LangPref != nil {
				curPref = state.LangPref.Get()
			}
			codes := []string{}
			names := map[string]string{}
			for _, o := range SupportedLanguageOptions(c) {
				codes = append(codes, string(o.Code))
				names[string(o.Code)] = o.NativeLabel
			}
			choice := ui.NewSignal(string(curPref))
			initialized := false
			ui.Watch(choice.Get, func(next, _ string) {
				if !initialized {
					initialized = true
					return // only a real pick counts, never the initial value
				}
				code := Language(next)
				livePref := state.Lang.Peek()
				if state.LangPref != nil {
					livePref = state.LangPref.Peek()
				}
				if code == livePref {
					return
				}
				if state.LangPref != nil {
					state.LangPref.Set(code)
				}
				if state.OnLangPrefChange != nil {
					state.OnLangPrefChange(code)
					return
				}
				resolved := ResolveEffectiveLanguage(code)
				if state.Lang.Peek() != resolved {
					state.Lang.Set(resolved)
					if state.OnLangChange != nil {
						state.OnLangChange(resolved)
					}
				}
			})
			ui.SelectNamed(choice, codes, func(v string) string { return names[v] }).Style(s.MinWidth(168)).Label(c.SettingsLangLabel)
		})

		renderGlacierDivider()

		// Appearance Theme
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsAppearanceLabel).Style(styleBodyLabel)
			ui.Spacer()
			curTheme := ThemeLight
			if state.Theme != nil {
				curTheme = state.Theme.Get()
			}
			renderSegmentedControl([]struct{ Value, Label string }{
				{string(ThemeLight), c.ThemeLightLabel},
				{string(ThemeDark), c.ThemeDarkLabel},
				{string(ThemeSystem), c.ThemeSystemLabel},
			}, string(curTheme), func(val string) {
				next := NormalizeThemeMode(val)
				if state.Theme != nil && state.Theme.Get() != next {
					state.Theme.Set(next)
					if state.OnThemeChange != nil {
						state.OnThemeChange(next)
					}
				}
			})
		})

	})

	ui.Column().Style(styleCard).Children(func() {
		// Floating LiveBar 1-click Restore Row
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsLiveBarRow).Style(styleBodyLabel)
			ui.Spacer()
			ui.Row().Style(styleGhostPillBtn).Label(c.SettingsShowLiveBarBtn).OnClick(func() {
				if state.OnShowLiveBar != nil {
					state.OnShowLiveBar()
				}
			}).Children(func() {
				ui.Icon(iconEye).Style(s.Width(14), s.Height(14), s.TextColor(tokAccentInk))
				ui.Text(c.SettingsShowLiveBarBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})
		})

		// LiveBar Dock Position (persisted & applied live across multi-monitor/notch safe areas)
		if state.LiveBarDock != nil {
			lang := state.Lang.Get()
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Text(v050Label(lang, "livebar_dock_label")).Style(styleBodyLabel)
				ui.Spacer()
				renderSegmentedControl([]struct{ Value, Label string }{
					{string(config.LiveBarDockTopCenter), v050Label(lang, "dock_top_center")},
					{string(config.LiveBarDockBottomCenter), v050Label(lang, "dock_bottom_center")},
					{string(config.LiveBarDockTopRight), v050Label(lang, "dock_top_right")},
					{string(config.LiveBarDockTopLeft), v050Label(lang, "dock_top_left")},
				}, state.LiveBarDock.Get(), func(val string) {
					state.LiveBarDock.Set(val)
				})
			})
		}

	})

	ui.Column().Style(styleCard).Children(func() {
		// Reduce Motion
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsReduceMotion).Style(styleBodyLabel)
			ui.Spacer()
			ui.Switch(state.ReduceMotion, "").Label(c.SettingsReduceMotion)
		})

		// AI Cursor & Action Feedback Motion (4-level intensity selector)
		if state.ActionFeedbackMotion != nil {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
				ui.Text(c.SettingsActionMotion).Style(styleBodyLabel)
				ui.Spacer()
				renderSegmentedControl([]struct{ Value, Label string }{
					{string(config.ActionMotionFollowSystem), c.ActionMotionFollowSystem},
					{string(config.ActionMotionFull), c.ActionMotionFull},
					{string(config.ActionMotionSubtle), c.ActionMotionSubtle},
					{string(config.ActionMotionOff), c.ActionMotionOff},
				}, string(state.ActionFeedbackMotion.Get()), func(val string) {
					state.ActionFeedbackMotion.Set(config.ActionMotionMode(val))
				})
			})
		}

		// Experimental Windows Direct System FluidCursor toggle & theme preset (v0.7.8 Option 2B)
		if runtime.GOOS == "windows" && !buildflags.IsStoreBuild() && state.ExperimentalSystemFluidCursor != nil {
			v78 := v078For(state.Lang.Get())
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Text(v78.SettingsWinFluidCursor).Style(styleBodyLabel)
				ui.Spacer()
				ui.Switch(state.ExperimentalSystemFluidCursor, "").Label(v78.SettingsWinFluidCursor)
			})
			ui.Show(func() bool { return state.ExperimentalSystemFluidCursor.Get() && state.SystemFluidCursorPreset != nil }, func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
					ui.Text(v78.SettingsWinFluidPreset).Style(styleBodyLabel)
					ui.Spacer()
					renderSegmentedControl([]struct{ Value, Label string }{
						{"skydive", v78.WinFluidPresetSkydive},
						{"mist", v78.WinFluidPresetMist},
						{"obsidian", v78.WinFluidPresetObsidian},
					}, state.SystemFluidCursorPreset.Get(), func(val string) {
						state.SystemFluidCursorPreset.Set(val)
					})
				})
			})
		}
	})

	// Global Shortcuts Card (MyGo beta.14 interactive ShortcutRecorder + conflict guard)
	ui.Text(c.SettingsShortcutsSec).Style(styleSectionTitle)
	ui.Column().Style(styleCard).Children(func() {
		renderInteractiveShortcutsCard(state, c)
	})

	// MCP Host Quick-Copy Card (Direct builds only; zero-secret snippets)
	renderMCPHostQuickCopyCard(ctx, state, state.Lang.Get())

	// Personal Instructions (instructions.md) Editor Card (Plan A2)
	renderUserInstructionsCard(ctx, state, state.Lang.Get())
}

func renderShortcutRow(label string, keys []string) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
		ui.Text(label).Style(styleBodyLabel)
		ui.Spacer()
		ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
			for _, k := range keys {
				ui.Box().Style(styleKeycap).Children(func() {
					ui.Text(k).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkSecondary), s.NoWrap(true))
				})
			}
		})
	})
}

func renderScreenPermsTab(ctx *ui.Context, state *SettingsState, lang Language, c Copy) {
	// Header Row + Right Recheck Ghost Button
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
		ui.Text(v090Label(lang, "cc_tab_safety_perms")).Style(stylePageTitle)
		ui.Spacer()
		ui.Row().Style(styleGhostPillBtn).Label(c.OnbRecheckBtn).OnClick(func() {
			if state.OnRecheckPerms != nil {
				state.OnRecheckPerms()
			}
		}).Children(func() {
			ui.Icon(iconRefresh).Style(s.Width(14), s.Height(14), s.TextColor(tokInkSecondary))
			ui.Text(c.OnbRecheckBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
		})
	})

	// Permissions Card
	srRaw := "unknown"
	micRaw := "unknown"
	if state.ScreenPermStatus != nil {
		srRaw = state.ScreenPermStatus.Get()
	}
	if state.MicPermStatus != nil {
		micRaw = state.MicPermStatus.Get()
	}
	srNotRequired := strings.EqualFold(strings.TrimSpace(srRaw), "not_required")
	srGranted := strings.EqualFold(strings.TrimSpace(srRaw), "granted") || srNotRequired
	micGranted := strings.EqualFold(strings.TrimSpace(micRaw), "granted") || strings.EqualFold(strings.TrimSpace(micRaw), "not_required")
	showRestart := !srGranted && ((state.ShowRestartButton != nil && state.ShowRestartButton.Get()) || runtime.GOOS == "darwin")

	srPillText := localizedPermissionStatus(lang, srRaw)
	if showRestart {
		srPillText = c.PermNeedsRestart
	}

	ui.Column().Style(styleCard).Children(func() {
		// Row 1: Screen Recording
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			renderFluentTile(icoNavScreen)
			ui.Column().Style(s.Gap(4), s.Align(s.Start)).Children(func() {
				ui.Text(c.OnbScreenStatus).Style(styleBodyLabel)
				renderStatusPill(func() string { return srPillText }, func() statusTone {
					if showRestart {
						return toneWarn
					}
					return permStatusTone(srRaw)
				})
			})
			ui.Spacer()
			if showRestart {
				restartLbl := tccRestartButtonLabel(lang, buildflags.DisableSelfRelaunch)
				ui.Row().Style(stylePrimaryPillBtn).Label(restartLbl).OnClick(func() {
					if state.OnRestartAfterTCC != nil {
						state.OnRestartAfterTCC()
					}
				}).Children(func() {
					ui.Text(restartLbl).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(tokOnPrimary), s.NoWrap(true))
				})
			}
			if !srNotRequired {
				ui.Row().Style(styleGhostPillBtn).Label(c.SettingsSystemSettingsBtn).OnClick(func() {
					if state.OnOpenScreenSetting != nil {
						state.OnOpenScreenSetting()
					}
				}).Children(func() {
					ui.Text(c.SettingsSystemSettingsBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
				})
			}
		})

		renderGlacierDivider()

		// Row 2: Microphone
		ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
			renderFluentTile(icoNavVoice)
			ui.Column().Style(s.Gap(4), s.Align(s.Start)).Children(func() {
				ui.Text(c.OnbMicStatus).Style(styleBodyLabel)
				renderStatusPill(func() string { return localizedPermissionStatus(lang, micRaw) }, func() statusTone {
					return permStatusTone(micRaw)
				})
			})
			ui.Spacer()
			if micGranted {
				ui.Box().Style(s.Width(28), s.Height(28), s.Radius(14), s.Align(s.Center), s.Justify(s.Center), s.Background(tokStatusOKBg)).Children(func() {
					ui.Icon(iconCheck).Style(s.Width(14), s.Height(14), s.TextColor(tokStatusOKFg))
				})
			} else {
				ui.Row().Style(styleGhostPillBtn).Label(c.OnbOpenMicBtn).OnClick(func() {
					if state.OnOpenMicSetting != nil {
						state.OnOpenMicSetting()
					}
				}).Children(func() {
					ui.Text(c.OnbOpenMicBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
				})
			}
		})

		if state.PermStatusMsg != nil {
			if msg := strings.TrimSpace(state.PermStatusMsg.Get()); msg != "" {
				renderGlacierDivider()
				ui.Text(msg).Style(s.FontSize(12), s.TextColor(tokAccentInk))
			}
		}
	})

	renderMacOSTCCResetCard := func() {
		if !state.ShowMacOSTCCReset && runtime.GOOS != "darwin" {
			return
		}
		curLang := state.Lang.Get()
		ui.Column().Style(styleCard, s.Gap(8)).Children(func() {
			ui.Text(v0715Label(curLang, "macos_tcc_reset_hint")).Style(styleMutedCaption)
			ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Wrap(true)).Children(func() {
				srResetLbl := v0715Label(curLang, "macos_tcc_reset_screen_btn")
				ui.Row().Style(styleGhostPillBtn, s.Padding(s.Pad(4, 10)), s.NoShrink(true)).Label(srResetLbl).OnClick(func() {
					if state.OnResetMacOSTCC != nil {
						state.OnResetMacOSTCC("screen_recording")
					}
				}).Children(func() {
					ui.Text(srResetLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
				})
				axResetLbl := v0715Label(curLang, "macos_tcc_reset_ax_btn")
				ui.Row().Style(styleGhostPillBtn, s.Padding(s.Pad(4, 10)), s.NoShrink(true)).Label(axResetLbl).OnClick(func() {
					if state.OnResetMacOSTCC != nil {
						state.OnResetMacOSTCC("accessibility")
					}
				}).Children(func() {
					ui.Text(axResetLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
				})
			})
		})
	}

	// Read-only self-check, after the screen picker: diagnostics come second to choosing what AI may see.
	renderSelfCheck := func() {
		renderSelfCheckCardWithActions(ctx, state.Lang.Get(), state.SelfCheckReport, state.SelfCheckRunning, ActiveRadiusSpec(), false, state.OnRunSelfCheck, state.SelfCheckExtra)
	}

	// Visual Display Picker Section (v0.5.2 sculpted 16:10 monitor cards + honest authorization mode)
	ui.Text(c.SettingsDisplaysSec).Style(styleSectionTitle)
	lang = state.Lang.Get()
	share := state.currentShareConfig()
	if share.DefaultShareMode == domain.ShareFollowActive && share.AuthorizedDisplayIDs == nil {
		ui.Text(v050Label(lang, "screen_mode_follow_active")).Style(styleMutedCaption)
	} else {
		ui.Text(v050Label(lang, "screen_mode_explicit")).Style(styleMutedCaption)
	}
	choices := state.currentDisplays()
	if len(choices) == 0 {
		ui.Row().Style(styleCard, s.Align(s.Center)).Children(func() {
			renderIconTile(iconMonitor, tokSurfaceSubtle, tokInkMuted)
			ui.Text(c.SettingsNoDisplays).Style(styleBodySub)
		})
		renderMacOSTCCResetCard()
		renderSelfCheck()
		return
	}
	if needsStaleDisplaySync(share) {
		if _, missingIDs, _ := config.ValidateAuthorizedDisplaysAgainstTopology(share, displayChoiceIDs(choices)); len(missingIDs) > 0 {
			ui.Row().Style(
				s.Width(s.Fill), s.Padding(s.Pad(8, 12)), s.Radius(10),
				s.Background(tokStatusWarnBg), s.BorderWidth(1),
				s.BorderColor(s.LightDark(s.Hex("#FCD34D"), s.RGBA(251, 191, 36, 0.35))),
				s.Gap(8), s.Align(s.Center),
			).Children(func() {
				ui.Icon(iconInfo).Style(s.Width(14), s.Height(14), s.TextColor(tokStatusWarnFg), s.NoShrink(true))
				ui.Text(staleDisplaysNoticeText(lang, len(missingIDs))).Style(s.FontSize(12.5), s.TextColor(tokStatusWarnFg), s.Grow(1), s.MinWidth(0))
			})
		}
	}

	ui.Row().Style(s.Width(s.Fill), s.Gap(14), s.Wrap(true)).Children(func() {
		for _, ch := range choices {
			choice := ch
			selected := state.isDisplaySelected(choice.ID)
			dispName, dispRes := splitDisplayMeta(choice, c)
			clickLabel := choice.Label
			if clickLabel == "" {
				clickLabel = dispName
			}
			// Bounded card width (252px, shrinks gracefully on narrow windows) prevents 9:1 stretching on single-display MacBooks.
			cardStyle := s.Of(
				s.Width(252),
				s.MinWidth(210),
				s.MaxWidth(260),
				s.Padding(14),
				s.Gap(10),
				s.Radius(14),
				s.Background(tokSurface),
				s.Cursor(s.CursorPointer),
				motionState,
				s.Pressed(s.Scale(0.985)),
			)
			if selected {
				cardStyle = s.Of(cardStyle, s.BorderWidth(2), s.BorderColor(tokAccent), s.Shadow(shadowCard))
			} else {
				cardStyle = s.Of(cardStyle, s.BorderWidth(1), s.BorderColor(tokBorder), s.Hover(s.Background(tokSurfaceSubtle)))
			}

			ui.Column().Style(cardStyle).Label(clickLabel).AccessSelected(selected).OnClick(func() {
				state.ToggleDisplay(choice.ID, !selected)
			}).Children(func() {
				// Recessed soft stage framing a properly proportioned 16:10 monitor silhouette + stand.
				stageBg := tokSurfaceSubtle
				bezelCol := tokBorder
				standCol := tokBorder
				screenGrad := gradMonitorNeutral
				if selected {
					stageBg = tokAccentSoft
					bezelCol = tokSignal
					standCol = tokInkPrimary
					screenGrad = gradMonitorSelected
				}

				ui.Column().Style(
					s.Width(s.Fill),
					s.Padding(s.Pad(12, 12, 10, 12)),
					s.Radius(10),
					s.Background(stageBg),
					s.Align(s.Center),
					s.Gap(0),
				).Children(func() {
					// 16:10 Monitor Display Panel (176x106)
					ui.Column().Style(
						s.Width(176),
						s.Height(106),
						s.Radius(8),
						s.Padding(4),
						s.Gap(4),
						ui.GradientFill(screenGrad),
						s.BorderWidth(2),
						s.BorderColor(bezelCol),
						s.Overflow(s.Clip),
					).Children(func() {
						// Top macOS/Desktop menu bar strip with subtle window indicator & clear top-right check badge
						ui.Row().Style(
							s.Width(s.Fill),
							s.Height(18),
							s.Padding(s.Pad(0, 4)),
							s.Align(s.Center),
							s.Radius(4),
							s.Background(s.LightDark(s.RGBA(255, 255, 255, 0.72), s.RGBA(15, 23, 42, 0.55))),
						).Children(func() {
							ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.Background(s.LightDark(s.Hex("#94A3B8"), s.Hex("#64748B"))))
							ui.Box().Style(s.Width(4), s.Height(1))
							ui.Box().Style(s.Width(28), s.Height(5), s.Radius(3), s.Background(s.LightDark(s.Hex("#CBD5E1"), s.Hex("#475569"))))
							ui.Spacer()
							if selected {
								ui.Box().Label("selected-check").AccessHidden(true).Style(
									s.Width(15), s.Height(15), s.Radius(8), s.NoShrink(true),
									s.Align(s.Center), s.Justify(s.Center),
									s.Background(tokAccent),
								).Children(func() {
									ui.Icon(iconCheck).Style(s.Width(9), s.Height(9), s.TextColor(tokOnPrimary))
								})
							} else {
								ui.Box().Style(
									s.Width(15), s.Height(15), s.Radius(8), s.NoShrink(true),
									s.Background(s.LightDark(s.Hex("#FFFFFF"), s.Hex("#1E293B"))),
									s.BorderWidth(1.5),
									s.BorderColor(s.LightDark(s.Hex("#94A3B8"), s.Hex("#64748B"))),
								)
							}
						})
						// Crisp minimalist workspace mockup inside the display (sidebar + content card)
						ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.Gap(4)).Children(func() {
							ui.Box().Style(
								s.Width(44), s.Height(s.Fill), s.Radius(4),
								s.Background(s.LightDark(s.RGBA(255, 255, 255, 0.56), s.RGBA(255, 255, 255, 0.08))),
							)
							ui.Box().Style(
								s.Grow(1), s.Height(s.Fill), s.Radius(4),
								s.Background(s.LightDark(s.RGBA(255, 255, 255, 0.78), s.RGBA(255, 255, 255, 0.14))),
							)
						})
					})
					// Monitor Stand Neck + Base
					ui.Box().Style(s.Width(24), s.Height(7), s.Background(standCol))
					ui.Box().Style(s.Width(64), s.Height(4), s.Radius(2), s.Background(standCol))
				})

				// Display Title, Logical Resolution, and Clear Authorization Status
				ui.Column().Style(s.Width(s.Fill), s.Gap(3), s.Align(s.Start)).Children(func() {
					ui.Text(dispName).Style(s.FontSize(13.5), s.FontWeight(s.Semibold), s.TextColor(tokInkPrimary), s.NoWrap(true))
					ui.Text(dispRes).Style(s.FontSize(12), s.TextColor(tokInkSecondary), s.NoWrap(true))
					if selected {
						ui.Text("✓ "+v050Label(lang, "screen_badge_authorized")).Style(s.FontSize(11.5), s.FontWeight(s.Medium), s.TextColor(tokAccentInk), s.NoWrap(true))
					} else {
						ui.Text(v050Label(lang, "screen_badge_click_select")).Style(s.FontSize(11.5), s.TextColor(tokInkMuted), s.NoWrap(true))
					}
				})
			})
		}
	})
	renderMacOSTCCResetCard()
	renderSelfCheck()
}

func renderPrivacyBudgetTab(ctx *ui.Context, state *SettingsState, c Copy, openURL func(string)) {
	lang := state.Lang.Get()
	ui.Text(c.SettingsPrivacySec).Style(stylePageTitle)

	renderExecutionSafetyCard(state)

	// Budget Guardrails Card (kept near the top so numeric budget inputs remain immediately
	// reachable without scrolling across macOS, Windows, and Linux font metrics).
	ui.Text(c.SettingsBudgetSec).Style(styleSectionTitle)
	ui.Column().Style(styleCard).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(14)).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(6)).Children(func() {
				ui.Text(c.SettingsBudgetMin).Style(styleBodySub)
				ui.TextInput(state.MaxSessionMin).Style(ccInputStyle, s.Width(s.Fill)).Label(c.SettingsBudgetMin)
			})
			ui.Column().Style(s.Grow(1), s.Gap(6)).Children(func() {
				ui.Text(c.SettingsBudgetSoft).Style(styleBodySub)
				ui.TextInput(state.SoftCostUSD).Style(ccInputStyle, s.Width(s.Fill)).Label(c.SettingsBudgetSoft)
			})
			ui.Column().Style(s.Grow(1), s.Gap(6)).Children(func() {
				ui.Text(c.SettingsBudgetHard).Style(styleBodySub)
				ui.TextInput(state.HardCostUSD).Style(ccInputStyle, s.Width(s.Fill)).Label(c.SettingsBudgetHard)
			})
		})
		if state.SessionCostText != nil {
			renderGlacierDivider()
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text(v0710Label(lang, "cost_session_label")).Style(styleBodySub)
				ui.Spacer()
				ui.Dynamic(func() {
					costTxt := strings.TrimSpace(state.SessionCostText.Get())
					if costTxt == "" {
						costTxt = telemetry.DefaultSessionCostTracker().FormatCompact(v0710Label(state.Lang.Get(), "cost_unknown"))
					}
					ui.Text(costTxt).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(tokInkPrimary))
				})
			})
		}
	})

	// Privacy Protection Card
	ui.Column().Style(styleCard).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsProtectTerm).Style(styleBodyLabel)
			ui.Spacer()
			ui.Switch(state.ProtectTerminal, "").Label(c.SettingsProtectTerm)
		})

		if state.HideFromScreenShare != nil && runtime.GOOS != "linux" {
			renderGlacierDivider()
			stealthTitle, stealthDesc := hideFromScreenShareCopy(lang)
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Gap(3), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(stealthTitle).Style(styleBodyLabel)
					ui.Text(stealthDesc).Style(styleMutedCaption)
				})
				ui.Switch(state.HideFromScreenShare, "").Label(stealthTitle)
			})
		}

		if state.AllowLANPlaintextHTTP != nil {
			renderGlacierDivider()
			lanTitle := v091Label(lang, "allow_lan_http_title")
			lanDesc := v091Label(lang, "allow_lan_http_desc")
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Column().Style(s.Gap(3), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(lanTitle).Style(styleBodyLabel)
					ui.Text(lanDesc).Style(styleMutedCaption)
				})
				ui.Switch(state.AllowLANPlaintextHTTP, "").Label(lanTitle)
			})
		}

		renderGlacierDivider()

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconShield, tokStatusOKBg, tokStatusOKFg)
			ui.Text(c.SettingsHardFloor).Style(s.FontSize(14), s.TextColor(tokInkSecondary), s.Grow(1))
		})
	})

	// Third-Party Cloud AI Data Sharing Consents & One-Click Revocation Card (Apple 5.1.2(i) & MS Store 10.5)
	ui.Column().Style(styleCard, s.Gap(10)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconShield, tokAccentSoft, tokAccentInk)
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(storeLabel(lang, "privacy_ai_consent_title")).Style(styleBodyLabel)
				ui.Text(storeLabel(lang, "privacy_ai_consent_desc")).Style(styleMutedCaption)
			})
		})

		ui.Dynamic(func() {
			curLang := state.Lang.Get()
			var consented []string
			if state.ConsentedAIProviders != nil {
				if ptr := state.ConsentedAIProviders.Get(); ptr != nil {
					consented = *ptr
				}
			}
			if len(consented) == 0 {
				if reqProviders := RequiredThirdPartyAIProviders(state.baseCfg); len(reqProviders) > 0 {
					ui.Text(formatQuickSettingsCloudSummary(curLang, reqProviders)).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary))
				} else {
					ui.Text(storeLabel(curLang, "privacy_ai_consent_none")).Style(styleMutedCaption)
				}
			} else {
				ui.Text(storeLabel(curLang, "privacy_ai_consent_authorized_prefix")+FormatAuthorizedAIConsents(curLang, consented)).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary))
			}

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
				revokeLbl := storeLabel(curLang, "privacy_ai_consent_revoke_btn")
				ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(revokeLbl).Disabled(len(consented) == 0).OnClick(func() {
					if len(consented) == 0 {
						return
					}
					if state.OnRevokeAIConsents != nil {
						if _, err := state.OnRevokeAIConsents(); err != nil {
							state.setFeedback(localizedSettingsError(curLang, err), true)
							return
						}
					}
					state.SetConsentedAIProviders(nil)
					if state.AIConsentRevokeMsg != nil {
						state.AIConsentRevokeMsg.Set(storeLabel(curLang, "privacy_ai_consent_revoked_msg"))
					}
				}).Children(func() {
					ui.Text(revokeLbl).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(tokStatusDangerFg), s.NoWrap(true))
				})
				if openURL != nil {
					ui.Row().Style(styleTextLinkBtn, s.NoShrink(true)).Label(storeLabel(curLang, "about_privacy_btn")).OnClick(func() {
						openURL(PrivacyPolicyURL)
					}).Children(func() {
						ui.Icon(iconExternalLink).Style(s.Width(12), s.Height(12), s.TextColor(tokAccentInk))
						ui.Text(storeLabel(curLang, "about_privacy_btn")).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokAccentInk), s.NoWrap(true))
					})
				}
			})

			if state.AIConsentRevokeMsg != nil {
				if msg := strings.TrimSpace(state.AIConsentRevokeMsg.Get()); msg != "" {
					ui.Text(msg).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokStatusOKFg))
				}
			}
		})
	})

	// Local Data & Privacy Cleanup Card (inline two-step confirmation; connects BrokerReadClient.ClearDataScope)
	renderDataClearPrivacyCard(ctx, state)
}

// SetUserInstructionsPath sets an explicit instructions.md path (e.g. for custom -config
// instances) and reloads the UserInstructions signal from that path.
func (st *SettingsState) SetUserInstructionsPath(path string) {
	if st == nil {
		return
	}
	st.UserInstructionsPath = strings.TrimSpace(path)
	if st.UserInstructions == nil {
		return
	}
	p := st.resolveUserInstructionsPath()
	if p == "" {
		st.UserInstructions.Set("")
		return
	}
	if raw, err := config.LoadUserInstructions(p); err == nil {
		st.UserInstructions.Set(raw)
	} else {
		st.UserInstructions.Set("")
	}
}

func (st *SettingsState) resolveUserInstructionsPath() string {
	if st != nil && strings.TrimSpace(st.UserInstructionsPath) != "" {
		return strings.TrimSpace(st.UserInstructionsPath)
	}
	cfgPath, err := config.DefaultConfigPath()
	if err != nil || strings.TrimSpace(cfgPath) == "" {
		return ""
	}
	return config.DefaultInstructionsPath(cfgPath)
}

func fileDirURL(dir string) string {
	cleaned := filepath.Clean(strings.TrimSpace(dir))
	if cleaned == "" || cleaned == "." {
		return ""
	}
	slashed := filepath.ToSlash(cleaned)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func renderUserInstructionsCard(ctx *ui.Context, state *SettingsState, lang Language) {
	if state == nil || state.UserInstructions == nil {
		return
	}
	ui.Text(v091Label(lang, "instr_section_title")).Style(styleSectionTitle)
	ui.Column().Style(styleCard, s.Gap(10)).Children(func() {
		ui.Text(v091Label(lang, "instr_desc")).Style(styleMutedCaption)

		ta := ui.TextArea(state.UserInstructions).
			Placeholder(v091Label(lang, "instr_placeholder")).
			Lines(4, 8).
			MaxLength(config.MaxUserInstructionsRunes)
		ta.Style(
			s.Width(s.Fill),
			s.Padding(s.Pad(10, 12)),
			s.Radius(9),
			s.Background(tokSurface),
			s.BorderWidth(1),
			s.BorderColor(tokBorder),
			s.FontSize(13),
			s.TextColor(tokInkPrimary),
			s.PlaceholderColor(tokInkMuted),
		)

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Wrap(true), s.Gap(8)).Children(func() {
			ui.Text(func() string {
				n := utf8.RuneCountInString(state.UserInstructions.Get())
				return fmt.Sprintf("%d / %d", n, config.MaxUserInstructionsRunes)
			}).Style(styleMutedCaption, s.NoWrap(true))

			ui.Dynamic(func() {
				if state.UserInstructionsStatus == nil {
					return
				}
				msg := strings.TrimSpace(state.UserInstructionsStatus.Get())
				if msg == "" {
					return
				}
				col := tokStatusOKFg
				if state.UserInstructionsError != nil && state.UserInstructionsError.Get() {
					col = tokStatusDangerFg
				}
				ui.Text(msg).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(col))
			})

			ui.Spacer()

			setStatus := func(msg string, isErr bool) {
				apply := func() {
					if state.UserInstructionsStatus != nil {
						state.UserInstructionsStatus.Set(msg)
					}
					if state.UserInstructionsError != nil {
						state.UserInstructionsError.Set(isErr)
					}
				}
				if ctx != nil {
					ctx.Post(apply)
				} else {
					apply()
				}
			}

			openFolderLbl := v091Label(lang, "instr_open_folder_btn")
			ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(openFolderLbl).OnClick(func() {
				curLang := state.Lang.Get()
				instrPath := state.resolveUserInstructionsPath()
				if instrPath == "" {
					setStatus(v091Label(curLang, "instr_path_unavailable"), true)
					return
				}
				dir := filepath.Dir(instrPath)
				_ = os.MkdirAll(dir, 0o700)
				if state.OnOpenFolder != nil {
					state.OnOpenFolder(dir)
					return
				}
				u := fileDirURL(dir)
				if u == "" {
					return
				}
				if state.OnOpenURL != nil {
					state.OnOpenURL(u)
					return
				}
				if ctx != nil {
					ctx.OpenURL(u)
				}
			}).Children(func() {
				ui.Text(openFolderLbl).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})

			clearLbl := v091Label(lang, "instr_clear_btn")
			ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(clearLbl).OnClick(func() {
				curLang := state.Lang.Get()
				instrPath := state.resolveUserInstructionsPath()
				if instrPath == "" {
					setStatus(v091Label(curLang, "instr_path_unavailable"), true)
					return
				}
				if err := config.SaveUserInstructions(instrPath, ""); err != nil {
					setStatus(v091Label(curLang, "instr_save_err"), true)
					return
				}
				state.UserInstructions.Set("")
				setStatus(v091Label(curLang, "instr_cleared_ok"), false)
			}).Children(func() {
				ui.Text(clearLbl).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})

			saveLbl := v091Label(lang, "instr_save_btn")
			ui.Row().Style(stylePrimaryPillBtn, s.NoShrink(true)).Label(saveLbl).OnClick(func() {
				curLang := state.Lang.Get()
				instrPath := state.resolveUserInstructionsPath()
				if instrPath == "" {
					setStatus(v091Label(curLang, "instr_path_unavailable"), true)
					return
				}
				content := state.UserInstructions.Get()
				if err := config.SaveUserInstructions(instrPath, content); err != nil {
					setStatus(v091Label(curLang, "instr_save_err"), true)
					return
				}
				setStatus(v091Label(curLang, "instr_saved_ok"), false)
			}).Children(func() {
				ui.Text(saveLbl).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(tokOnPrimary), s.NoWrap(true))
			})
		})
	})
}
