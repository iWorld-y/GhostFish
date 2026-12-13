package app

import (
	"errors"
	"fmt"
	"os"

	"ghostfish/internal/applock"
	cfg "ghostfish/internal/config"
)

// MainAppHost 抽象主浏览窗口与桌面控制器，便于在隔离单元测试中验证启动、锁定、休眠和重置顺序。
type MainAppHost interface {
	StartMain(target string) error
	MainVisible() bool
	HasDisplayEntry() bool
	LockMain()
	UnlockMain(showMain bool)
	ResetMainToBlank() error
	CloseSettings()
	SyncAppLockDisabled()
}

// UnlockWindowHost 抽象独立解锁窗口的展示、刷新、关闭和退出行为。
type UnlockWindowHost interface {
	ShowUnlock(ctrl *UnlockViewController, coldStart bool, onClose func())
	InvalidateUnlock()
	CloseUnlock()
	Quit()
	DispatchMain(fn func())
	RunBackground(fn func())
}

// Session 协调应用锁、启动验证、休眠/唤醒锁定、独立解锁界面和主浏览窗口生命周期。
// 所有方法都在主线程调用（后台校验结果经 DispatchMain 回到主线程）。
type Session struct {
	lockMgr               *applock.Manager
	instanceLock          *applock.InstanceLock
	mainHost              MainAppHost
	unlockHost            UnlockWindowHost
	statePath             string
	unlockCtrl            *UnlockViewController
	mainStarted           bool
	unlockShown           bool
	unlockAttempt         uint64
	startupSeq            uint64
	resetRunning          bool
	resetSuppressShow     bool
	resetQuitAfter        bool
	startupError          applock.StartupStatus
	hasStartupError       bool
	pendingTarget         string
	wasVisibleBeforeSleep bool
	resetCleaner          func() error
}

// NewSession 构造 macOS 应用锁会话协调器。
func NewSession(lockMgr *applock.Manager, statePath string, mainHost MainAppHost, unlockHost UnlockWindowHost) *Session {
	s := &Session{
		lockMgr:    lockMgr,
		statePath:  statePath,
		mainHost:   mainHost,
		unlockHost: unlockHost,
		unlockCtrl: &UnlockViewController{},
	}
	s.unlockCtrl.OnSubmit = s.submitUnlock
	s.unlockCtrl.OnRetry = s.retryStartupCheck
	s.unlockCtrl.OnReset = s.confirmReset
	s.unlockCtrl.OnQuit = s.quit
	return s
}

// SetResetCleaner 注册重置时额外的清理逻辑（例如清理历史/收藏和临时文件）。
func (s *Session) SetResetCleaner(fn func() error) {
	s.resetCleaner = fn
}

// UnlockController 返回解锁界面控制器，供 UI 渲染和测试使用。
func (s *Session) UnlockController() *UnlockViewController {
	return s.unlockCtrl
}

// IsUnlockActive 报告当前主窗口是否应绘制解锁页而非浏览器内容。
func (s *Session) IsUnlockActive() bool {
	return s.unlockShown || s.resetRunning || s.lockMgr.IsLocked()
}

// IsResetRunning 报告已确认的清空重置是否正在执行中。
func (s *Session) IsResetRunning() bool {
	return s.resetRunning
}

// MarkQuitAfterReset 标记重置收尾完成后立即退出应用。
func (s *Session) MarkQuitAfterReset() {
	s.resetSuppressShow = true
	s.resetQuitAfter = true
}

// HandleUnlockHidden 在锁定期间用户隐藏主窗口时按当前页面类型收尾：
// 纯密码状态清空输入并令进行中的验证失效；启动失败重试页保留失败状态与说明；
// 已确认的重置继续在后台完成，但不再自动展示主窗口。
func (s *Session) HandleUnlockHidden() {
	if s.resetRunning {
		s.unlockShown = false
		s.resetSuppressShow = true
		return
	}
	s.unlockShown = false
	s.unlockAttempt++
	s.unlockCtrl.Busy = false
	if s.hasStartupError || s.lockMgr.NeedsResetCompletion() {
		s.unlockCtrl.Sync()
		return
	}
	s.lockMgr.CancelVerify()
	s.unlockCtrl.ClearPassword()
	s.unlockCtrl.Sync()
}

