package ui

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
)

func renderVoiceTab(state *SettingsState, c Copy) {
	ui.Text(c.SettingsAudioSec).Style(stylePageTitle)

	ui.Column().Style(styleCard).Children(func() {
		// Mic Enable
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsMicEnable).Style(styleBodyLabel)
			ui.Spacer()
			ui.Switch(state.MicEnabled, "").Label(c.SettingsMicEnable)
		})

		if !buildflags.IsStoreBuild() && state.SystemAudioEnabled != nil {
			renderGlacierDivider()
			sysAudioLbl := v092Label(state.Lang.Get(), "system_audio_label")
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				ui.Text(sysAudioLbl).Style(styleBodyLabel)
				ui.Spacer()
				ui.Switch(state.SystemAudioEnabled, "").Label(sysAudioLbl)
			})
		}

		renderGlacierDivider()

		// Microphone Input Device Selector + 6s Local Silence Self-Test (P0-1)
		ui.Dynamic(func() {
			curLang := state.Lang.Get()
			curDev := ""
			if state.MicDeviceID != nil {
				curDev = strings.TrimSpace(state.MicDeviceID.Get())
			}
			codes := []string{""}
			names := map[string]string{"": v0715Label(curLang, "mic_device_default")}
			foundCur := curDev == ""
			if state.MicDevices != nil {
				if listPtr := state.MicDevices.Get(); listPtr != nil {
					for _, d := range *listPtr {
						id := strings.TrimSpace(d.ID)
						if id == "" || config.IsForbiddenAudioDeviceID(id) {
							continue
						}
						if _, exists := names[id]; exists {
							continue
						}
						label := strings.TrimSpace(d.Name)
						if label == "" {
							label = id
						}
						codes = append(codes, id)
						names[id] = label
						if id == curDev {
							foundCur = true
						}
					}
				}
			}
			if !foundCur && curDev != "" {
				codes = append(codes, curDev)
				names[curDev] = fmt.Sprintf(v0715Label(curLang, "mic_device_unavailable_fmt"), curDev)
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
				ui.Text(v0715Label(curLang, "mic_device_label")).Style(styleBodyLabel)
				ui.Spacer()
				if state.MicDeviceID != nil {
					ui.SelectNamed(state.MicDeviceID, codes, func(v string) string {
						if nm, ok := names[v]; ok {
							return nm
						}
						return v
					}).Style(s.MinWidth(200)).Label(v0715Label(curLang, "mic_device_label"))
				}
				if state.OnRefreshMicDevices != nil {
					refLbl := v0715Label(curLang, "mic_refresh_btn")
					ui.Row().Style(styleGhostPillBtn, s.Padding(s.Pad(4, 10)), s.NoShrink(true)).Label(refLbl).OnClick(func() {
						state.OnRefreshMicDevices()
					}).Children(func() {
						ui.Text(refLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
					})
				}
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				testingMic := state.MicTestRunning != nil && state.MicTestRunning.Get()
				testLbl := v0715Label(curLang, "mic_test_btn")
				if testingMic {
					testLbl = v0715Label(curLang, "mic_testing_btn")
				}
				level := float32(0)
				if state.MicTestLevel != nil {
					level = state.MicTestLevel.Get()
				}
				pct := int(math.Min(100, math.Max(0, float64(level)*400.0)))
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
					ui.Row().Style(styleGhostPillBtn, s.Padding(s.Pad(4, 12)), s.NoShrink(true)).Label(testLbl).Disabled(testingMic).OnClick(func() {
						if !testingMic && state.OnTestMicrophone != nil {
							state.OnTestMicrophone()
						}
					}).Children(func() {
						ui.Text(testLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
					})
					ui.Box().Style(s.Grow(1), s.Height(8), s.Radius(4), s.Background(tokBorder), s.Overflow(s.Clip)).Children(func() {
						barCol := tokAccent
						if pct < 4 {
							barCol = tokStatusWarnFg
						} else if pct >= 12 {
							barCol = tokStatusOKFg
						}
						ui.Box().Style(s.Width(s.Percent(float32(pct))), s.Height(s.Fill), s.Radius(4), s.Background(barCol))
					})
				})
				if state.MicTestStatus != nil {
					if stTxt := strings.TrimSpace(state.MicTestStatus.Get()); stTxt != "" {
						col := tokInkSecondary
						if state.MicTestTone != nil {
							switch state.MicTestTone.Get() {
							case "ok":
								col = tokStatusOKFg
							case "warn":
								col = tokStatusWarnFg
							case "err":
								col = tokStatusDangerFg
							}
						}
						ui.Text(stTxt).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(col))
					}
				}
			})
		})

		renderGlacierDivider()

		// Output Route Segmented Control
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			ui.Text(c.SettingsOutputRoute).Style(styleBodyLabel)
			ui.Spacer()
			renderSegmentedControl([]struct{ Value, Label string }{
				{string(config.AudioRouteUnknown), c.RouteAutoLabel},
				{string(config.AudioRouteHeadphones), c.RouteHeadphonesLabel},
				{string(config.AudioRouteSpeaker), c.RouteSpeakerLabel},
			}, state.OutputRoute.Get(), func(val string) {
				state.OutputRoute.Set(val)
			})
		})

		renderGlacierDivider()

		// Max Toggle-PTT Seconds with crisp quick presets + manual input (isolated in ui.Dynamic).
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.Text(c.SettingsToggleMaxSec).Style(styleBodyLabel)
			ui.Spacer()
			ui.Dynamic(func() {
				renderSegmentedControl([]struct{ Value, Label string }{
					{"15", "15s"},
					{"45", "45s"},
					{"90", "90s"},
				}, strings.TrimSpace(state.ToggleMaxSecs.Get()), func(val string) {
					state.ToggleMaxSecs.Set(val)
				})
			})
			ui.TextInput(state.ToggleMaxSecs).Style(ccInputStyle, s.Width(64)).Label(c.SettingsToggleMaxSec)
		})

		renderGlacierDivider()

		// Hands-Free (v0.5.1 unified MicArbiter + SleepWake + EchoGate)
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
			ui.Text(c.SettingsHandsFree).Style(styleBodyLabel)
			ui.Spacer()
			ui.Switch(state.HandsFree, "").Label(c.SettingsHandsFree)
		})
	})

	// Reply Voice & Speaking Speed card (Realtime presets + custom voice ID + unified speed control).
	if state.V030 != nil && state.V030.RealtimeVoice != nil && state.V030.TTSSpeed != nil {
		renderTutorVoiceAndSpeedCard(state)
	}

	// Voice Dictation Hotkey, Polish Mode & Personal Glossary card (v0.12.0).
	renderDictationAndGlossaryCard(state)
}

