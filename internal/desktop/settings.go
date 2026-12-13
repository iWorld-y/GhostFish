package desktop

import (
	"fmt"
	"os"
	"strings"

	"ghostfish/internal/applock"
	cfg "ghostfish/internal/config"
	"ghostfish/internal/settings"
)

// CurrentSettings 返回当前配置，并为旧状态补全默认值。
func (a *Controller) CurrentSettings() cfg.Settings {
	if a.st.Settings == nil {
		defaults := cfg.DefaultSettings()
		a.st.Settings = &defaults
	}
	return *a.st.Settings
}

// SetSettingsOpen 同步设置窗口状态，并应用统一的恢复规则。
func (a *Controller) SetSettingsOpen(open bool) {
	a.settingsOpen = open
	a.ensureRecoverable()
	a.applyClickThrough()
}

// SuspendShortcuts 在录入期间释放全局快捷键。
func (a *Controller) SuspendShortcuts() [4]bool {
	a.applyClickThrough()
	if a.keys == nil {
		return [4]bool{}
	}
	return a.keys.suspend()
}

// ResumeShortcuts 恢复录入前的快捷键，并处理恢复失败。
func (a *Controller) ResumeShortcuts(previous [4]bool) {
	defer a.applyClickThrough()
	if a.keys == nil {
		return
	}
	if failures := a.keys.resume(previous); len(failures) != 0 {
		a.noteRestoreFailure("恢复快捷键失败：" + strings.Join(failures, "；"))
		a.noteRecoveryLost(previous)
		a.ensureRecoverable()
	}
}

// ShortcutAvailable 返回指定动作当前是否可用。
func (a *Controller) ShortcutAvailable(index int) bool { return a.shortcutAvailable(index) }

// RestoreError 返回仍需用户处理的快捷键恢复错误。
func (a *Controller) RestoreError() string { return a.restoreError }

// PendingLibraryCleanup 返回历史和收藏是否存在未完成的清空清理。
func (a *Controller) PendingLibraryCleanup() (bool, bool) {
	if a.libraryHandler == nil {
		return false, false
	}
	return a.libraryHandler.PendingCleanup()
}

// RetryLibraryCleanup 先把待清理类别的关闭状态落盘到 state.json，再执行文件与待清理标记清理。
// 若 state.json 保存失败，保留待清理标记以便重试，防止下次重启按旧配置重新开启。
func (a *Controller) RetryLibraryCleanup() error {
	if a.libraryHandler == nil {
		return nil
	}
	ph, pb := a.libraryHandler.PendingCleanup()
	if !ph && !pb {
		return nil
	}
	if a.statePath == "" {
		return fmt.Errorf("无法获取设置保存位置，已保留待清理标记以便重试")
	}
	cur := a.CurrentSettings()
	if ph {
		cur.HistoryEnabled = false
	}
	if pb {
		cur.BookmarksEnabled = false
	}
	next := a.st
	next.Settings = &cur
	if err := cfg.SaveState(a.statePath, next); err != nil {
		return fmt.Errorf("保存关闭状态失败，已保留待清理标记：%w", err)
	}
	a.st = next
	return a.libraryHandler.RetryPendingCleanup()
}

// ApplySettings 注册快捷键并持久化配置，失败时保留原配置并恢复窗口操作入口。
func (a *Controller) ApplySettings(draft cfg.Settings) error {
	return a.ApplySettingsWithLock(draft, settings.AppLockChange{})
}

// ApplySettingsWithLock 同步执行应用锁密钥变更、历史/收藏开关清理、快捷键注册与配置保存。
func (a *Controller) ApplySettingsWithLock(draft cfg.Settings, lockOp settings.AppLockChange) error {
	draft, err := a.validateApplyPreconditions(draft, lockOp)
	if err != nil {
		return err
	}
	a.saveEpoch++
	myEpoch := a.saveEpoch

	if lockOp.Operation != settings.AppLockNoChange {
		if err := a.applyAppLockOp(lockOp); err != nil {
			if a.appLockHandler != nil && a.appLockHandler.IsLocked() {
				a.escalateUncertainLock()
			}
			failure := fmt.Errorf("无法保存设置：%w", err)
			fmt.Fprintf(os.Stderr, "ghostfish: %v\n", failure)
			return failure
		}
	}

	commitErr := a.commitSettingsOnMain(draft, myEpoch)
	if commitErr == nil {
		return nil
	}
	if lockOp.Operation != settings.AppLockNoChange {
		if rbErr := a.rollbackAppLockOp(lockOp); rbErr != nil {
			a.appLockHandler.ForceLockUncertain()
			a.escalateUncertainLock()
			return fmt.Errorf("%v；且回滚应用锁密钥失败：%v，已强制锁定", commitErr, rbErr)
		}
	}
	return commitErr
}

