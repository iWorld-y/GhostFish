package settings

import (
	"fmt"
	"strings"

	cfg "ghostfish/internal/config"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type appLockFormMode int

const (
	appLockFormNone appLockFormMode = iota
	appLockFormEnable
	appLockFormChangeButton
	appLockFormChangeInputs
	appLockFormDisable
)

// View 显示设置草稿；关闭时释放录入状态并恢复原快捷键。
func (a *Controller) View() {
	a.ensureSignals()
	c := ui.Current()
	size := c.Size()

	// Dialog 因 Escape 或点击背板关闭时同步释放录入状态并恢复原快捷键与窗口状态。
	ui.Watch(a.openSig.Get, func(open, prev bool) {
		if !open && prev && a.open {
			a.Close()
		}
	})

	ui.Dialog(a.openSig, func(panel ui.Element) {
		panel.Style(s.MinWidth(0))
		ui.Column().Style(
			s.Width(func() float32 { return min(400, max(160, size.Get().Width-64)) }),
			s.MaxHeight(func() float32 { return max(120, size.Get().Height-64) }),
			s.Gap(12),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
				ui.Text("设置").Style(s.FontSize(18), s.FontWeight(s.Bold), s.Grow(1))
				ui.Button("×").Label("关闭设置").OnClick(a.Close)
			})
			a.tabBar()
			ui.Divider()
			ui.ScrollView().Style(s.Shrink(1)).Children(func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
					ui.DynamicOn(a.activeTabSig.Get, func(tab Tab) {
						if tab == TabPrivacy {
							a.privacySection()
						} else {
							a.generalSection()
						}
					})
				})
			})
			ui.Show(func() bool { return a.restoreErrSig.Get() != "" }, func() {
				ui.Text(a.restoreErrSig).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.Show(a.savingSig, func() {
				ui.Text("正在保存并核验密钥…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
			}, func() {
				ui.Show(func() bool { return a.errorSig.Get() != "" }, func() {
					ui.Text(a.errorSig).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})
			ui.Show(a.confirmingClearSig, func() {
				ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.Text(func() string {
						targets := a.clearTargetsSig.Get()
						return fmt.Sprintf("确认关闭%s并保存？将永久清空已保存的%s及临时文件，此操作无法恢复。", targets, targets)
					}).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
						ui.Button("返回修改").Disabled(a.savingSig).OnClick(a.CancelClearConfirmation)
						ui.PrimaryButton("确认清空并保存").Disabled(a.savingSig).OnClick(a.StartConfirmClearAndSave)
					})
				})
			}, func() {
				ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
					ui.Button("取消").Disabled(a.savingSig).OnClick(a.Close)
					ui.PrimaryButton("保存").Disabled(a.savingSig).OnClick(a.StartSave)
				})
			})
		})
	})
}

func (a *Controller) tabBar() {
	ui.Row().Style(s.Width(s.Fill), s.Padding(3), s.Gap(4), s.Radius(8), s.Background(s.Palette.Surface)).Children(func() {
		a.tabButton(TabGeneral, "常规")
		a.tabButton(TabPrivacy, "隐私与安全")
	})
}

func (a *Controller) tabButton(tab Tab, label string) {
	isActive := func() bool { return a.activeTabSig.Get() == tab }
	ui.ButtonBase().Key(tab).Role(ui.RoleTab).Selected(isActive).
		Disabled(a.savingSig).
		OnClick(func() { a.SelectTab(tab) }).
		Style(
			s.Grow(1),
			s.MinWidth(0),
			s.Height(28),
			s.Radius(6),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Background(s.Transparent),
			s.Checked(
				s.Background(s.Palette.Background),
				s.BorderWidth(1),
				s.BorderColor(s.Palette.Border),
			),
		).
		Children(func() {
			ui.Text(label).Style(
				s.FontSize(13),
				s.SingleLine(true),
				s.Dynamic(func() s.Attr {
					if isActive() {
						return s.Of(s.FontWeight(s.Bold), s.TextColor(s.Palette.Text))
					}
					return s.TextColor(s.Palette.TextMuted)
				}),
			)
		})
}

