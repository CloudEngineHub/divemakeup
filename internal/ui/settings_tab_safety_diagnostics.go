package ui

import (
	"runtime"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/web-casa/divemakeup/internal/buildflags"
	"github.com/web-casa/divemakeup/internal/config"
	"github.com/web-casa/divemakeup/internal/engine/tutor"
)

func renderAboutTab(ctx *ui.Context, state *SettingsState, c Copy, reduceFn func() bool, openURL func(string)) {
	ui.Text(c.NavAbout).Style(stylePageTitle)

	// Brand hero: 小潜 under the same water as first run, the name on the page below it.
	renderOnboardingSea(onboardingSeaScene{depth: 1, height: 150, most: 150, mood: OrbDone, radius: ActiveRadiusSpec().Card, still: true}, nil)
	ui.Column().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Padding(s.Pad(0, 24, 6, 24))).Children(func() {
		ui.Text(c.AppTitle).Style(
			s.FontSize(20),
			s.FontWeight(s.Semibold),
			s.TextColor(tokInkPrimary),
			s.LetterSpacing(-0.3),
		)
		ui.Text(c.AboutTagline).Style(s.FontSize(14), s.TextColor(tokInkSecondary), s.TextAlign(s.Center))

		ui.Row().Style(s.Gap(8), s.Wrap(true), s.Justify(s.Center)).Children(func() {
			for _, badge := range []string{
				c.AboutVersionLabel + " v" + AppVersion,
				runtime.GOOS + "/" + runtime.GOARCH,
				"Apache-2.0",
			} {
				b := badge
				ui.Box().Style(
					s.Padding(s.Pad(4, 11)),
					s.Radius(999),
					s.Background(tokSurfaceSubtle),
					s.BorderWidth(1),
					s.BorderColor(tokBorder),
				).Children(func() {
					ui.Text(b).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokInkSecondary), s.NoWrap(true))
				})
			}
		})
	})

	// Official Links Card (https://dive.makeup + GitHub)
	ui.Column().Style(styleCard).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconGlobe, tokAccentSoft, tokAccentInk)
			ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
				ui.Text(c.AboutWebsiteLabel).Style(styleBodyLabel)
				ui.Text(OfficialWebsiteURL).Style(s.FontSize(12), s.FontWeight(s.Medium), s.TextColor(tokAccentInk))
			})
			ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(c.AboutVisitWebsiteBtn).OnClick(func() {
				openURL(OfficialWebsiteURL)
			}).Children(func() {
				ui.Icon(iconExternalLink).Style(s.Width(13), s.Height(13), s.TextColor(tokInkSecondary))
				ui.Text(c.AboutVisitWebsiteBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})
		})

		renderGlacierDivider()

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconLayers, tokSurfaceSubtle, tokInkSecondary)
			ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
				ui.Text(c.AboutRepoLabel).Style(styleBodyLabel)
				ui.Text(GitHubRepoURL).Style(styleMutedCaption)
			})
			ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(c.AboutOpenGitHubBtn).OnClick(func() {
				openURL(GitHubRepoURL)
			}).Children(func() {
				ui.Icon(iconExternalLink).Style(s.Width(13), s.Height(13), s.TextColor(tokInkSecondary))
				ui.Text(c.AboutOpenGitHubBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})
		})

		renderGlacierDivider()

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconShield, tokStatusOKBg, tokStatusOKFg)
			ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
				ui.Text(storeLabel(state.Lang.Get(), "about_privacy_label")).Style(styleBodyLabel)
				ui.Text(PrivacyPolicyURL).Style(styleMutedCaption)
			})
			ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(storeLabel(state.Lang.Get(), "about_privacy_btn")).OnClick(func() {
				openURL(PrivacyPolicyURL)
			}).Children(func() {
				ui.Icon(iconExternalLink).Style(s.Width(13), s.Height(13), s.TextColor(tokInkSecondary))
				ui.Text(storeLabel(state.Lang.Get(), "about_privacy_btn")).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})
		})

		renderGlacierDivider()

		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconGlobe, tokSurfaceSubtle, tokInkSecondary)
			ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
				ui.Text(storeLabel(state.Lang.Get(), "about_support_label")).Style(styleBodyLabel)
				ui.Text(SupportURL).Style(styleMutedCaption)
			})
			ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(storeLabel(state.Lang.Get(), "about_support_btn")).OnClick(func() {
				openURL(SupportURL)
			}).Children(func() {
				ui.Icon(iconExternalLink).Style(s.Width(13), s.Height(13), s.TextColor(tokInkSecondary))
				ui.Text(storeLabel(state.Lang.Get(), "about_support_btn")).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})
		})
	})

	// Opt-In Software Updates Card
	renderAboutUpdateCard(ctx, state, openURL)

	// Gate 2d Compliant Sanitized Support Report Card (read-only preview + atomic 0600 file export, zero Clipboard)
	renderAboutSupportReportCard(ctx, state)

	// License & Security Notice
	ui.Row().Style(styleCard, s.Align(s.Center), s.Gap(12)).Children(func() {
		renderIconTile(iconShield, tokStatusOKBg, tokStatusOKFg)
		ui.Text(c.AboutLicenseNote).Style(s.FontSize(12), s.TextColor(tokInkSecondary), s.Grow(1))
	})
}

