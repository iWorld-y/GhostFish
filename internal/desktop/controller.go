// Package desktop 管理窗口属性、托盘、快捷键与窗口恢复规则。
package desktop

import (
	"fmt"
	"os"
	"runtime"
	"sync/atomic"

	cfg "ghostfish/internal/config"

	"github.com/egoist/mygo"
)

// AppLockHandler 提供设置保存时切换应用锁密码与密钥的能力。
type AppLockHandler interface {
	Enable(newPassword string) error
	ChangePassword(oldPassword, newPassword string) error
	Disable(oldPassword string) error
	IsLocked() bool
	ForceLockUncertain()
}

// LibraryHandler 提供历史记录与收藏夹的独立启停、先落盘待清理与重试能力。
type LibraryHandler interface {
	BeginCleanup(clearHistory, clearBookmarks bool) error
	RetryPendingCleanup() error
	EnableCategories(enableHistory, enableBookmarks bool) error
	EnabledStates() (historyEnabled, bookmarksEnabled bool)
	PendingCleanup() (historyPending, bookmarksPending bool)
}

// Controller 持有生效状态与系统控制入口；所有窗口操作在主线程执行。
type Controller struct {
	win                        *mygo.Window
	st                         cfg.State
	statePath                  string
	keys                       *shortcutManager
	registered                 *[4]bool
	tray                       *trayControls
	trayAvailable, trayPending bool
	trayUnknowns               int
	trayEvidence               atomic.Uint64
	trayWarning                func(string)
	settingsOpen               bool
	locked                     bool
	saveEpoch                  uint64
	appLockHandler             AppLockHandler
	libraryHandler             LibraryHandler
	onQuickLock                func()
	onShowUnlock               func()
	runBackground              func(func())
	dispatchMain               func(func())
	restoreError               string
	recoveryLost               bool
	ignoringMouse, visible     bool
	opacity                    float64
}

// New 连接主窗口和已加载的状态。
func New(win *mygo.Window, state cfg.State, path string) *Controller {
	return &Controller{win: win, st: state, statePath: path}
}

// SetAppLockHooks 注入应用锁密钥操作、快速锁定和解锁界面显示回调。
func (a *Controller) SetAppLockHooks(handler AppLockHandler, onQuickLock func(), onShowUnlock func()) {
	a.appLockHandler = handler
	a.onQuickLock = onQuickLock
	a.onShowUnlock = onShowUnlock
}

// SetLibraryHandler 注入历史记录与收藏夹开关清理处理器。
func (a *Controller) SetLibraryHandler(handler LibraryHandler) {
	a.libraryHandler = handler
}

// SetAsyncRunner 配置后台任务与回主线程调度器，避免 Argon2id/钥匙串读写阻塞 UI 线程。
func (a *Controller) SetAsyncRunner(runBg, dispatchMain func(func())) {
	a.runBackground = runBg
	a.dispatchMain = dispatchMain
}

// InvalidateWindow 触发主窗口重绘。
func (a *Controller) InvalidateWindow() {
	if a.win != nil && !a.win.IsDestroyed() {
		a.win.Invalidate()
	}
}

// IsLocked 返回桌面控制器当前是否处于应用锁锁定状态。
func (a *Controller) IsLocked() bool {
	return a.locked
}

// HasDisplayEntry 报告当前是否存在托盘或隐藏/显示快捷键等恢复入口。
func (a *Controller) HasDisplayEntry() bool {
	return a.hasDisplayEntry()
}

// TriggerQuickLock 响应全局快速锁定事件；重复送达或已锁定时不解锁且不重复触发。
func (a *Controller) TriggerQuickLock() {
	if a.locked {
		if a.windowShown() {
			a.hideWindow()
		}
		return
	}
	if a.st.Settings != nil && !a.st.Settings.AppLockEnabled && a.onQuickLock == nil {
		return
	}
	if a.onQuickLock != nil {
		a.onQuickLock()
		return
	}
	a.LockForAppLock()
}