func (a *Controller) generalSection() {
	ui.Text("不透明度范围").Style(s.FontWeight(s.Bold))
	ui.Row().Style(s.Width(s.Fill), s.Gap(16)).Children(func() {
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
			ui.Text("下限")
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				el := ui.TextInput(a.minSig).
					OnChange(func() {
						a.Min = a.minSig.Peek()
					}).
					Key("min").
					Label("不透明度下限").
					Style(s.Grow(1), s.MinWidth(0))
				if a.focus {
					el.AutoFocus()
					a.focus = false
				}
				ui.Text("%")
			})
		})
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(6)).Children(func() {
			ui.Text("上限")
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.TextInput(a.maxSig).
					OnChange(func() {
						a.Max = a.maxSig.Peek()
					}).
					Key("max").
					Label("不透明度上限").
					Style(s.Grow(1), s.MinWidth(0))
				ui.Text("%")
			})
		})
	})
	ui.Text("快捷键").Style(s.FontWeight(s.Bold))
	ui.Text(shortcutSharingHint).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	for i, label := range cfg.ShortcutLabels {
		idx := i
		a.shortcutRow(idx, label, a.shortcutsSig[idx], func() bool {
			return !a.shortcutAvailSig[idx].Get()
		}, func(binding cfg.ShortcutBinding) {
			a.Draft.Shortcuts[idx] = binding
			a.SyncUI()
		})
		ui.Divider()
	}
	ui.Text("窗口拖动修饰键").Style(s.FontWeight(s.Bold))
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Checkbox(a.dragCmdSig, "Command").Label("拖动修饰键 Command").OnChange(func() {
			a.Draft.DragModifiers.Command = a.dragCmdSig.Peek()
		})
		ui.Checkbox(a.dragCtrlSig, "Control").Label("拖动修饰键 Control").OnChange(func() {
			a.Draft.DragModifiers.Control = a.dragCtrlSig.Peek()
		})
		ui.Checkbox(a.dragOptSig, "Option").Label("拖动修饰键 Option").OnChange(func() {
			a.Draft.DragModifiers.Option = a.dragOptSig.Peek()
		})
		ui.Checkbox(a.dragShiftSig, "Shift").Label("拖动修饰键 Shift").OnChange(func() {
			a.Draft.DragModifiers.Shift = a.dragShiftSig.Peek()
		})
	})
}

func (a *Controller) shortcutRow(index int, label string, bindingSig *ui.Signal[cfg.ShortcutBinding], unavailable func() bool, onCaptured func(cfg.ShortcutBinding)) {
	ui.Row().Key(index).Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
		ui.Text(label).Style(s.Grow(1))
		ui.Show(func() bool {
			return unavailable() && a.recordingSig.Get() < 0
		}, func() {
			ui.Text("不可用").Style(s.TextColor(s.Palette.Danger))
		})
		button := ui.Button(func() string {
			if a.recordingSig.Get() == index {
				return "请按快捷键"
			}
			return bindingSig.Get().Display()
		}).Label(label + "快捷键").
			OnClick(func() { a.BeginRecording(index) }).
			OnKey(func(event ui.KeyEvent) bool {
				if a.recording != index {
					return false
				}
				if event.Key == ui.KeyEscape {
					a.EndRecording()
					return true
				}
				binding, ok := shortcutFromInput(event)
				if !ok {
					a.errorText = "请选择受支持的主键和 ⌘、Control 或 Option 修饰键"
					a.SyncUI()
					return true
				}
				onCaptured(binding)
				a.errorText = ""
				a.EndRecording()
				return true
			}).
			Style(s.MinWidth(110))
		ui.Watch(func() uint64 {
			seq := a.recordingFocusSeqSig.Get()
			if a.recordingSig.Get() != index {
				return 0
			}
			return seq
		}, func(seq, prev uint64) {
			if seq != 0 && seq != prev {
				button.Focus()
			}
		})
	})
}

