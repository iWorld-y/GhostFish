package app

import (
	"ghostfish/internal/applock"

	"github.com/egoist/mygo/ui"
)

// UnlockViewController 管理独立解锁窗口的输入、错误与忘记密码确认状态。
// 解锁窗口始终完全不透明、可接收鼠标操作，不与浏览窗口共享不透明度和穿透状态。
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

// Prepare 按最新锁状态刷新解锁界面并清空旧密码输入。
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

// RequestResetConfirm 进入不可恢复的清空重置确认步骤。
func (u *UnlockViewController) RequestResetConfirm() {
	if u.Busy {
		return
	}
	u.Password = ""
	u.ErrorText = ""
	u.ConfirmingReset = true
}

// CancelReset 返回解锁界面，不改动任何密码或数据。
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

// View 绘制独立解锁窗口内容。
func (u *UnlockViewController) View(c *ui.Context) {
	ui.Column(c).Fill().Padding(20).Gap(12).Background(c.Theme().Background).Children(func() {
		ui.Text(c, "GhostFish 已锁定").FontSize(18).Bold()
		if u.StatusText != "" {
			ui.Text(c, u.StatusText).Wrap().TextColor(c.Theme().TextMuted)
		}

		if u.ConfirmingReset || u.NeedsResetCompletion {
			ui.Text(c, resetWarningText).Wrap().TextColor(c.Theme().Danger)
			if u.ErrorText != "" {
				ui.Text(c, u.ErrorText).Wrap().TextColor(c.Theme().Danger)
			} else if u.Busy {
				ui.Text(c, "正在清空数据并重置…").TextColor(c.Theme().TextMuted)
			}
			ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
				if u.NeedsResetCompletion {
					ui.Button(c, "退出").Disabled(u.Busy).OnClick(func() {
						if u.OnQuit != nil {
							u.OnQuit()
						}
					})
					ui.PrimaryButton(c, "继续清理并重置").Disabled(u.Busy).OnClick(u.ConfirmReset)
				} else {
					ui.Button(c, "取消").Disabled(u.Busy).OnClick(u.CancelReset)
					ui.PrimaryButton(c, "确认清空并重置").Disabled(u.Busy).OnClick(u.ConfirmReset)
				}
			})
			return
		}

		if u.KeychainUnavailable || u.Corrupted {
			if u.ErrorText != "" {
				ui.Text(c, u.ErrorText).Wrap().TextColor(c.Theme().Danger)
			}
			ui.Row(c).FillWidth().Justify(ui.End).Gap(8).Children(func() {
				ui.Button(c, "忘记密码并重置…").Disabled(u.Busy).OnClick(u.RequestResetConfirm)
				ui.Button(c, "重试").Disabled(u.Busy).OnClick(func() {
					if u.OnRetry != nil {
						u.OnRetry()
					}
				})
				ui.PrimaryButton(c, "退出").Disabled(u.Busy).OnClick(func() {
					if u.OnQuit != nil {
						u.OnQuit()
					}
				})
			})
			return
		}

		input := ui.TextInput(c.Key("applock-password"), &u.Password).
			Label("独立密码").Placeholder("输入独立密码").Password().Disabled(u.Busy).
			OnSubmit(u.Submit)
		if u.focusPassword {
			input.Focus()
			u.focusPassword = false
		}

		if u.ErrorText != "" {
			ui.Text(c, u.ErrorText).Wrap().TextColor(c.Theme().Danger)
		} else if u.Busy {
			ui.Text(c, "正在验证…").TextColor(c.Theme().TextMuted)
		}

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Button(c, "忘记密码并重置…").Disabled(u.Busy).OnClick(u.RequestResetConfirm)
			ui.Box(c).Grow(1)
			ui.Button(c, "退出").Disabled(u.Busy).OnClick(func() {
				if u.OnQuit != nil {
					u.OnQuit()
				}
			})
			ui.PrimaryButton(c, "解锁").Disabled(u.Busy).OnClick(u.Submit)
		})
	})
}

const resetWarningText = "确认重置应用锁将永久清空全部历史记录、收藏夹、相关临时文件和旧密钥，并丢弃当前标签页，此操作无法恢复。完成后将关闭应用锁并从空白页开始。"