// HandleUnlockClosed 在锁定期间用户关闭主窗口时取消待验证请求并退出应用。
// 若已确认的重置正在进行中，则等待重置完成后退出。
func (s *Session) HandleUnlockClosed() {
	if s.resetRunning {
		s.unlockShown = false
		s.resetSuppressShow = true
		s.resetQuitAfter = true
		return
	}
	s.unlockShown = false
	s.unlockAttempt++
	s.unlockCtrl.Busy = false
	if !s.hasStartupError && !s.lockMgr.NeedsResetCompletion() {
		s.lockMgr.CancelVerify()
		s.unlockCtrl.ClearPassword()
	}
	s.unlockCtrl.Sync()
	s.quit()
}

// Start 在浏览器初始化前检查数据目录单实例锁，并在后台执行可能阻塞的钥匙串启动核对。
func (s *Session) Start(dataDir, target string) error {
	instLock, err := applock.AcquireInstanceLock(dataDir)
	if err != nil {
		if errors.Is(err, applock.ErrInstanceRunning) {
			fmt.Fprintln(os.Stderr, "ghostfish: 同一数据目录已有运行中的实例，已阻止重复启动")
		}
		return err
	}
	s.instanceLock = instLock
	s.pendingTarget = target
	s.startupSeq++
	seq := s.startupSeq

	s.unlockHost.RunBackground(func() {
		status := s.lockMgr.CheckStartup()
		s.unlockHost.DispatchMain(func() {
			if s.startupSeq != seq {
				return
			}
			if !status.NeedsUnlock {
				s.recordStartupStatus(status)
				if err := s.bootMainWindow(s.consumePendingTarget()); err != nil {
					s.quit()
				}
				return
			}
			s.recordStartupStatus(status)
			s.presentUnlock(status)
		})
	})
	return nil
}

// Release 释放数据目录实例锁。
func (s *Session) Release() {
	s.startupSeq++
	if s.instanceLock != nil {
		s.instanceLock.Release()
		s.instanceLock = nil
	}
}

// HandleQuickLock 响应运行中的快速锁定。
func (s *Session) HandleQuickLock() {
	if s.resetRunning {
		s.resetSuppressShow = true
		if s.mainStarted {
			s.mainHost.CloseSettings()
			s.mainHost.LockMain()
		}
		return
	}
	if !s.lockMgr.Enabled() && !s.lockMgr.NeedsResetCompletion() {
		return
	}
	s.lockRunning()
}

// HandleUncertainLock 在钥匙串回滚结果不明时强制把窗口、浏览器、记录和会话一并锁定。
func (s *Session) HandleUncertainLock() {
	s.lockRunning()
	if !s.mainStarted || !s.mainHost.HasDisplayEntry() {
		s.RequestShowUnlock()
	}
}

// HandleMainWindowShown 拦截锁定期间系统意外恢复主窗口的行为，确保只展示主窗解锁页而不露出网页。
func (s *Session) HandleMainWindowShown() {
	if !s.lockMgr.IsLocked() && !s.resetRunning {
		return
	}
	if s.unlockShown {
		return
	}
	s.RequestShowUnlock()
}

// HandleSuspend 响应系统休眠通知：休眠前立即锁定并隐藏主窗口、暂停媒体、使进行中的验证失效。
func (s *Session) HandleSuspend() {
	if s.resetRunning {
		s.resetSuppressShow = true
		s.wasVisibleBeforeSleep = false
		s.unlockShown = false
		s.mainHost.CloseSettings()
		s.mainHost.LockMain()
		return
	}
	if !s.lockMgr.Enabled() && !s.lockMgr.NeedsResetCompletion() {
		return
	}
	s.wasVisibleBeforeSleep = s.mainHost.MainVisible() || s.unlockShown
	s.lockRunning()
}

// HandleResume 响应系统唤醒通知：在任何网页可见前复查锁状态，仅原先可见时在主窗口展示解锁页。
func (s *Session) HandleResume() {
	if s.resetRunning {
		if s.mainHost.MainVisible() {
			s.mainHost.LockMain()
		}
		return
	}
	if !s.lockMgr.Enabled() && !s.lockMgr.NeedsResetCompletion() {
		return
	}
	if !s.lockMgr.IsLocked() {
		s.lockRunning()
	} else if s.mainHost.MainVisible() && !s.unlockShown {
		s.mainHost.LockMain()
	}
	if s.wasVisibleBeforeSleep {
		s.wasVisibleBeforeSleep = false
		s.RequestShowUnlock()
	}
}

