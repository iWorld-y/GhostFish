package app

import (
	"sync"

	"ghostfish/assets"
	"ghostfish/internal/applock"

	s "github.com/egoist/mygo/style"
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
	t.Background = s.Hex("#ffffff")
	t.Surface = s.Hex("#f5f5f7")
	t.SurfaceHover = s.Hex("#ebebef")
	t.SurfacePressed = s.Hex("#e0e0e6")
	t.Border = s.Hex("#d4d4d8")
	t.Text = s.Hex("#18181b")
	t.TextMuted = s.Hex("#6e6e73")
	t.Accent = s.Hex("#2563eb")
	t.AccentHover = s.Hex("#1d4ed8")
	t.AccentPressed = s.Hex("#1e40af")
	t.AccentText = s.Hex("#ffffff")
	t.InactiveAccent = t.Accent
	return t
}

type unlockViewMode int

const (
	unlockViewPassword unlockViewMode = iota
	unlockViewResetConfirm
	unlockViewStartupError
)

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

	signalsInit             bool
	passwordSig             *ui.Signal[string]
	errorSig                *ui.Signal[string]
	statusSig               *ui.Signal[string]
	busySig                 *ui.Signal[bool]
	confirmingResetSig      *ui.Signal[bool]
	needsResetCompletionSig *ui.Signal[bool]
	keychainUnavailableSig  *ui.Signal[bool]
	corruptedSig            *ui.Signal[bool]
	focusSeqSig             *ui.Signal[uint64]
}

func (u *UnlockViewController) ensureSignals() {
	if u.signalsInit {
		return
	}
	u.signalsInit = true
	u.passwordSig = ui.NewSignal(u.Password)
	u.errorSig = ui.NewSignal(u.ErrorText)
	u.statusSig = ui.NewSignal(u.StatusText)
	u.busySig = ui.NewSignal(u.Busy)
	u.confirmingResetSig = ui.NewSignal(u.ConfirmingReset)
	u.needsResetCompletionSig = ui.NewSignal(u.NeedsResetCompletion)
	u.keychainUnavailableSig = ui.NewSignal(u.KeychainUnavailable)
	u.corruptedSig = ui.NewSignal(u.Corrupted)
	var initialFocus uint64
	if u.focusPassword {
		initialFocus = 1
	}
	u.focusSeqSig = ui.NewSignal(initialFocus)
}

// Sync 将控制器字段同步到界面信号，供状态变更后在主线程更新已挂载的解锁视图。
func (u *UnlockViewController) Sync() {
	u.ensureSignals()
	u.passwordSig.Set(u.Password)
	u.errorSig.Set(u.ErrorText)
	u.statusSig.Set(u.StatusText)
	u.busySig.Set(u.Busy)
	u.confirmingResetSig.Set(u.ConfirmingReset)
	u.needsResetCompletionSig.Set(u.NeedsResetCompletion)
	u.keychainUnavailableSig.Set(u.KeychainUnavailable)
	u.corruptedSig.Set(u.Corrupted)
	if u.focusPassword {
		u.focusPassword = false
		u.focusSeqSig.Set(u.focusSeqSig.Peek() + 1)
	}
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
	u.Sync()
}

// RequestFocus 在解锁页重新可见或临时显示时请求密码框聚焦。
func (u *UnlockViewController) RequestFocus() {
	if !u.Busy && !u.ConfirmingReset && !u.NeedsResetCompletion && !u.KeychainUnavailable && !u.Corrupted {
		u.focusPassword = true
		u.Sync()
	}
}

// ClearPassword 清除暂存的密码输入。
func (u *UnlockViewController) ClearPassword() {
	u.Password = ""
	if u.signalsInit {
		u.passwordSig.Set("")
	}
}

