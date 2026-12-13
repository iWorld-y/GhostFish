package app

import (
	"sync"

	"ghostfish/assets"
	"ghostfish/internal/applock"

	"github.com/egoist/mygo/ui"
)

var (
	unlockIconOnce sync.Once
	unlockIconSrc  ui.ImageSource
)

func unlockAppIcon() ui.ImageSource {
	unlockIconOnce.Do(func() {
		src, err := ui.DecodeImage(assets.AppIcon)
		if err == nil {
			unlockIconSrc = src
		}
	})
	return unlockIconSrc
}

// unlockLightTheme 构造强制白底的浅色主题，确保系统深色模式下解锁页依然保持纯白背景与蓝色主按钮。
func unlockLightTheme() *ui.Theme {
	t := ui.LightTheme()
	t.Background = ui.Hex("#ffffff")
	t.Surface = ui.Hex("#f5f5f7")
	t.SurfaceHover = ui.Hex("#ebebef")
	t.SurfacePressed = ui.Hex("#e0e0e6")
	t.Border = ui.Hex("#d4d4d8")
	t.Text = ui.Hex("#18181b")
	t.TextMuted = ui.Hex("#6e6e73")
	t.Accent = ui.Hex("#2563eb")
	t.AccentHover = ui.Hex("#1d4ed8")
	t.AccentPressed = ui.Hex("#1e40af")
	t.AccentText = ui.Hex("#ffffff")
	t.InactiveAccent = t.Accent
	return t
}

// UnlockViewController 管理主窗口内解锁页的输入、错误与忘记密码确认状态。
type UnlockViewController struct {
	Password             string
	ErrorText            string
	StatusText           string
	Busy                 bool
	ConfirmingReset      bool
	NeedsResetCompletion bool
	KeychainUnavailable  bool
	Corrupted            bool
	focusPassword        bool

	OnSubmit func(password string)
	OnRetry  func()
	OnReset  func()
	OnQuit   func()
}

// Prepare 按最新锁状态刷新解锁页并清空旧密码输入。
func (u *UnlockViewController) Prepare(status applock.StartupStatus) {
	u.Password = ""
	u.Busy = false
	u.ConfirmingReset = false
	u.NeedsResetCompletion = status.NeedsResetCompletion
	u.KeychainUnavailable = status.KeychainError != nil
	u.Corrupted = status.Corrupted
	u.StatusText = status.Message
	if u.StatusText == "" {
		u.StatusText = "应用已锁定，请输入独立密码以继续。"
	}
	u.ErrorText = ""
	u.focusPassword = !u.NeedsResetCompletion && !u.KeychainUnavailable && !u.Corrupted
}

// RequestFocus 在解锁页重新可见或临时显示时请求密码框聚焦。
func (u *UnlockViewController) RequestFocus() {
	if !u.Busy && !u.ConfirmingReset && !u.NeedsResetCompletion && !u.KeychainUnavailable && !u.Corrupted {
		u.focusPassword = true
	}
}

// ClearPassword 清除暂存的密码输入。
func (u *UnlockViewController) ClearPassword() {
	u.Password = ""
}

// Submit 提交独立密码并立即清空界面输入副本。
func (u *UnlockViewController) Submit() {
	if u.Busy || u.NeedsResetCompletion || u.KeychainUnavailable || u.Corrupted {
		return
	}
	pw := u.Password
	u.Password = ""
	if pw == "" {
		u.ErrorText = "请输入独立密码。"
		u.focusPassword = true
		return
	}
	u.ErrorText = ""
	u.Busy = true
	if u.OnSubmit != nil {
		u.OnSubmit(pw)
	}
}

// RequestResetConfirm 原地进入不可恢复的清空重置确认步骤。
func (u *UnlockViewController) RequestResetConfirm() {
	if u.Busy {
		return
	}
	u.Password = ""
	u.ErrorText = ""
	u.ConfirmingReset = true
}

// CancelReset 退出重置确认并返回密码输入，不改动任何密码或数据。
func (u *UnlockViewController) CancelReset() {
	if u.Busy {
		return
	}
	u.ConfirmingReset = false
	u.ErrorText = ""
	u.focusPassword = !u.NeedsResetCompletion && !u.KeychainUnavailable && !u.Corrupted
}

// ConfirmReset 在用户明确确认后触发清空与重置流程。
func (u *UnlockViewController) ConfirmReset() {
	if u.Busy {
		return
	}
	u.Password = ""
	u.ErrorText = ""
	u.Busy = true
	if u.OnReset != nil {
		u.OnReset()
	}
}

