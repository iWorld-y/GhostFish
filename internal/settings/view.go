package settings

import (
	"fmt"
	"strings"

	cfg "ghostfish/internal/config"

	"github.com/egoist/mygo/ui"
)

// View 显示设置草稿；关闭时释放录入状态并恢复原快捷键。
func (a *Controller) View(c *ui.Context) {
	if !a.open {
		return
	}
	width, height := c.Size()
	a.modalOpen = true
	// 如果用户重新勾选了待关闭项，自动撤销清空确认态。
	if a.confirmingClear && len(a.ClearTargets()) == 0 {
		a.confirmingClear = false
		a.clearConfirmed = false
	}
	ui.Modal(c, &a.modalOpen, func() {
		ui.Column(c).Width(min(400, max(160, width-64))).MaxHeight(max(120, height-64)).Gap(12).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "设置").FontSize(18).Bold().Grow(1)
				ui.Button(c, "×").Label("关闭设置").OnClick(a.Close)
			})
			a.tabBar(c)
			ui.Divider(c)
			ui.Scroll(c).Shrink(1).Children(func() {
				ui.Column(c).FillWidth().Gap(12).Children(func() {
					if a.activeTab == TabPrivacy {
						a.privacySection(c)
					} else {
						a.generalSection(c)
					}
				})
			})
			if a.host.RestoreError() != "" {
				ui.Text(c, a.host.RestoreError()).FontSize(12).Wrap().TextColor(c.Theme().Danger)
			}
			if a.saving {
				ui.Text(c, "正在保存并核验密钥…").FontSize(12).TextColor(c.Theme().TextMuted)
			} else if a.errorText != "" {
				ui.Text(c, a.errorText).FontSize(12).Wrap().TextColor(c.Theme().Danger)
			}
			if a.confirmingClear {
				targets := strings.Join(a.ClearTargets(), "和")
				ui.Column(c).FillWidth().Gap(8).Children(func() {
					ui.Text(c, fmt.Sprintf("确认关闭%s并保存？将永久清空已保存的%s及临时文件，此操作无法恢复。", targets, targets)).
						FontSize(12).Wrap().TextColor(c.Theme().Danger)
					ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
						ui.Button(c, "返回修改").Disabled(a.saving).OnClick(a.CancelClearConfirmation)
						ui.PrimaryButton(c, "确认清空并保存").Disabled(a.saving).OnClick(a.StartConfirmClearAndSave)
					})
				})
			} else {
				ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
					ui.Button(c, "取消").Disabled(a.saving).OnClick(a.Close)
					ui.PrimaryButton(c, "保存").Disabled(a.saving).OnClick(a.StartSave)
				})
			}
		})
	})
	// Modal 自己会因 Escape 或点击背板关掉指针，界面之外的状态要在这里收尾。
	if !a.modalOpen && a.open {
		a.Close()
	}
}

func (a *Controller) tabBar(c *ui.Context) {
	theme := c.Theme()
	ui.Row(c).FillWidth().Padding(3).Gap(4).Radius(8).Background(theme.Surface).Children(func() {
		a.tabButton(c, TabGeneral, "常规", theme)
		a.tabButton(c, TabPrivacy, "隐私与安全", theme)
	})
}

func (a *Controller) tabButton(c *ui.Context, tab Tab, label string, theme *ui.Theme) {
	active := a.activeTab == tab
	btn := ui.ButtonBase(c.Key(tab)).Role(ui.RoleTab).Selected(active).
		Grow(1).MinWidth(0).Height(28).Radius(6).
		AlignItems(ui.Center).Justify(ui.Center).
		Disabled(a.saving).
		OnClick(func() { a.SelectTab(tab) })
	if active {
		btn.Background(theme.Background).BorderWidth(1).BorderColor(theme.Border)
	}
	btn.Children(func() {
		txt := ui.Text(c, label).FontSize(13).SingleLine()
		if active {
			txt.Bold().TextColor(theme.Text)
		} else {
			txt.TextColor(theme.TextMuted)
		}
	})
}