// RequestShowUnlock 在锁定期间由托盘、显示快捷键、系统恢复或托盘故障恢复调用，在主窗口内展示解锁页。
func (s *Session) RequestShowUnlock() {
	if s.hasStartupError && !s.resetRunning {
		status := s.startupError
		status.NeedsResetCompletion = s.lockMgr.NeedsResetCompletion()
		s.presentUnlock(status)
		return
	}
	status := applock.StartupStatus{
		State:                s.lockMgr.State(),
		Enabled:              s.lockMgr.Enabled(),
		NeedsUnlock:          true,
		NeedsResetCompletion: s.lockMgr.NeedsResetCompletion() || s.resetRunning,
		Message:              "应用已锁定，请输入独立密码以恢复访问。",
	}
	if status.NeedsResetCompletion {
		status.Message = "上次重置尚未清理完成，请继续清理后进入应用。"
	}
	s.presentUnlock(status)
}

// RequestShowUnlockTemporary 在 0% 不透明度下响应托盘「临时显示解锁页」，重新聚焦密码框并显示解锁页。
func (s *Session) RequestShowUnlockTemporary() {
	s.unlockCtrl.RequestFocus()
	s.RequestShowUnlock()
}

func (s *Session) recordStartupStatus(status applock.StartupStatus) {
	if status.NeedsUnlock && (status.KeychainError != nil || status.Corrupted) {
		s.startupError = status
		s.hasStartupError = true
		return
	}
	s.startupError = applock.StartupStatus{}
	s.hasStartupError = false
}

func (s *Session) lockRunning() {
	s.unlockAttempt++
	s.lockMgr.Lock()
	s.unlockCtrl.Busy = false
	if !s.hasStartupError && !s.lockMgr.NeedsResetCompletion() {
		s.unlockCtrl.ClearPassword()
	}
	s.unlockCtrl.Sync()
	s.unlockShown = false
	s.mainHost.CloseSettings()
	s.mainHost.LockMain()
}

func (s *Session) presentUnlock(status applock.StartupStatus) {
	// 重置进行中再次唤起解锁窗口时，保持忙碌和重置态，不允许提交密码或跳过收尾。
	if s.resetRunning {
		s.unlockCtrl.Busy = true
		s.unlockCtrl.ConfirmingReset = true
		s.unlockCtrl.NeedsResetCompletion = true
		s.unlockCtrl.ClearPassword()
		s.unlockCtrl.Sync()
	} else if !s.unlockShown {
		s.unlockCtrl.Prepare(status)
	} else {
		// 重复请求显示解锁窗口时，不得重置正在进行中的验证状态（Busy）或重置确认态。
		if status.NeedsResetCompletion {
			s.unlockCtrl.NeedsResetCompletion = true
		}
		if status.Message != "" && !s.unlockCtrl.Busy {
			s.unlockCtrl.StatusText = status.Message
		}
		s.unlockCtrl.Sync()
	}
	s.unlockShown = true
	coldStart := !s.mainStarted
	s.unlockHost.ShowUnlock(s.unlockCtrl, coldStart, func() {
		// 若已确认的重置正在后台执行，关闭解锁窗口只抑制自动展示主窗口，
		// 不得取消或跳过丢弃旧标签、同步关闭开关等必要收尾。
		if s.resetRunning {
			s.unlockShown = false
			s.resetSuppressShow = true
			return
		}
		// 关闭解锁窗口时立即令进行中的后台验证令牌失效，防止迟到的正确密码解锁或显示主窗口。
		s.unlockAttempt++
		s.lockMgr.CancelVerify()
		s.unlockCtrl.Busy = false
		s.unlockCtrl.ClearPassword()
		s.unlockCtrl.Sync()
		s.unlockShown = false
		// 启动前关闭解锁界面，或运行中缺失托盘和显示快捷键时关闭解锁界面，均直接退出应用，
		// 避免既绕过验证又留下永久无法恢复的后台进程。
		if !s.mainStarted || !s.mainHost.HasDisplayEntry() {
			s.quit()
		}
	})
}