func renderAboutSupportReportCard(ctx *ui.Context, state *SettingsState) {
	lang := state.Lang.Get()
	ui.Column().Style(styleCard, s.Gap(10)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
			renderIconTile(iconShield, tokAccentSoft, tokAccentInk)
			ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
				ui.Text(v050Label(lang, "support_report_title")).Style(styleBodyLabel)
				ui.Text(v050Label(lang, "support_report_desc")).Style(styleMutedCaption)
			})
		})
		ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
			ui.Dynamic(func() {
				curLang := state.Lang.Get()
				hasPreview := state.SupportReportPreview != nil && strings.TrimSpace(state.SupportReportPreview.Get()) != ""
				label := v050Label(curLang, "support_report_preview")
				if hasPreview {
					label = v050Label(curLang, "support_report_hide")
				}
				ui.Row().Style(styleGhostPillBtn).Label(label).OnClick(func() {
					if hasPreview {
						state.SupportReportPreview.Set("")
						return
					}
					if state.OnBuildSupportReport == nil {
						return
					}
					go func() {
						txt, err := state.OnBuildSupportReport()
						ctx.Post(func() {
							if err != nil {
								state.SupportReportStatus.Set(v050Label(state.Lang.Get(), "err_support_report_failed"))
								state.SupportReportError.Set(true)
								return
							}
							state.SupportReportError.Set(false)
							state.SupportReportPreview.Set(txt)
						})
					}()
				}).Children(func() {
					ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
				})
			})
			exportLabel := v050Label(lang, "support_report_export")
			ui.Row().Style(styleGhostPillBtn).Label(exportLabel).OnClick(func() {
				if state.OnExportSupportReport == nil {
					return
				}
				go func() {
					txt, outPath, err := state.OnExportSupportReport()
					ctx.Post(func() {
						if err != nil {
							state.SupportReportStatus.Set(v050Label(state.Lang.Get(), "err_support_report_failed"))
							state.SupportReportError.Set(true)
							return
						}
						state.SupportReportError.Set(false)
						state.SupportReportPreview.Set(txt)
						state.SupportReportStatus.Set(v050Label(state.Lang.Get(), "support_report_exported") + outPath)
					})
				}()
			}).Children(func() {
				ui.Text(exportLabel).Style(s.FontSize(13), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
			})
		})
		ui.Dynamic(func() {
			if state.SupportReportStatus == nil {
				return
			}
			msg := strings.TrimSpace(state.SupportReportStatus.Get())
			if msg == "" {
				return
			}
			col := tokStatusOKFg
			if state.SupportReportError != nil && state.SupportReportError.Get() {
				col = tokStatusDangerFg
			}
			ui.Text(msg).Style(s.FontSize(12), s.TextColor(col))
		})
		ui.Dynamic(func() {
			if state.SupportReportPreview == nil {
				return
			}
			preview := strings.TrimSpace(state.SupportReportPreview.Get())
			if preview == "" {
				return
			}
			ui.Box().Style(
				s.Width(s.Fill),
				s.Padding(s.Pad(10, 12)),
				s.Radius(10),
				s.Background(tokSurfaceSubtle),
				s.BorderWidth(1),
				s.BorderColor(tokBorder),
			).Children(func() {
				ui.Text(preview).Style(s.FontSize(11), s.TextColor(tokInkSecondary))
			})
		})
	})
}