func (a *Controller) privacySection() {
	ui.Checkbox(a.appLockEnabledSig, "启用应用锁").Label("启用应用锁").OnChange(func() {
		a.Draft.AppLockEnabled = a.appLockEnabledSig.Peek()
	})
	ui.DynamicOn(func() appLockFormMode {
		orig := a.origAppLockSig.Get()
		enabled := a.appLockEnabledSig.Get()
		changing := a.changingPasswordSig.Get()
		switch {
		case !orig && enabled:
			return appLockFormEnable
		case orig && enabled && !changing:
			return appLockFormChangeButton
		case orig && enabled && changing:
			return appLockFormChangeInputs
		case orig && !enabled:
			return appLockFormDisable
		default:
			return appLockFormNone
		}
	}, func(mode appLockFormMode) {
		switch mode {
		case appLockFormEnable:
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.TextInput(a.newPwSig).Placeholder("输入独立密码").Password(true).OnChange(func() {
					a.AppLockNewPassword = a.newPwSig.Peek()
				}).Key("lock-new").Label("独立密码")
				ui.TextInput(a.confirmPwSig).Placeholder("再次输入独立密码").Password(true).OnChange(func() {
					a.AppLockConfirmPassword = a.confirmPwSig.Peek()
				}).Key("lock-confirm").Label("确认密码")
			})
		case appLockFormChangeButton:
			ui.Row().Style(s.Width(s.Fill)).Children(func() {
				ui.Button("修改密码").Label("修改应用锁密码").OnClick(a.StartChangePassword)
			})
		case appLockFormChangeInputs:
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
					ui.Text("修改独立密码").Style(s.Grow(1))
					ui.Button("取消修改").OnClick(a.CancelChangePassword)
				})
				ui.TextInput(a.oldPwSig).Placeholder("输入原密码").Password(true).OnChange(func() {
					a.AppLockOldPassword = a.oldPwSig.Peek()
				}).Key("lock-old").Label("原密码")
				ui.TextInput(a.newPwSig).Placeholder("输入新密码").Password(true).OnChange(func() {
					a.AppLockNewPassword = a.newPwSig.Peek()
				}).Key("lock-new").Label("新密码")
				ui.TextInput(a.confirmPwSig).Placeholder("再次输入新密码").Password(true).OnChange(func() {
					a.AppLockConfirmPassword = a.confirmPwSig.Peek()
				}).Key("lock-confirm").Label("确认新密码")
			})
		case appLockFormDisable:
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.TextInput(a.oldPwSig).Placeholder("输入原密码以关闭应用锁").Password(true).OnChange(func() {
					a.AppLockOldPassword = a.oldPwSig.Peek()
				}).Key("lock-disable-old").Label("原密码")
			})
		}
	})

	a.shortcutRow(cfg.ShortcutQuickLock, cfg.QuickLockShortcutLabel, a.quickLockSig, func() bool {
		return a.origAppLockSig.Get() && !a.shortcutAvailSig[cfg.ShortcutQuickLock].Get()
	}, func(binding cfg.ShortcutBinding) {
		a.Draft.QuickLockShortcut = binding
		a.SyncUI()
	})
	ui.Show(func() bool {
		return a.quickLockSig.Get().IsLogoutConflictShortcut()
	}, func() {
		ui.Text(quickLockLogoutHint).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
	})
	ui.Text(appLockScopeHint).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))

	ui.Divider()
	ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
		ui.Checkbox(a.historyEnabledSig, "历史记录").Label("历史记录").Disabled(a.pendingHistSig).OnChange(func() {
			a.Draft.HistoryEnabled = a.historyEnabledSig.Peek()
			a.SyncUI()
		})
		ui.Checkbox(a.bookmarksEnabledSig, "收藏夹").Label("收藏夹").Disabled(a.pendingBookSig).OnChange(func() {
			a.Draft.BookmarksEnabled = a.bookmarksEnabledSig.Peek()
			a.SyncUI()
		})
	})
	ui.Show(func() bool {
		return a.pendingHistSig.Get() || a.pendingBookSig.Get()
	}, func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
			ui.Text(func() string {
				var names []string
				if a.pendingHistSig.Get() {
					names = append(names, "历史记录")
				}
				if a.pendingBookSig.Get() {
					names = append(names, "收藏夹")
				}
				return fmt.Sprintf("%s上次清空尚未完成，旧数据已隔离。完成重试清理前无法重新开启该功能。", strings.Join(names, "和"))
			}).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			ui.Row().Style(s.Width(s.Fill)).Children(func() {
				ui.Button("重试清理").OnClick(func() { _ = a.RetryPendingCleanup() })
			})
		})
	})
	ui.Text(libraryPrivacyHint).Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
}