// View 在主窗口内绘制纯白底、居中紧凑布局的解锁页（深色模式下同样保持纯白背景）。
func (u *UnlockViewController) View(c *ui.Context) {
	theme := unlockLightTheme()
	width, height := c.Size()
	formWidth := min(278, max(180, width-32))
	compact := height < 340
	barHeight := max(c.TitleBar().Height, 28)
	iconSize := float32(64)
	gap := float32(12)
	topPad, bottomPad := float32(8), float32(20)
	if compact {
		barHeight = min(barHeight, 20)
		iconSize = 40
		gap = 8
		topPad, bottomPad = 4, 12
	}

	ui.Themed(c, theme).Fill().Background(ui.Hex("#ffffff")).AlignItems(ui.Stretch).Children(func() {
		// 顶部保留隐形标题栏拖动区域，保持纯白外观且允许拖动主窗。
		ui.Box(c).FillWidth().Height(barHeight).DragWindow()

		// 使用滚动容器适配小窗，正常尺寸下垂直与水平居中显示约 278px 宽的紧凑表单。
		ui.Scroll(c).Grow(1).FillWidth().Children(func() {
			minBodyHeight := max(0, height-barHeight-topPad-bottomPad)
			body := ui.Column(c).FillWidth().MinHeight(minBodyHeight).
				Padding(topPad, 16, bottomPad, 16).
				AlignItems(ui.Center).
				Justify(ui.Center)
			body.Children(func() {
				ui.Column(c).Width(formWidth).AlignItems(ui.Center).Gap(gap).Children(func() {
					if icon := unlockAppIcon(); icon != nil {
						ui.Image(c, icon).Width(iconSize).Height(iconSize).Radius(iconSize * 0.22)
					}
					ui.Text(c, "GhostFish 已锁定").FontSize(18).Bold().TextColor(theme.Text)

					if u.ConfirmingReset || u.NeedsResetCompletion {
						u.renderResetConfirm(c, theme)
						return
					}
					if u.KeychainUnavailable || u.Corrupted {
						u.renderStartupError(c, theme)
						return
					}
					u.renderPasswordForm(c, theme)
				})
			})
		})
	})
}

func (u *UnlockViewController) renderPasswordForm(c *ui.Context, theme *ui.Theme) {
	input := ui.TextInput(c.Key("applock-password"), &u.Password).
		FillWidth().
		Label("独立密码").
		Placeholder("输入独立密码").
		Password().
		Disabled(u.Busy).
		OnSubmit(u.Submit)
	if u.focusPassword {
		input.Focus()
		u.focusPassword = false
	}

	if u.ErrorText != "" {
		ui.Text(c, u.ErrorText).FillWidth().FontSize(12).Wrap().TextColor(theme.Danger)
	} else if u.Busy {
		ui.Text(c, "正在验证…").FontSize(12).TextColor(theme.TextMuted)
	}

	ui.PrimaryButton(c, "解锁").FillWidth().Disabled(u.Busy).OnClick(u.Submit)

	ui.ButtonBase(c).Label("忘记密码？").Padding(4, 8).Radius(6).Disabled(u.Busy).
		OnClick(u.RequestResetConfirm).
		Children(func() {
			ui.Text(c, "忘记密码？").FontSize(13).TextColor(theme.TextMuted)
		})
}

func (u *UnlockViewController) renderResetConfirm(c *ui.Context, theme *ui.Theme) {
	ui.Text(c, resetWarningText).FillWidth().FontSize(12).Wrap().TextColor(theme.Danger)
	if u.ErrorText != "" {
		ui.Text(c, u.ErrorText).FillWidth().FontSize(12).Wrap().TextColor(theme.Danger)
	} else if u.Busy {
		ui.Text(c, "正在清空数据并重置…").FontSize(12).TextColor(theme.TextMuted)
	}
	if u.NeedsResetCompletion {
		ui.Row(c).FillWidth().Gap(8).Children(func() {
			ui.Button(c, "退出").Grow(1).Disabled(u.Busy).OnClick(func() {
				if u.OnQuit != nil {
					u.OnQuit()
				}
			})
			ui.PrimaryButton(c, "继续清理并重置").Grow(1).Disabled(u.Busy).OnClick(u.ConfirmReset)
		})
		return
	}
	ui.Row(c).FillWidth().Gap(8).Children(func() {
		ui.Button(c, "取消").Grow(1).Disabled(u.Busy).OnClick(u.CancelReset)
		ui.PrimaryButton(c, "确认清空并重置").Grow(1).Disabled(u.Busy).OnClick(u.ConfirmReset)
	})
}

func (u *UnlockViewController) renderStartupError(c *ui.Context, theme *ui.Theme) {
	if u.StatusText != "" {
		ui.Text(c, u.StatusText).FillWidth().FontSize(12).Wrap().TextColor(theme.TextMuted)
	}
	if u.ErrorText != "" {
		ui.Text(c, u.ErrorText).FillWidth().FontSize(12).Wrap().TextColor(theme.Danger)
	}
	ui.PrimaryButton(c, "重试").FillWidth().Disabled(u.Busy).OnClick(func() {
		if u.OnRetry != nil {
			u.OnRetry()
		}
	})
	ui.Row(c).FillWidth().Gap(8).Children(func() {
		ui.Button(c, "忘记密码？").Grow(1).Disabled(u.Busy).OnClick(u.RequestResetConfirm)
		ui.Button(c, "退出").Grow(1).Disabled(u.Busy).OnClick(func() {
			if u.OnQuit != nil {
				u.OnQuit()
			}
		})
	})
}

const resetWarningText = "确认重置应用锁将永久清空全部历史记录、收藏夹、相关临时文件和旧密钥，并丢弃当前标签页，此操作无法恢复。完成后将关闭应用锁并从空白页开始。"