func renderExecutionSafetyCard(state *SettingsState) {
	ui.Column().Style(styleCard, s.Padding(s.Pad(14, 18)), s.Gap(10)).Children(func() {
		ui.Dynamic(func() {
			curLang := state.Lang.Get()
			v76 := v076For(curLang)

			headerIcon := iconZap
			headerBg := tokAccentSoft
			headerFg := tokAccentInk
			if buildflags.DisableControlledExecution {
				headerIcon = iconShield
				headerBg = tokStatusOKBg
				headerFg = tokStatusOKFg
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				renderIconTile(headerIcon, headerBg, headerFg)
				ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
					ui.Text(v76.ExecCardTitle).Style(styleBodyLabel)
					ui.Text(v76.ExecCardDesc).Style(styleMutedCaption)
				})
			})

			if buildflags.DisableControlledExecution {
				ui.Row().Style(
					s.Width(s.Fill), s.Padding(s.Pad(10, 12)), s.Radius(10),
					s.Background(tokAccentSoft), s.BorderWidth(1), s.BorderColor(tokBorder),
					s.Gap(8), s.Align(s.Center),
				).Children(func() {
					ui.Icon(iconInfo).Style(s.Width(15), s.Height(15), s.TextColor(tokAccentInk), s.NoShrink(true))
					ui.Text(v76.ExecMASReadOnlyNote).Style(s.FontSize(12.5), s.TextColor(tokInkPrimary), s.Grow(1), s.MinWidth(0))
				})
				return
			}

			v78 := v078For(curLang)
			curMode := config.ExecutionModeAuto
			if state.ExecStartupMode != nil {
				if m := state.ExecStartupMode.Get(); m != "" {
					curMode = m
				}
			}
			curTier := config.ApprovalPolicyRelaxedSafe
			if state.ExecApprovalTier != nil {
				if t := state.ExecApprovalTier.Get(); t != "" {
					curTier = t
				}
			} else if curMode == config.ExecutionModeApproval {
				curTier = config.ApprovalPolicyStandard
			}
			curFullAuto := curMode != config.ExecutionModeReadOnly && curTier == config.ApprovalPolicyFullAuto
			confirmingFullAuto := state.ConfirmingFullAuto != nil && state.ConfirmingFullAuto.Get()

			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Text(v76.ExecModeLabel).Style(styleBodySub)
				type execCardOption struct {
					ID       string
					Mode     config.ExecutionStartupMode
					Title    string
					Desc     string
					Selected bool
					FullAuto bool
				}
				modeOptions := []execCardOption{
					{ID: "full_auto", Mode: config.ExecutionModeAuto, Title: v78.ModeBadgeFullAuto, Desc: v78.SafetySummaryFullAuto, Selected: curFullAuto, FullAuto: true},
					{ID: "auto", Mode: config.ExecutionModeAuto, Title: v76.ExecModeAuto, Desc: v76.ExecModeAutoDesc, Selected: curMode == config.ExecutionModeAuto && !curFullAuto},
					{ID: "approval", Mode: config.ExecutionModeApproval, Title: v76.ExecModeApproval, Desc: v76.ExecModeApprovalDesc, Selected: curMode == config.ExecutionModeApproval && !curFullAuto},
					{ID: "readonly", Mode: config.ExecutionModeReadOnly, Title: v76.ExecModeReadOnly, Desc: v76.ExecModeReadOnlyDesc, Selected: curMode == config.ExecutionModeReadOnly},
				}
				ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Stretch)).Children(func() {
					for _, opt := range modeOptions {
						o := opt
						optStyle := s.Of(
							s.Grow(1),
							s.MinWidth(0),
							s.Padding(s.Pad(8, 10)),
							s.Radius(10),
							s.Gap(2),
							s.Align(s.Start),
							s.Cursor(s.CursorPointer),
							s.BorderWidth(1),
							motionState,
						)
						titleCol := tokInkPrimary
						titleWt := s.Medium
						descCol := tokInkSecondary
						if o.Selected {
							if o.FullAuto {
								spec := execModeBadgeVisual(curLang, true, string(config.ApprovalPolicyFullAuto))
								optStyle = s.Of(optStyle, s.Background(spec.bg), s.BorderColor(spec.border))
								titleCol = spec.fg
							} else {
								optStyle = s.Of(optStyle, s.Background(tokAccentSoft), s.BorderColor(tokAccent))
								titleCol = tokAccentInk
							}
							titleWt = s.Semibold
							descCol = tokInkSecondary
						} else {
							optStyle = s.Of(optStyle, s.Background(tokSurface), s.BorderColor(tokBorder), s.Hover(s.Background(tokSurfaceHover)))
						}
						ui.Column().Style(optStyle).Label(o.Title).OnClick(func() {
							if o.FullAuto {
								if curFullAuto {
									return
								}
								state.fullAutoGesture.reset()
								if state.ConfirmingFullAuto != nil {
									state.ConfirmingFullAuto.Set(true)
								}
								return
							}
							if state.ConfirmingFullAuto != nil {
								state.ConfirmingFullAuto.Set(false)
							}
							state.fullAutoGesture.reset()
							nextMode := o.Mode
							nextTier := curTier
							switch nextMode {
							case config.ExecutionModeAuto:
								nextTier = config.ApprovalPolicyRelaxedSafe
							case config.ExecutionModeApproval:
								if curMode != config.ExecutionModeApproval || curTier == config.ApprovalPolicyFullAuto || curTier == config.ApprovalPolicyRelaxedSafe {
									nextTier = config.ApprovalPolicyStandard
								}
							}
							if state.ExecStartupMode != nil {
								state.ExecStartupMode.Set(nextMode)
							}
							if nextMode == config.ExecutionModeAuto || nextMode == config.ExecutionModeApproval {
								if state.ExecApprovalTier != nil {
									state.ExecApprovalTier.Set(nextTier)
								}
							}
							if state.OnApplyExecSettings != nil {
								state.OnApplyExecSettings(nextMode, nextTier)
							}
						}).Children(func() {
							ui.Text(o.Title).Style(s.FontSize(13), s.FontWeight(titleWt), s.TextColor(titleCol))
							ui.Text(o.Desc).Style(s.FontSize(12), s.TextColor(descCol), s.MaxLines(4))
						})
					}
				})
				if confirmingFullAuto {
					renderFullAutoConfirmBanner(curLang, ActiveRadiusSpec(), &state.fullAutoGesture, func() {
						if state.ConfirmingFullAuto != nil {
							state.ConfirmingFullAuto.Set(false)
						}
					}, func() {
						if state.ConfirmingFullAuto != nil {
							state.ConfirmingFullAuto.Set(false)
						}
						if state.ExecStartupMode != nil {
							state.ExecStartupMode.Set(config.ExecutionModeAuto)
						}
						if state.ExecApprovalTier != nil {
							state.ExecApprovalTier.Set(config.ApprovalPolicyFullAuto)
						}
						if state.OnApplyExecSettings != nil {
							state.OnApplyExecSettings(config.ExecutionModeAuto, config.ApprovalPolicyFullAuto)
						}
					})
				}
			})

			if curMode != config.ExecutionModeReadOnly {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
					ui.Text(v76.ApprovalTierLabel).Style(styleBodySub)
					ui.Spacer()
					tierOptions := []struct{ Value, Label string }{
						{string(config.ApprovalPolicyFullAuto), v78.ModeBadgeFullAuto},
						{string(config.ApprovalPolicyRelaxedSafe), v76.TierRelaxedSafe},
						{string(config.ApprovalPolicyStandard), v76.TierStandard},
						{string(config.ApprovalPolicyStrict), v76.TierStrict},
					}
					renderCompactSegmentedControl(tierOptions, string(curTier), func(val string) {
						nextTier := config.ApprovalPolicyTier(val)
						if nextTier == config.ApprovalPolicyFullAuto {
							if curFullAuto {
								return
							}
							state.fullAutoGesture.reset()
							if state.ConfirmingFullAuto != nil {
								state.ConfirmingFullAuto.Set(true)
							}
							return
						}
						if state.ConfirmingFullAuto != nil {
							state.ConfirmingFullAuto.Set(false)
						}
						state.fullAutoGesture.reset()
						if state.ExecApprovalTier != nil {
							state.ExecApprovalTier.Set(nextTier)
						}
						if state.OnApplyExecSettings != nil {
							state.OnApplyExecSettings(curMode, nextTier)
						}
					})
				})

				curTakeover := "coexist"
				if state.MouseTakeoverMode != nil {
					if m := strings.ToLower(strings.TrimSpace(state.MouseTakeoverMode.Get())); m == "strict" || m == "coexist" {
						curTakeover = m
					}
				}
				takeoverDesc := v78.MouseTakeoverCoexistDesc
				if curTakeover == "strict" {
					takeoverDesc = v78.MouseTakeoverStrictDesc
				}
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Wrap(true)).Children(func() {
						ui.Text(v78.SettingsMouseTakeoverTitle).Style(styleBodySub)
						ui.Spacer()
						takeoverOpts := []struct{ Value, Label string }{
							{"coexist", v78.MouseTakeoverCoexist},
							{"strict", v78.MouseTakeoverStrict},
						}
						renderCompactSegmentedControl(takeoverOpts, curTakeover, func(val string) {
							if val != "strict" {
								val = "coexist"
							}
							if state.MouseTakeoverMode != nil {
								state.MouseTakeoverMode.Set(val)
							}
							if state.OnMouseTakeoverModeChange != nil {
								state.OnMouseTakeoverModeChange(val)
							}
						})
					})
					ui.Text(takeoverDesc).Style(s.FontSize(11.5), s.TextColor(tokInkMuted))
				})
			}

			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(iconShield).Style(s.Width(14), s.Height(14), s.TextColor(tokStatusOKFg), s.NoShrink(true))
				ui.Text(v76.ExecHardFloorNote).Style(s.FontSize(11.5), s.TextColor(tokInkMuted), s.Grow(1), s.MinWidth(0))
			})

			if state.ExecPermNeeded != nil {
				if rawNeed := strings.ToLower(strings.TrimSpace(state.ExecPermNeeded.Get())); rawNeed != "" {
					showAccess := strings.Contains(rawNeed, "access")
					showInput := strings.Contains(rawNeed, "input")
					if !showAccess && !showInput {
						showAccess = true
						showInput = true
					}
					permDesc := v76.PermNeededBothDesc
					if showAccess && !showInput {
						permDesc = v76.PermNeededAccessibilityDesc
					} else if showInput && !showAccess {
						permDesc = v76.PermNeededInputMonDesc
					}
					ui.Column().Style(
						s.Width(s.Fill), s.Padding(s.Pad(10, 12)), s.Radius(10),
						s.Background(tokStatusWarnBg), s.BorderWidth(1),
						s.BorderColor(s.LightDark(s.Hex("#FCD34D"), s.RGBA(251, 191, 36, 0.35))),
						s.Gap(8),
					).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Start), s.Gap(8)).Children(func() {
							ui.Icon(iconInfo).Style(s.Width(15), s.Height(15), s.TextColor(tokStatusWarnFg), s.NoShrink(true))
							ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
								ui.Text(v76.PermNeededBannerTitle).Style(s.FontSize(12.5), s.FontWeight(s.Semibold), s.TextColor(tokStatusWarnFg))
								ui.Text(permDesc).Style(s.FontSize(12), s.TextColor(tokStatusWarnFg))
							})
						})
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
							if showAccess {
								ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(v76.OpenAccessibilityBtn).OnClick(func() {
									if state.OnOpenExecPermSettings != nil {
										state.OnOpenExecPermSettings("accessibility")
									}
								}).Children(func() {
									ui.Icon(iconExternalLink).Style(s.Width(12), s.Height(12), s.TextColor(tokInkSecondary))
									ui.Text(v76.OpenAccessibilityBtn).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
								})
							}
							if showInput {
								ui.Row().Style(styleGhostPillBtn, s.NoShrink(true)).Label(v76.OpenInputMonBtn).OnClick(func() {
									if state.OnOpenExecPermSettings != nil {
										state.OnOpenExecPermSettings("input_monitoring")
									}
								}).Children(func() {
									ui.Icon(iconExternalLink).Style(s.Width(12), s.Height(12), s.TextColor(tokInkSecondary))
									ui.Text(v76.OpenInputMonBtn).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
								})
							}
							ui.Row().Style(stylePrimaryPillBtn, s.NoShrink(true)).Label(v76.RetryExecBtn).OnClick(func() {
								if state.OnRetryEnableExec != nil {
									state.OnRetryEnableExec()
								}
							}).Children(func() {
								ui.Icon(iconRefresh).Style(s.Width(12), s.Height(12), s.TextColor(tokOnPrimary))
								ui.Text(v76.RetryExecBtn).Style(s.FontSize(12.5), s.FontWeight(s.Medium), s.TextColor(tokOnPrimary), s.NoWrap(true))
							})
						})
					})
				}
			}
		})
	})
}