func (a *Controller) generalSection(c *ui.Context) {
	ui.Text(c, "不透明度范围").Bold()
	ui.Row(c).FillWidth().Gap(16).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(6).Children(func() {
			ui.Text(c, "下限")
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				input := ui.TextInput(c.Key("min"), &a.Min).Label("不透明度下限").Grow(1).MinWidth(0)
				if a.focus {
					input.Focus()
					a.focus = false
				}
				ui.Text(c, "%")
			})
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(6).Children(func() {
			ui.Text(c, "上限")
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				ui.TextInput(c.Key("max"), &a.Max).Label("不透明度上限").Grow(1).MinWidth(0)
				ui.Text(c, "%")
			})
		})
	})
	ui.Text(c, "快捷键").Bold()
	ui.Text(c, shortcutSharingHint).FontSize(12).Wrap().TextColor(c.Theme().TextMuted)
	for i, label := range cfg.ShortcutLabels {
		i, label := i, label
		a.shortcutRow(c, i, label, a.Draft.Shortcuts[i], !a.host.ShortcutAvailable(i), func(binding cfg.ShortcutBinding) {
			a.Draft.Shortcuts[i] = binding
		})
		ui.Divider(c)
	}
	ui.Text(c, "窗口拖动修饰键").Bold()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Checkbox(c, &a.Draft.DragModifiers.Command, "Command").Label("拖动修饰键 Command")
		ui.Checkbox(c, &a.Draft.DragModifiers.Control, "Control").Label("拖动修饰键 Control")
		ui.Checkbox(c, &a.Draft.DragModifiers.Option, "Option").Label("拖动修饰键 Option")
		ui.Checkbox(c, &a.Draft.DragModifiers.Shift, "Shift").Label("拖动修饰键 Shift")
	})
}

func (a *Controller) shortcutRow(c *ui.Context, index int, label string, current cfg.ShortcutBinding, unavailable bool, onCaptured func(cfg.ShortcutBinding)) {
	ui.Row(c.Key(index)).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Text(c, label).Grow(1)
		if unavailable && a.recording < 0 {
			ui.Text(c, "不可用").TextColor(c.Theme().Danger)
		}
		text := current.Display()
		if a.recording == index {
			text = "请按快捷键"
		}
		button := ui.Button(c, text).Label(label + "快捷键").MinWidth(110).
			OnClick(func() { a.BeginRecording(index) }).HandleInput(func(event ui.InputEvent) bool {
			if a.recording != index || event.Kind != ui.InputKeyDown {
				return false
			}
			if event.Key == ui.KeyEscape {
				a.EndRecording()
				return true
			}
			binding, ok := shortcutFromInput(event)
			if !ok {
				a.errorText = "请选择受支持的主键和 ⌘、Control 或 Option 修饰键"
				return true
			}
			onCaptured(binding)
			a.errorText = ""
			a.EndRecording()
			return true
		})
		if a.recording == index && a.recordingFocus {
			button.Focus()
			a.recordingFocus = false
		}
	})
}