func (s *Session) retryStartupCheck() {
	if s.unlockCtrl.Busy || s.resetRunning {
		return
	}
	s.unlockCtrl.Busy = true
	s.unlockCtrl.ErrorText = ""
	s.unlockCtrl.Sync()
	s.unlockAttempt++
	attempt := s.unlockAttempt
	s.unlockHost.InvalidateUnlock()

	s.unlockHost.RunBackground(func() {
		status := s.lockMgr.CheckStartup()
		s.unlockHost.DispatchMain(func() {
			if attempt != s.unlockAttempt || !s.unlockShown || s.resetRunning {
				return
			}
			s.unlockCtrl.Busy = false
			s.recordStartupStatus(status)
			if !status.NeedsUnlock {
				if !s.mainStarted {
					if err := s.bootMainWindow(s.consumePendingTarget()); err != nil {
						s.unlockCtrl.ErrorText = fmt.Sprintf("启动浏览窗口失败：%v", err)
						s.unlockCtrl.Sync()
						s.unlockHost.InvalidateUnlock()
						return
					}
				} else {
					s.mainHost.UnlockMain(true)
				}
				s.closeUnlock()
				return
			}
			s.unlockCtrl.Prepare(status)
			s.unlockHost.InvalidateUnlock()
		})
	})
}

func (s *Session) submitUnlock(password string) {
	if s.resetRunning {
		s.unlockCtrl.Busy = false
		s.unlockCtrl.Sync()
		return
	}
	// 在主线程提交时先分配绑定令牌：即使后台任务尚未启动，关闭窗口/锁定也会立即使该令牌失效。
	token, beginErr := s.lockMgr.BeginVerify()
	if beginErr != nil {
		s.unlockCtrl.Busy = false
		s.unlockCtrl.ErrorText = beginErr.Error()
		s.unlockCtrl.focusPassword = true
		s.unlockCtrl.Sync()
		s.unlockHost.InvalidateUnlock()
		return
	}
	s.unlockAttempt++
	attempt := s.unlockAttempt
	s.unlockHost.InvalidateUnlock()
	s.unlockHost.RunBackground(func() {
		verified, verifyErr := s.lockMgr.VerifyPassword(token, password)
		s.unlockHost.DispatchMain(func() {
			// 过期或已取消的回调直接丢弃密钥副本，绝不触碰任何后续新会话（不调用 Lock）。
			if attempt != s.unlockAttempt || !s.unlockShown || s.resetRunning {
				verified.Discard()
				return
			}
			s.unlockCtrl.Busy = false
			if verifyErr != nil {
				verified.Discard()
				if errors.Is(verifyErr, applock.ErrStaleSession) {
					s.unlockCtrl.ErrorText = "验证已取消，请重新输入独立密码。"
				} else {
					s.unlockCtrl.ErrorText = verifyErr.Error()
				}
				s.unlockCtrl.focusPassword = true
				s.unlockCtrl.Sync()
				s.unlockHost.InvalidateUnlock()
				return
			}
			// 仅在主线程确认该请求仍有效时才正式提交解锁状态并通知记录模块读取。
			if _, commitErr := s.lockMgr.CommitVerify(verified); commitErr != nil {
				s.unlockCtrl.ErrorText = "应用已重新锁定，请再次验证。"
				s.unlockCtrl.focusPassword = true
				s.unlockCtrl.Sync()
				s.unlockHost.InvalidateUnlock()
				return
			}
			if !s.mainStarted {
				// 冷启动先创建并显示主窗口，再关闭解锁窗口，避免触发关闭最后一个窗口即退出。
				if err := s.bootMainWindow(s.consumePendingTarget()); err != nil {
					s.unlockCtrl.ErrorText = fmt.Sprintf("创建浏览窗口失败：%v", err)
					s.unlockCtrl.Sync()
					s.unlockHost.InvalidateUnlock()
					return
				}
			} else {
				s.mainHost.UnlockMain(true)
			}
			s.closeUnlock()
		})
	})
}