// Submit 提交独立密码并立即清空界面输入副本。
func (u *UnlockViewController) Submit() {
	if u.Busy || u.NeedsResetCompletion || u.KeychainUnavailable || u.Corrupted {
		return
	}
	pw := u.Password
	if pw == "" && u.signalsInit {
		pw = u.passwordSig.Peek()
	}
	u.Password = ""
	if u.signalsInit {
		u.passwordSig.Set("")
	}
	if pw == "" {
		u.ErrorText = "请输入独立密码。"
		u.focusPassword = true
		u.Sync()
		return
	}
	u.ErrorText = ""
	u.Busy = true
	u.Sync()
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
	u.Sync()
}

// CancelReset 退出重置确认并返回密码输入，不改动任何密码或数据。
func (u *UnlockViewController) CancelReset() {
	if u.Busy {
		return
	}
	u.ConfirmingReset = false
	u.ErrorText = ""
	u.focusPassword = !u.NeedsResetCompletion && !u.KeychainUnavailable && !u.Corrupted
	u.Sync()
}

// ConfirmReset 在用户明确确认后触发清空与重置流程。
func (u *UnlockViewController) ConfirmReset() {
	if u.Busy {
		return
	}
	u.Password = ""
	u.ErrorText = ""
	u.Busy = true
	u.Sync()
	if u.OnReset != nil {
		u.OnReset()
	}
}

func (u *UnlockViewController) currentMode() unlockViewMode {
	if u.confirmingResetSig.Get() || u.needsResetCompletionSig.Get() {
		return unlockViewResetConfirm
	}
	if u.keychainUnavailableSig.Get() || u.corruptedSig.Get() {
		return unlockViewStartupError
	}
	return unlockViewPassword
}

// View 在主窗口内绘制纯白底、居中紧凑布局的解锁页（深色模式下同样保持纯白背景）。
func (u *UnlockViewController) View() {
	u.ensureSignals()
	c := ui.Current()
	theme := unlockLightTheme()
	size := c.Size()
	titleBar := c.TitleBar()

	barHeight := func() float32 {
		h := max(titleBar.Get().Height, 28)
		if size.Get().Height < 340 {
			h = min(h, 20)
		}
		return h
	}
	topPad := func() float32 {
		if size.Get().Height < 340 {
			return 4
		}
		return 8
	}
	bottomPad := func() float32 {
		if size.Get().Height < 340 {
			return 12
		}
		return 20
	}
	iconSize := func() float32 {
		if size.Get().Height < 340 {
			return 40
		}
		return 64
	}
	gap := func() float32 {
		if size.Get().Height < 340 {
			return 8
		}
		return 12
	}
	formWidth := func() float32 {
		return min(278, max(180, size.Get().Width-32))
	}
	minBodyHeight := func() float32 {
		return max(0, size.Get().Height-barHeight()-topPad()-bottomPad())
	}

	ui.Themed(theme).Style(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Hex("#ffffff")),
		s.Align(s.Stretch),
	).Children(func() {
		// 顶部保留隐形标题栏拖动区域，保持纯白外观且允许拖动主窗。
		ui.Box().DragWindow().Style(s.Width(s.Fill), s.Height(barHeight))

		// 使用滚动容器适配小窗，正常尺寸下垂直与水平居中显示约 278px 宽的紧凑表单。
		ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.MinHeight(minBodyHeight),
				s.Padding(func() s.Edges { return s.Pad(topPad(), 16, bottomPad(), 16) }),
				s.Align(s.Center),
				s.Justify(s.Center),
			).Children(func() {
				ui.Column().Style(
					s.Width(formWidth),
					s.Align(s.Center),
					s.Gap(gap),
				).Children(func() {
					if icon := unlockAppIcon(); icon != nil {
						ui.Image(func() ui.ImageSource { return icon }).Style(
							s.Width(iconSize),
							s.Height(iconSize),
							s.Radius(func() float32 { return iconSize() * 0.22 }),
						)
					}
					ui.Text("GhostFish 已锁定").Style(
						s.FontSize(18),
						s.FontWeight(s.Bold),
						s.TextColor(s.Palette.Text),
					)

					ui.DynamicOn(u.currentMode, func(mode unlockViewMode) {
						switch mode {
						case unlockViewResetConfirm:
							u.renderResetConfirm()
						case unlockViewStartupError:
							u.renderStartupError()
						default:
							u.renderPasswordForm()
						}
					})
				})
			})
		})
	})
}