// LockForAppLock 立即锁定并隐藏浏览窗口，同时使进行中的后台设置保存失效。
// 若缺少可用的显示入口，仅显示独立解锁界面。
func (a *Controller) LockForAppLock() {
	a.locked = true
	a.saveEpoch++
	a.settingsOpen = false
	a.hideWindow()
	a.syncTrayMenu()
	if !a.hasDisplayEntry() {
		a.requestUnlockDisplay()
	}
}

// UnlockForAppLock 在独立密码验证通过后解除锁定，按原窗口配置与恢复规则恢复浏览窗口。
func (a *Controller) UnlockForAppLock(showMain bool) {
	a.locked = false
	a.setOpacity(a.st.Opacity)
	a.applyClickThrough()
	if showMain {
		a.showWindow()
	} else {
		a.syncTrayMenu()
	}
}

// SyncAppLockDisabled 在忘记密码确认重置后同步关闭应用锁及已清空的记录开关并注销快速锁定键。
func (a *Controller) SyncAppLockDisabled() {
	if a.st.Settings != nil {
		a.st.Settings.AppLockEnabled = false
		a.st.Settings.HistoryEnabled = false
		a.st.Settings.BookmarksEnabled = false
	}
	if a.keys != nil {
		a.keys.unregisterQuickLock()
	}
	a.locked = false
	a.save()
	a.syncTrayMenu()
}

func (a *Controller) hasDisplayEntry() bool {
	return a.trayAvailable || a.shortcutAvailable(cfg.ShortcutHidden)
}

func (a *Controller) requestUnlockDisplay() {
	if a.onShowUnlock != nil {
		a.onShowUnlock()
	}
}

// escalateUncertainLock 在钥匙串回滚结果不明时确保应用、窗口和会话真正进入锁定。
func (a *Controller) escalateUncertainLock() {
	if a.onQuickLock != nil {
		a.onQuickLock()
		return
	}
	a.LockForAppLock()
}

func (a *Controller) runBg(fn func()) {
	if a.runBackground != nil {
		a.runBackground(fn)
		return
	}
	fn()
}

func (a *Controller) runMain(fn func()) {
	if a.dispatchMain != nil {
		a.dispatchMain(fn)
		return
	}
	fn()
}

// Start 注册托盘和快捷键，返回应在窗口显示后报告的托盘错误。
func (a *Controller) Start() error {
	a.setOpacity(a.st.Opacity)
	trayErr := a.createTray(mygo.NewTray)
	if runtime.GOOS == "darwin" {
		a.CurrentSettings()
		a.keys = &shortcutManager{register: registerConfiguredShortcut}
		a.keys.actions = [4]func(){func() { a.changeOpacity(-cfg.OpacityStep) }, func() { a.changeOpacity(cfg.OpacityStep) }, a.toggleClickThrough, a.ToggleHidden}
		a.keys.quickLockAction = a.TriggerQuickLock
		for _, failure := range a.keys.startAll(a.st.Settings.Shortcuts, a.st.Settings.AppLockEnabled, a.st.Settings.EffectiveQuickLockShortcut()) {
			fmt.Fprintf(os.Stderr, "ghostfish: 快捷键注册失败：%s\n", failure)
		}
	} else {
		registered := a.registerHotkeys()
		a.registered = &registered
	}
	return trayErr
}

// ShowStartup 按已注册的恢复入口显示窗口。
func (a *Controller) ShowStartup() {
	var registered [4]bool
	if a.keys != nil {
		registered = a.keys.registered
	} else if a.registered != nil {
		registered = *a.registered
	}
	a.showStartupWindow(registered)
}

// FinishStartup 在窗口显示后报告托盘错误并安装原生拖动。
func (a *Controller) FinishStartup(trayErr error) {
	a.reportTrayFailure(trayErr)
	if err := a.installWindowDrag(); err != nil {
		fmt.Fprintf(os.Stderr, "ghostfish: 窗口拖动快捷键不可用：%v\n", err)
	}
	reportState(a.st)
}