// shortcutSharingHint 说明 macOS 的快捷键是跨应用共享的，注册成功不代表一定收到按键。
const shortcutSharingHint = "快捷键可能与其他应用共享，或被系统、其他应用拦截；注册成功也不代表本应用一定能收到按键。若按键被拦截，可能无法用快捷键恢复穿透或隐藏，建议选择不会被占用的组合。"

// quickLockLogoutHint 提醒用户选用 ⌘⇧Q 时与 macOS 系统注销确认冲突。
const quickLockLogoutHint = "提示：⌘ ⇧ Q 在 macOS 中默认为系统注销确认快捷键，可能触发系统注销提示或被系统拦截导致应用收不到按键；可点击上方按钮改用其他组合。"

// appLockScopeHint 说明应用锁默认键、重置后果和实际保护边界。
const appLockScopeHint = "快速锁定默认使用 ⌘ ⇧ 1，仅在启用应用锁时注册。忘记独立密码后，仅能通过清空全部历史记录与收藏夹来重置应用锁。应用锁用于限制访问本应用并保护本地加密记录，不加密网页缓存、Cookie、进程内网页内容或系统备份。"

// libraryPrivacyHint 说明历史记录与收藏夹的删除范围、不可恢复提示与清理重试规则。
const libraryPrivacyHint = "历史记录（最多保留 500 条）与收藏夹默认关闭，独立启停且始终加密保存，不开启应用锁也可使用。关闭任一项并确认保存后，将永久清空对应类别的全部本地记录与临时文件且无法恢复；仅关闭一项不会影响另一项。若清理失败，应用会隔离旧数据并在重试清理完成前禁止重新开启。"

func shortcutFromInput(event ui.KeyEvent) (cfg.ShortcutBinding, bool) {
	key := event.Physical
	if key == ui.KeyUnknown {
		key = event.Key
	}
	name, ok := inputKeyNames[key]
	binding := cfg.ShortcutBinding{Key: name, Command: event.Mods&ui.Super != 0, Control: event.Mods&ui.Ctrl != 0, Alt: event.Mods&ui.Alt != 0, Shift: event.Mods&ui.Shift != 0}
	return binding, ok && (binding.Command || binding.Control || binding.Alt)
}

var inputKeyNames = func() map[ui.Key]string {
	keys := map[ui.Key]string{ui.KeyMinus: "-", ui.KeyEqual: "=", ui.KeySpace: "Space"}
	letters := []ui.Key{ui.KeyA, ui.KeyB, ui.KeyC, ui.KeyD, ui.KeyE, ui.KeyF, ui.KeyG, ui.KeyH, ui.KeyI, ui.KeyJ, ui.KeyK, ui.KeyL, ui.KeyM, ui.KeyN, ui.KeyO, ui.KeyP, ui.KeyQ, ui.KeyR, ui.KeyS, ui.KeyT, ui.KeyU, ui.KeyV, ui.KeyW, ui.KeyX, ui.KeyY, ui.KeyZ}
	for i, key := range letters {
		keys[key] = string(rune('A' + i))
	}
	digits := []ui.Key{ui.Key0, ui.Key1, ui.Key2, ui.Key3, ui.Key4, ui.Key5, ui.Key6, ui.Key7, ui.Key8, ui.Key9}
	for i, key := range digits {
		keys[key] = fmt.Sprint(i)
	}
	functions := []ui.Key{ui.KeyF1, ui.KeyF2, ui.KeyF3, ui.KeyF4, ui.KeyF5, ui.KeyF6, ui.KeyF7, ui.KeyF8, ui.KeyF9, ui.KeyF10, ui.KeyF11, ui.KeyF12}
	for i, key := range functions {
		keys[key] = fmt.Sprintf("F%d", i+1)
	}
	return keys
}()