func (u *UnlockViewController) renderPasswordForm() {
	input := ui.TextInput(u.passwordSig).
		Placeholder("输入独立密码").
		Password(true).
		OnSubmit(u.Submit).
		OnChange(func() {
			u.Password = u.passwordSig.Peek()
		})
	el := input.Key("applock-password").
		Label("独立密码").
		Disabled(u.busySig).
		Style(s.Width(s.Fill))
	el.AutoFocus()
	mounted := false
	ui.Watch(u.focusSeqSig.Get, func(seq, prev uint64) {
		if !mounted {
			mounted = true
			return
		}
		if seq != 0 && seq != prev && !u.busySig.Peek() {
			el.Focus()
		}
	})

	ui.Show(func() bool { return u.errorSig.Get() != "" }, func() {
		ui.Text(u.errorSig).Style(s.Width(s.Fill), s.FontSize(12), s.TextColor(s.Palette.Danger))
	}, func() {
		ui.Show(u.busySig, func() {
			ui.Text("正在验证…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		})
	})

	ui.PrimaryButton("解锁").Disabled(u.busySig).OnClick(u.Submit).Style(s.Width(s.Fill))

	ui.ButtonBase().Label("忘记密码？").Disabled(u.busySig).
		OnClick(u.RequestResetConfirm).
		Style(s.Padding(4, 8), s.Radius(6)).
		Children(func() {
			ui.Text("忘记密码？").Style(s.FontSize(13), s.TextColor(s.Palette.TextMuted))
		})
}

func (u *UnlockViewController) renderResetConfirm() {
	ui.Text(resetWarningText).Style(s.Width(s.Fill), s.FontSize(12), s.TextColor(s.Palette.Danger))
	ui.Show(func() bool { return u.errorSig.Get() != "" }, func() {
		ui.Text(u.errorSig).Style(s.Width(s.Fill), s.FontSize(12), s.TextColor(s.Palette.Danger))
	}, func() {
		ui.Show(u.busySig, func() {
			ui.Text("正在清空数据并重置…").Style(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
		})
	})
	ui.Show(u.needsResetCompletionSig, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Button("退出").Disabled(u.busySig).OnClick(func() {
				if u.OnQuit != nil {
					u.OnQuit()
				}
			}).Style(s.Grow(1))
			ui.PrimaryButton("继续清理并重置").Disabled(u.busySig).OnClick(u.ConfirmReset).Style(s.Grow(1))
		})
	}, func() {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Button("取消").Disabled(u.busySig).OnClick(u.CancelReset).Style(s.Grow(1))
			ui.PrimaryButton("确认清空并重置").Disabled(u.busySig).OnClick(u.ConfirmReset).Style(s.Grow(1))
		})
	})
}

func (u *UnlockViewController) renderStartupError() {
	ui.Show(func() bool { return u.statusSig.Get() != "" }, func() {
		ui.Text(u.statusSig).Style(s.Width(s.Fill), s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	})
	ui.Show(func() bool { return u.errorSig.Get() != "" }, func() {
		ui.Text(u.errorSig).Style(s.Width(s.Fill), s.FontSize(12), s.TextColor(s.Palette.Danger))
	})
	ui.PrimaryButton("重试").Disabled(u.busySig).OnClick(func() {
		if u.OnRetry != nil {
			u.OnRetry()
		}
	}).Style(s.Width(s.Fill))
	ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Button("忘记密码？").Disabled(u.busySig).OnClick(u.RequestResetConfirm).Style(s.Grow(1))
		ui.Button("退出").Disabled(u.busySig).OnClick(func() {
			if u.OnQuit != nil {
				u.OnQuit()
			}
		}).Style(s.Grow(1))
	})
}

const resetWarningText = "确认重置应用锁将永久清空全部历史记录、收藏夹、相关临时文件和旧密钥，并丢弃当前标签页，此操作无法恢复。完成后将关闭应用锁并从空白页开始。"