func (s *Session) confirmReset() {
	// 已确认的重置同一时间只允许执行一次。
	if s.resetRunning {
		return
	}
	s.resetRunning = true
	s.resetSuppressShow = false
	s.resetQuitAfter = false
	s.pendingTarget = ""
	s.unlockAttempt++
	s.lockMgr.CancelVerify()
	s.unlockCtrl.Busy = true
	s.unlockCtrl.ConfirmingReset = true
	s.unlockCtrl.Sync()
	s.unlockHost.InvalidateUnlock()

	s.unlockHost.RunBackground(func() {
		err := s.lockMgr.Reset(func() error {
			if s.resetCleaner != nil {
				if err := s.resetCleaner(); err != nil {
					return err
				}
			}
			// 同步关闭 state.json 中的应用锁与记录开关；若写入失败，保持 reset_in_progress 以便重试。
			return s.syncDisabledStateFile()
		})
		s.unlockHost.DispatchMain(func() {
			s.resetRunning = false
			s.unlockCtrl.Busy = false
			if err != nil {
				s.unlockCtrl.NeedsResetCompletion = true
				s.unlockCtrl.ConfirmingReset = true
				s.unlockCtrl.ErrorText = fmt.Sprintf("重置未完成：%v。请解决后点击“继续清理并重置”。", err)
				s.unlockCtrl.Sync()
				if s.unlockShown {
					s.unlockHost.InvalidateUnlock()
				}
				return
			}

			// 必要收尾与界面展示分离：无论期间是否关闭解锁窗、休眠或重复唤起，
			// 都必须先丢弃待启动网址与旧标签并同步关闭应用锁开关。
			s.pendingTarget = ""
			s.hasStartupError = false
			s.startupError = applock.StartupStatus{}
			shouldShow := s.unlockShown && !s.resetSuppressShow
			quitAfter := s.resetQuitAfter
			s.resetSuppressShow = false
			s.resetQuitAfter = false

			if !s.mainStarted {
				if !shouldShow || quitAfter {
					// 冷启动重置期间用户关闭、隐藏了主窗或休眠：不自动展示主窗口。
					if s.unlockShown {
						s.closeUnlock()
					} else {
						s.unlockCtrl.Sync()
					}
					s.quit()
					return
				}
				if err := s.bootMainWindow(""); err != nil {
					s.unlockCtrl.ErrorText = fmt.Sprintf("创建浏览窗口失败：%v", err)
					s.unlockCtrl.Sync()
					s.unlockHost.InvalidateUnlock()
					return
				}
				s.closeUnlock()
				return
			}

			s.mainHost.SyncAppLockDisabled()
			if err := s.mainHost.ResetMainToBlank(); err != nil {
				s.unlockCtrl.ErrorText = fmt.Sprintf("重置标签页失败：%v", err)
				s.unlockCtrl.Sync()
				if s.unlockShown {
					s.unlockHost.InvalidateUnlock()
				}
				return
			}
			// 若重置期间主窗被隐藏、关闭或发生休眠，保持主窗口隐藏（仅备好空白页），绝不自动展示。
			s.mainHost.UnlockMain(shouldShow && !quitAfter)
			if s.unlockShown {
				s.closeUnlock()
			} else {
				s.unlockCtrl.Sync()
			}
			if quitAfter || (!shouldShow && !s.mainHost.HasDisplayEntry()) {
				s.quit()
			}
		})
	})
}

func (s *Session) syncDisabledStateFile() error {
	if s.statePath == "" {
		return nil
	}
	if _, err := os.Stat(s.statePath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	st := cfg.LoadState(s.statePath, true)
	if st.Settings != nil && (st.Settings.AppLockEnabled || st.Settings.HistoryEnabled || st.Settings.BookmarksEnabled) {
		st.Settings.AppLockEnabled = false
		st.Settings.HistoryEnabled = false
		st.Settings.BookmarksEnabled = false
		return cfg.SaveState(s.statePath, st)
	}
	return nil
}

func (s *Session) bootMainWindow(target string) error {
	if err := s.mainHost.StartMain(target); err != nil {
		return err
	}
	s.mainStarted = true
	return nil
}

func (s *Session) consumePendingTarget() string {
	target := s.pendingTarget
	s.pendingTarget = ""
	return target
}

func (s *Session) closeUnlock() {
	s.unlockAttempt++
	s.unlockCtrl.Busy = false
	s.unlockCtrl.ClearPassword()
	s.unlockCtrl.Sync()
	s.unlockShown = false
	s.unlockHost.CloseUnlock()
}

func (s *Session) quit() {
	s.Release()
	s.unlockHost.Quit()
}