const maxParsedGlossaryLines = 250

func formatGlossaryEntries(entries []config.GlossaryEntry) string {
	norm := config.NormalizeGlossary(entries)
	if len(norm) == 0 {
		return ""
	}
	lines := make([]string, 0, len(norm))
	for _, e := range norm {
		lines = append(lines, e.Spoken+" -> "+e.Canonical)
	}
	return strings.Join(lines, "\n")
}

func parseGlossaryText(raw string) []config.GlossaryEntry {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []config.GlossaryEntry
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		if len(out) >= maxParsedGlossaryLines {
			break
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		var left, right string
		switch {
		case strings.Contains(trimmed, "->"):
			left, right, _ = strings.Cut(trimmed, "->")
		case strings.Contains(trimmed, "→"):
			left, right, _ = strings.Cut(trimmed, "→")
		case strings.Contains(trimmed, "="):
			left, right, _ = strings.Cut(trimmed, "=")
		default:
			continue
		}
		spoken := strings.TrimSpace(left)
		canonical := strings.TrimSpace(right)
		if spoken == "" || canonical == "" {
			continue
		}
		out = append(out, config.GlossaryEntry{Spoken: spoken, Canonical: canonical})
	}
	return config.NormalizeGlossary(out)
}

func renderDictationAndGlossaryCard(state *SettingsState) {
	if state == nil || state.DictationPolishMode == nil || state.GlossaryText == nil {
		return
	}
	onRec := func(recording bool) {
		if state.V041 != nil && state.V041.OnShortcutRecording != nil {
			state.V041.OnShortcutRecording(recording)
		}
	}

	ui.Column().Style(styleCard, s.Gap(10)).Children(func() {
		ui.Text(func() string {
			return v092Label(state.Lang.Get(), "dictation_card_title")
		}).Style(styleBodyLabel)

		// 1. Global Dictation Hotkey Recorder + Enable/Disable Toggle
		if state.DictationHotkey != nil {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
				ui.Text(func() string {
					return v092Label(state.Lang.Get(), "dictation_hotkey_label")
				}).Style(styleBodyLabel)
				ui.Spacer()
				ui.Dynamic(func() {
					curLang := state.Lang.Get()
					disabled := state.DictationHotkeyDisabled != nil && state.DictationHotkeyDisabled.Get()
					if disabled {
						ui.Text(v092Label(curLang, "dictation_hotkey_disabled_hint")).Style(styleMutedCaption)
						enableLbl := v092Label(curLang, "dictation_hotkey_enable")
						ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(enableLbl).OnClick(func() {
							if state.DictationHotkeyDisabled != nil {
								state.DictationHotkeyDisabled.Set(false)
							}
							if state.DictationHotkey.Get().IsZero() {
								state.DictationHotkey.Set(parseShortcutOrDefault(config.DefaultDictationHotkey, config.DefaultDictationHotkey))
							}
						}).Children(func() {
							ui.Text(enableLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
						})
						return
					}
					ui.ShortcutRecorder(state.DictationHotkey).
						Label(v092Label(curLang, "dictation_hotkey_label")).
						OnRecording(onRec).
						Validate(func(k ui.KeyShortcut) error {
							if k.IsZero() {
								return nil
							}
							acc := k.Accelerator()
							if err := config.ValidateHotkey(acc); err != nil {
								return err
							}
							if conflict, owner := config.DetectHotkeyConflict(acc); conflict {
								return fmt.Errorf("conflicts with %s", owner)
							}
							if state.V041 != nil {
								if state.V041.TogglePTTShortcut != nil {
									if ptt := state.V041.TogglePTTShortcut.Get(); !ptt.IsZero() && config.HotkeysCollide(ptt.Accelerator(), acc) {
										return config.ErrHotkeyCollision
									}
								}
								if state.V041.EmergencyStopShortcut != nil {
									if stop := state.V041.EmergencyStopShortcut.Get(); !stop.IsZero() && config.HotkeysCollide(stop.Accelerator(), acc) {
										return config.ErrHotkeyCollision
									}
								}
								if state.V041.CircleAskShortcut != nil && (state.V041.CircleAskDisabled == nil || !state.V041.CircleAskDisabled.Get()) {
									if circle := state.V041.CircleAskShortcut.Get(); !circle.IsZero() && config.HotkeysCollide(circle.Accelerator(), acc) {
										return config.ErrHotkeyCollision
									}
								}
							}
							return nil
						}).
						OnChange(func() {
							if state.DictationHotkey.Get().IsZero() {
								if state.DictationHotkeyDisabled != nil {
									state.DictationHotkeyDisabled.Set(true)
								}
								state.DictationHotkey.Set(parseShortcutOrDefault(config.DefaultDictationHotkey, config.DefaultDictationHotkey))
							}
						})
					disableLbl := v092Label(curLang, "dictation_hotkey_disable")
					ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(disableLbl).OnClick(func() {
						if state.DictationHotkeyDisabled != nil {
							state.DictationHotkeyDisabled.Set(true)
						}
					}).Children(func() {
						ui.Text(disableLbl).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkSecondary), s.NoWrap(true))
					})
				})
			})
			renderGlacierDivider()
		}

		// 2. Voice Polish Mode Segmented Selector
		ui.Dynamic(func() {
			curLang := state.Lang.Get()
			curMode := config.NormalizeDictationPolishMode(state.DictationPolishMode.Get())
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
					ui.Text(v092Label(curLang, "dictation_polish_label")).Style(styleBodyLabel)
					ui.Spacer()
					renderSegmentedControl([]struct{ Value, Label string }{
						{config.DictationPolishOff, v092Label(curLang, "dictation_polish_off")},
						{config.DictationPolishStandard, v092Label(curLang, "dictation_polish_standard")},
						{config.DictationPolishSmartScene, v092Label(curLang, "dictation_polish_smart_scene")},
					}, curMode, func(val string) {
						state.DictationPolishMode.Set(config.NormalizeDictationPolishMode(val))
					})
				})
				ui.Text(v092Label(curLang, "dictation_polish_hint")).Style(styleMutedCaption)
			})
		})

		renderGlacierDivider()

		// 3. Compact Personal Glossary Editor (source -> target or wrong = right)
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text(func() string {
					return v092Label(state.Lang.Get(), "dictation_glossary_label")
				}).Style(styleBodyLabel)
				ui.Spacer()
				ui.Text(func() string {
					n := len(parseGlossaryText(state.GlossaryText.Get()))
					return fmt.Sprintf("%d / %d", n, config.MaxGlossaryEntries)
				}).Style(styleMutedCaption, s.NoWrap(true))
			})
			ta := ui.TextArea(state.GlossaryText).
				Placeholder(func() string {
					return v092Label(state.Lang.Get(), "dictation_glossary_placeholder")
				}).
				Lines(4, 8)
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
			ui.Text(func() string {
				return v092Label(state.Lang.Get(), "dictation_glossary_hint")
			}).Style(styleMutedCaption)
		})
	})
}