// ApplySettingsAsync 将 Argon2id 与钥匙串 I/O 放到后台执行，所有窗口、快捷键和 UI 状态变更都在主线程完成。
func (a *Controller) ApplySettingsAsync(draft cfg.Settings, lockOp settings.AppLockChange, onDone func(error)) {
	draft, err := a.validateApplyPreconditions(draft, lockOp)
	if err != nil {
		if onDone != nil {
			onDone(err)
		}
		return
	}
	a.saveEpoch++
	myEpoch := a.saveEpoch

	if lockOp.Operation == settings.AppLockNoChange {
		commitErr := a.commitSettingsOnMain(draft, myEpoch)
		if onDone != nil {
			onDone(commitErr)
		}
		return
	}

	a.runBg(func() {
		lockErr := a.applyAppLockOp(lockOp)
		a.runMain(func() {
			// 若后台执行期间触发了休眠/快速锁定或应用锁已进入锁定态，绝不提交本次设置，
			// 且如果后台恰好完成了钥匙串改动，必须立即在后台回滚，回滚不明时强制全应用锁定。
			stale := a.locked || a.saveEpoch != myEpoch || (a.appLockHandler != nil && a.appLockHandler.IsLocked())
			if stale {
				if lockErr == nil {
					a.runBg(func() {
						rbErr := a.rollbackAppLockOp(lockOp)
						if rbErr != nil {
							a.appLockHandler.ForceLockUncertain()
						}
						a.runMain(func() {
							a.escalateUncertainLock()
							if onDone != nil {
								onDone(applock.ErrStaleSession)
							}
						})
					})
					return
				}
				if a.appLockHandler != nil && a.appLockHandler.IsLocked() {
					a.escalateUncertainLock()
				}
				if onDone != nil {
					onDone(applock.ErrStaleSession)
				}
				return
			}

			if lockErr != nil {
				if a.appLockHandler != nil && a.appLockHandler.IsLocked() {
					a.escalateUncertainLock()
				}
				failure := fmt.Errorf("无法保存设置：%w", lockErr)
				fmt.Fprintf(os.Stderr, "ghostfish: %v\n", failure)
				if onDone != nil {
					onDone(failure)
				}
				return
			}

			commitErr := a.commitSettingsOnMain(draft, myEpoch)
			if commitErr == nil {
				if onDone != nil {
					onDone(nil)
				}
				return
			}

			// 快捷键、状态文件或记录清理失败：必须在后台回滚已修改的钥匙串条目，保持锁与配置一致。
			a.runBg(func() {
				rbErr := a.rollbackAppLockOp(lockOp)
				if rbErr != nil {
					a.appLockHandler.ForceLockUncertain()
				}
				a.runMain(func() {
					if rbErr != nil {
						a.escalateUncertainLock()
						if onDone != nil {
							onDone(fmt.Errorf("%v；且回滚应用锁密钥失败：%v，已强制锁定", commitErr, rbErr))
						}
						return
					}
					if onDone != nil {
						onDone(commitErr)
					}
				})
			})
		})
	})
}

func (a *Controller) validateApplyPreconditions(draft cfg.Settings, lockOp settings.AppLockChange) (cfg.Settings, error) {
	if a.locked {
		return cfg.Settings{}, applock.ErrLocked
	}
	draft.QuickLockShortcut = draft.EffectiveQuickLockShortcut()
	if err := cfg.ValidateSettings(draft); err != nil {
		return cfg.Settings{}, err
	}
	if a.statePath == "" {
		return cfg.Settings{}, fmt.Errorf("无法获取设置保存位置")
	}
	if a.keys == nil {
		return cfg.Settings{}, fmt.Errorf("快捷键管理器不可用")
	}
	if lockOp.Operation != settings.AppLockNoChange && a.appLockHandler == nil {
		return cfg.Settings{}, fmt.Errorf("应用锁管理器不可用")
	}
	if a.libraryHandler != nil {
		pendingHist, pendingBook := a.libraryHandler.PendingCleanup()
		if draft.HistoryEnabled && pendingHist {
			return cfg.Settings{}, fmt.Errorf("历史记录上次清空尚未完成，请先重试清理后再开启")
		}
		if draft.BookmarksEnabled && pendingBook {
			return cfg.Settings{}, fmt.Errorf("收藏夹上次清空尚未完成，请先重试清理后再开启")
		}
	}
	return draft, nil
}