func renderPracticeReplayTab(state *SettingsState, lang Language, c Copy) {
	ui.Text(c.NavPracticeReplay).Style(stylePageTitle)

	var completed []string
	if state.CompletedSandboxes != nil {
		if ptr := state.CompletedSandboxes.Get(); ptr != nil {
			completed = *ptr
		}
	}

	// Built-in Practice Sandboxes Card
	ui.Column().Style(styleCard).Children(func() {
		all := tutor.AllSandboxes()
		for i, sb := range all {
			spec := sb
			title := sandboxDisplayTitle(spec, lang)
			passed := slices.Contains(completed, spec.ID)
			if i > 0 {
				renderGlacierDivider()
			}
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
				renderSheetThumb(spec, lang)
				ui.Column().Style(s.Gap(6), s.Grow(1), s.Align(s.Start)).Children(func() {
					ui.Text(title).Style(styleBodyLabel)
					renderStatusPill(func() string {
						if passed {
							return c.OnbSandboxPassed
						}
						return c.OnbSandboxPending
					}, func() statusTone {
						if passed {
							return toneOK
						}
						return toneNeutral
					})
				})
				ui.Row().Style(stylePrimaryPillBtn).Label(c.OnbRunSandboxBtn).OnClick(func() {
					if state.OnRunSandbox != nil {
						state.OnRunSandbox(spec.ID)
					}
				}).Children(func() {
					ui.Text(c.OnbRunSandboxBtn).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(tokOnPrimary), s.NoWrap(true))
				})
			})
		}
	})

	// Task Replay Card
	ui.Row().Style(styleCard, s.Align(s.Center)).Children(func() {
		renderFluentTile(icoNavPractice)
		ui.Text(c.SettingsReplayCardTitle).Style(styleBodyLabel)
		ui.Spacer()
		ui.Row().Style(styleGhostPillBtn).Label(c.SettingsOpenReplayBtn).OnClick(func() {
			if state.OnOpenReplay != nil {
				state.OnOpenReplay()
			}
		}).Children(func() {
			ui.Text(c.SettingsOpenReplayBtn).Style(s.FontSize(14), s.FontWeight(s.Medium), s.TextColor(tokInkPrimary), s.NoWrap(true))
		})
	})

	// Desktop Skills & Record a Skill Panel (M1 read-only compatible; runs identically in Direct, MAS Sandbox & MS Store)
	if state.Skills != nil {
		renderGlacierDivider()
		RenderSkillsPanel(state.Skills)
	}
}