// sanitizeVoiceForProviderTransition clears or resets foreign provider-specific RealtimeVoice
// presets when switching providers, keeping st.lastProvider synchronized across UI transitions
// and SyncFromConfig calls.
func (st *SettingsState) sanitizeVoiceForProviderTransition(nextProv config.ProviderID) {
	if st == nil {
		return
	}
	prevProv := st.lastProvider
	if prevProv == "" {
		prevProv = st.baseCfg.Provider.Active
	}
	if prevProv == nextProv {
		st.lastProvider = nextProv
		return
	}
	if st.V030 != nil && st.V030.RealtimeVoice != nil {
		curVoice := strings.TrimSpace(st.V030.RealtimeVoice.Peek())
		sanitized := config.SanitizeVoiceForProviderTransition(prevProv, nextProv, curVoice)
		if sanitized != curVoice {
			st.V030.RealtimeVoice.Set(sanitized)
		}
	}
	st.lastProvider = nextProv
}

func realtimeVoicePresetsForProvider(p config.ProviderID) (presets []string, defaultVoice string) {
	return config.RealtimeVoicePresetsForProvider(p)
}

func renderTutorVoiceAndSpeedCard(state *SettingsState) {
	// Single-mounted proxy signal for non-OpenAI / non-Custom providers so legacy default "alloy"
	// renders empty (showing the active provider's placeholder) without leaking watchers inside ui.Dynamic.
	nonOpenAIProxy := ui.NewSignal("")
	syncingProxy := false
	ui.Watch(nonOpenAIProxy.Get, func(v, _ string) {
		if syncingProxy || state.V030 == nil || state.V030.RealtimeVoice == nil {
			return
		}
		curProv := config.ProviderID(strings.TrimSpace(signalStr(state.Provider)))
		if curProv == config.ProviderOpenAI || curProv == config.ProviderCustom || curProv == config.ProviderDoubao {
			return
		}
		if strings.TrimSpace(v) == "" && strings.EqualFold(strings.TrimSpace(state.V030.RealtimeVoice.Peek()), config.DefaultTTSVoice) {
			return
		}
		if v != state.V030.RealtimeVoice.Peek() {
			state.V030.RealtimeVoice.Set(v)
		}
	})
	ui.Dynamic(func() {
		curLang := state.Lang.Get()
		curProv := config.ProviderID(strings.TrimSpace(signalStr(state.Provider)))
		if curProv == config.ProviderCustom && !state.V030.TTSEnabled.Get() {
			return
		}
		presets, defVoice := realtimeVoicePresetsForProvider(curProv)
		isMOSSTTS := curProv == config.ProviderCustom &&
			(config.IsMOSSEndpoint(strings.TrimSpace(signalStr(state.V030.TTSBaseURL))) ||
				strings.HasPrefix(strings.ToLower(strings.TrimSpace(signalStr(state.V030.TTSModel))), "moss-tts"))

		voiceSig := state.V030.RealtimeVoice
		if curProv == config.ProviderDoubao && state.DoubaoVoice != nil {
			voiceSig = state.DoubaoVoice
		} else if curProv == config.ProviderCustom {
			voiceSig = state.V030.TTSVoice
		}

		ui.Column().Style(styleCard).Children(func() {
			ui.Text(v092Label(curLang, "voice_tutor_card_title")).Style(styleBodyLabel)

			curVoice := strings.TrimSpace(voiceSig.Get())
			inputVoiceSig := voiceSig
			if curProv != config.ProviderOpenAI && curProv != config.ProviderCustom && curProv != config.ProviderDoubao {
				display := curVoice
				if strings.EqualFold(display, config.DefaultTTSVoice) {
					display = ""
				}
				if nonOpenAIProxy.Peek() != display {
					syncingProxy = true
					nonOpenAIProxy.Set(display)
					syncingProxy = false
				}
				inputVoiceSig = nonOpenAIProxy
			}
			effectiveVoice := curVoice
			if effectiveVoice == "" || (curProv != config.ProviderOpenAI && curProv != config.ProviderCustom && strings.EqualFold(effectiveVoice, config.DefaultTTSVoice)) {
				effectiveVoice = defVoice
			}

			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
					ui.Text(v092Label(curLang, "voice_preset_label")).Style(styleBodyLabel)
					ui.Spacer()
					ui.TextInput(inputVoiceSig).Placeholder(defVoice).Style(ccInputStyle, s.Width(200)).Label(v092Label(curLang, "voice_preset_label"))
				})
				if len(presets) > 0 {
					ui.Row().Style(s.Width(s.Fill), s.Gap(6), s.Wrap(true)).Children(func() {
						for _, preset := range presets {
							v := preset
							renderPresetChipStyled(v, strings.EqualFold(effectiveVoice, v), false, func() {
								voiceSig.Set(v)
							})
						}
					})
				}
				ui.Text(v092Label(curLang, "voice_preset_hint")).Style(styleMutedCaption)
			})

			if !isMOSSTTS {
				renderGlacierDivider()

				curSpeed := state.V030.TTSSpeed.Get()
				if curSpeed <= 0 {
					curSpeed = 1
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
						ui.Text(v092Label(curLang, "voice_speed_label")).Style(styleBodyLabel)
						ui.Spacer()
						renderSegmentedControl([]struct{ Value, Label string }{
							{"0.85", "0.85x"},
							{"1", "1.0x"},
							{"1.25", "1.25x"},
							{"1.5", "1.5x"},
							{"1.75", "1.75x"},
						}, strconv.FormatFloat(curSpeed, 'f', -1, 64), func(val string) {
							if v, err := strconv.ParseFloat(val, 64); err == nil {
								state.V030.TTSSpeed.Set(v)
							}
						})
					})
					ui.Text(v092Label(curLang, "voice_speed_hint")).Style(styleMutedCaption)
				})
			}
		})
	})
}