// commitSettingsOnMain 在主线程完成快捷键更新、先落盘待清理标记、保存 state.json 和执行文件清理。
func (a *Controller) commitSettingsOnMain(draft cfg.Settings, myEpoch uint64) error {
	if a.locked || a.saveEpoch != myEpoch {
		return applock.ErrStaleSession
	}
	prevSettings := a.CurrentSettings()
	next := a.st
	next.Settings = &draft
	next.Opacity = draft.ClampOpacity(next.Opacity)
	registeredBefore := a.keys.registered

	var prevHist, prevBook bool
	if a.libraryHandler != nil {
		prevHist, prevBook = a.libraryHandler.EnabledStates()
	}
	clearHist := a.libraryHandler != nil && prevHist && !draft.HistoryEnabled
	clearBook := a.libraryHandler != nil && prevBook && !draft.BookmarksEnabled
	enableHist := a.libraryHandler != nil && !prevHist && draft.HistoryEnabled
	enableBook := a.libraryHandler != nil && !prevBook && draft.BookmarksEnabled

	persist := func() error {
		// 1. 若本次确认关闭了历史或收藏，必须先落盘 library-cleanup.json 并使内存与旧代次失效，
		// 绝不能先写 state.json 关闭开关，避免中途崩溃后重启重读旧密文。
		if clearHist || clearBook {
			if err := a.libraryHandler.BeginCleanup(clearHist, clearBook); err != nil {
				return err
			}
		}

		// 2. 写入普通设置状态文件。
		if err := cfg.SaveState(a.statePath, next); err != nil {
			if clearHist || clearBook {
				// 清理标记已经落盘隔离了目标类别，同步内存设置使状态一致。
				a.syncLibraryStateOnError(prevSettings)
			}
			return err
		}

		// 3. 执行实际文件与临时文件清理并更新磁盘清理标记。
		if clearHist || clearBook {
			if err := a.libraryHandler.RetryPendingCleanup(); err != nil {
				// 任一类别清理失败或部分成功时，回退快捷键/锁配置到 prevSettings，
				// 同时把已关闭或待清理类别的真实开关同步写入 a.st 与 state.json，避免分叉。
				a.syncLibraryStateOnError(prevSettings)
				return err
			}
		}

		// 4. 开启新勾选的类别（此时待清理已核验清空）。
		if enableHist || enableBook {
			if err := a.libraryHandler.EnableCategories(enableHist, enableBook); err != nil {
				a.syncLibraryStateOnError(prevSettings)
				return err
			}
		}
		return nil
	}

	notes, err := a.keys.updateAll(draft.Shortcuts, draft.AppLockEnabled, draft.QuickLockShortcut, persist)
	if err != nil {
		failure := fmt.Errorf("无法保存设置：%w", err)
		// 注意：错误日志中只输出结构化错误，严禁输出任何密码内容。
		fmt.Fprintf(os.Stderr, "ghostfish: %v\n", failure)
		a.noteRecoveryLost(registeredBefore)
		a.ensureRecoverable()
		return failure
	}
	a.st = next
	a.setOpacity(next.Opacity)
	a.restoreError = ""
	a.recoveryLost = false
	a.settingsOpen = false
	a.ensureRecoverable()
	a.applyClickThrough()
	if len(notes) > 0 {
		fmt.Fprintf(os.Stderr, "ghostfish: 设置已保存，但这些快捷键仍未注册成功：%s\n", strings.Join(notes, "；"))
	}
	reportState(a.st)
	return nil
}

// syncLibraryStateOnError 在清理部分失败或写状态失败时，将 a.st 与 state.json 的历史/收藏开关
// 与 libraryHandler 的实际状态对齐，保留其他设置（锁、快捷键、透明度范围）为旧值。
func (a *Controller) syncLibraryStateOnError(prevSettings cfg.Settings) {
	if a.libraryHandler == nil {
		return
	}
	histOn, bookOn := a.libraryHandler.EnabledStates()
	synced := prevSettings
	synced.HistoryEnabled = histOn
	synced.BookmarksEnabled = bookOn
	a.st.Settings = &synced
	_ = cfg.SaveState(a.statePath, a.st)
}

func (a *Controller) applyAppLockOp(op settings.AppLockChange) error {
	switch op.Operation {
	case settings.AppLockNoChange:
		return nil
	case settings.AppLockEnable:
		return a.appLockHandler.Enable(op.NewPassword)
	case settings.AppLockChangePassword:
		return a.appLockHandler.ChangePassword(op.OldPassword, op.NewPassword)
	case settings.AppLockDisable:
		return a.appLockHandler.Disable(op.OldPassword)
	default:
		return fmt.Errorf("不支持的应用锁操作")
	}
}

func (a *Controller) rollbackAppLockOp(op settings.AppLockChange) error {
	switch op.Operation {
	case settings.AppLockNoChange:
		return nil
	case settings.AppLockEnable:
		return a.appLockHandler.Disable(op.NewPassword)
	case settings.AppLockChangePassword:
		return a.appLockHandler.ChangePassword(op.NewPassword, op.OldPassword)
	case settings.AppLockDisable:
		return a.appLockHandler.Enable(op.OldPassword)
	default:
		return nil
	}
}