func (a *Controller) privacySection(c *ui.Context) {
	ui.Checkbox(c, &a.Draft.AppLockEnabled, "启用应用锁").Label("启用应用锁")
	switch {
	case !a.originalAppLockEnabled && a.Draft.AppLockEnabled:
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.TextInput(c.Key("lock-new"), &a.AppLockNewPassword).Label("独立密码").Placeholder("输入独立密码").Password()
			ui.TextInput(c.Key("lock-confirm"), &a.AppLockConfirmPassword).Label("确认密码").Placeholder("再次输入独立密码").Password()
		})
	case a.originalAppLockEnabled && a.Draft.AppLockEnabled:
		if !a.changingPassword {
			ui.Row(c).FillWidth().Children(func() {
				ui.Button(c, "修改密码").Label("修改应用锁密码").OnClick(a.StartChangePassword)
			})
		} else {
			ui.Column(c).FillWidth().Gap(6).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
					ui.Text(c, "修改独立密码").Grow(1)
					ui.Button(c, "取消修改").OnClick(a.CancelChangePassword)
				})
				ui.TextInput(c.Key("lock-old"), &a.AppLockOldPassword).Label("原密码").Placeholder("输入原密码").Password()
				ui.TextInput(c.Key("lock-new"), &a.AppLockNewPassword).Label("新密码").Placeholder("输入新密码").Password()
				ui.TextInput(c.Key("lock-confirm"), &a.AppLockConfirmPassword).Label("确认新密码").Placeholder("再次输入新密码").Password()
			})
		}
	case a.originalAppLockEnabled && !a.Draft.AppLockEnabled:
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.TextInput(c.Key("lock-disable-old"), &a.AppLockOldPassword).Label("原密码").Placeholder("输入原密码以关闭应用锁").Password()
		})
	}
	quickLock := a.Draft.EffectiveQuickLockShortcut()
	unavailable := a.originalAppLockEnabled && !a.host.ShortcutAvailable(cfg.ShortcutQuickLock)
	a.shortcutRow(c, cfg.ShortcutQuickLock, cfg.QuickLockShortcutLabel, quickLock, unavailable, func(binding cfg.ShortcutBinding) {
		a.Draft.QuickLockShortcut = binding
	})
	if quickLock.IsLogoutConflictShortcut() {
		ui.Text(c, quickLockLogoutHint).FontSize(12).Wrap().TextColor(c.Theme().Danger)
	}
	ui.Text(c, appLockScopeHint).FontSize(12).Wrap().TextColor(c.Theme().TextMuted)

	ui.Divider(c)
	pendingHist, pendingBook := a.pendingCleanup()
	ui.Column(c).FillWidth().Gap(4).Children(func() {
		ui.Checkbox(c, &a.Draft.HistoryEnabled, "历史记录").Label("历史记录").Disabled(pendingHist)
		ui.Checkbox(c, &a.Draft.BookmarksEnabled, "收藏夹").Label("收藏夹").Disabled(pendingBook)
	})
	if pendingHist || pendingBook {
		var names []string
		if pendingHist {
			names = append(names, "历史记录")
		}
		if pendingBook {
			names = append(names, "收藏夹")
		}
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Text(c, fmt.Sprintf("%s上次清空尚未完成，旧数据已隔离。完成重试清理前无法重新开启该功能。", strings.Join(names, "和"))).
				FontSize(12).Wrap().TextColor(c.Theme().Danger)
			ui.Row(c).FillWidth().Children(func() {
				ui.Button(c, "重试清理").OnClick(func() { _ = a.RetryPendingCleanup() })
			})
		})
	}
	ui.Text(c, libraryPrivacyHint).FontSize(12).Wrap().TextColor(c.Theme().TextMuted)
}

// shortcutSharingHint 说明 macOS 的快捷键是跨应用共享的，注册成功不代表一定收到按键。
const shortcutSharingHint = "快捷键可能与其他应用共享，或被系统、其他应用拦截；注册成功也不代表本应用一定能收到按键。若按键被拦截，可能无法用快捷键恢复穿透或隐藏，建议选择不会被占用的组合。"

// quickLockLogoutHint 提醒用户选用 ⌘⇧Q 时与 macOS 系统注销确认冲突。
const quickLockLogoutHint = "提示：⌘ ⇧ Q 在 macOS 中默认为系统注销确认快捷键，可能触发系统注销提示或被系统拦截导致应用收不到按键；可点击上方按钮改用其他组合。"

// appLockScopeHint 说明应用锁默认键、重置后果和实际保护边界。
const appLockScopeHint = "快速锁定默认使用 ⌘ ⇧ 1，仅在启用应用锁时注册。忘记独立密码后，仅能通过清空全部历史记录与收藏夹来重置应用锁。应用锁用于限制访问本应用并保护本地加密记录，不加密网页缓存、Cookie、进程内网页内容或系统备份。"

// libraryPrivacyHint 说明历史记录与收藏夹的删除范围、不可恢复提示与清理重试规则。
const libraryPrivacyHint = "历史记录（最多保留 500 条）与收藏夹默认关闭，独立启停且始终加密保存，不开启应用锁也可使用。关闭任一项并确认保存后，将永久清空对应类别的全部本地记录与临时文件且无法恢复；仅关闭一项不会影响另一项。若清理失败，应用会隔离旧数据并在重试清理完成前禁止重新开启。"

func shortcutFromInput(event ui.InputEvent) (cfg.ShortcutBinding, bool) {
	key := event.PhysicalKey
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
