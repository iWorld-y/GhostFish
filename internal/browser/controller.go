// Package browser 管理标签页、网页导航和网站认证窗口。
package browser

import (
	"sync/atomic"
	"time"

	"ghostfish/internal/library"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// mediaController 抽象原生 WebView 的媒体暂停与恢复，便于隔离单元测试。
type mediaController interface {
	PauseAll(*mygo.Window)
	ResumeAll(*mygo.Window)
}

// Browser 持有浏览器运行状态，字段与回调均在主线程访问。
type Browser struct {
	win                           *mygo.Window
	tabs                          tabSet
	focusAddress, revealActiveTab bool
	pollTimer                     *time.Timer
	pollGeneration                uint64
	authHooks                     *authHooks
	openSettings                  func()
	media                         mediaController
	library                       *library.Manager
	libraryPanel                  libraryPanelState
	starNotice                    string
	runLibraryBg                  func(func())
	dispatchLibraryMain           func(func())
	locked                        atomic.Bool
	lockGeneration                atomic.Uint64

	signalsInit         bool
	lockedSig           *ui.Signal[bool]
	focusAddressSeqSig  *ui.Signal[uint64]
	revealActiveSeqSig  *ui.Signal[uint64]
	starNoticeSig       *ui.Signal[string]
	historyEnabledSig   *ui.Signal[bool]
	bookmarksEnabledSig *ui.Signal[bool]
	historyEntriesSig   *ui.Signal[[]library.HistoryEntry]
	historyErrSig       *ui.Signal[string]
	bookmarkEntriesSig  *ui.Signal[[]library.BookmarkEntry]
	bookmarkErrSig      *ui.Signal[string]
	libraryVersionSig   *ui.Signal[uint64]
}

// New 将浏览器连接到主窗口，并接收设置入口动作。
func New(win *mygo.Window, openSettings func()) *Browser {
	return &Browser{win: win, openSettings: openSettings, media: defaultMediaController()}
}

func (a *Browser) ensureSignals() {
	if a.signalsInit {
		return
	}
	a.signalsInit = true
	a.tabs.ensureSignals()
	a.libraryPanel.ensureSignals()
	a.lockedSig = ui.NewSignal(a.locked.Load())
	var focusSeq uint64
	if a.focusAddress {
		focusSeq = 1
	}
	a.focusAddressSeqSig = ui.NewSignal(focusSeq)
	var revealSeq uint64
	if a.revealActiveTab {
		revealSeq = 1
	}
	a.revealActiveSeqSig = ui.NewSignal(revealSeq)
	a.starNoticeSig = ui.NewSignal(a.starNotice)

	histOn, bookOn := false, false
	var histEntries []library.HistoryEntry
	var histErr string
	var bookEntries []library.BookmarkEntry
	var bookErr string
	if a.library != nil && !a.locked.Load() {
		histOn = a.library.HistoryEnabled()
		bookOn = a.library.BookmarksEnabled()
		if histOn {
			if entries, err := a.library.HistoryEntries(); err != nil {
				histErr = err.Error()
			} else {
				histEntries = entries
			}
		}
		if bookOn {
			if entries, err := a.library.BookmarkEntries(); err != nil {
				bookErr = err.Error()
			} else {
				bookEntries = entries
			}
		}
	}
	a.historyEnabledSig = ui.NewSignal(histOn)
	a.bookmarksEnabledSig = ui.NewSignal(bookOn)
	a.historyEntriesSig = ui.NewSignalFunc(histEntries, nil)
	a.historyErrSig = ui.NewSignal(histErr)
	a.bookmarkEntriesSig = ui.NewSignalFunc(bookEntries, nil)
	a.bookmarkErrSig = ui.NewSignal(bookErr)
	a.libraryVersionSig = ui.NewSignal(uint64(0))
}

func (a *Browser) lockedSignal() *ui.Signal[bool] {
	a.ensureSignals()
	return a.lockedSig
}

func (a *Browser) focusAddressSeqSignal() *ui.Signal[uint64] {
	a.ensureSignals()
	return a.focusAddressSeqSig
}

func (a *Browser) revealActiveSeqSignal() *ui.Signal[uint64] {
	a.ensureSignals()
	return a.revealActiveSeqSig
}

func (a *Browser) starNoticeSignal() *ui.Signal[string] {
	a.ensureSignals()
	return a.starNoticeSig
}

func (a *Browser) historyEnabledSignal() *ui.Signal[bool] {
	a.ensureSignals()
	return a.historyEnabledSig
}

func (a *Browser) bookmarksEnabledSignal() *ui.Signal[bool] {
	a.ensureSignals()
	return a.bookmarksEnabledSig
}

func (a *Browser) historyEntriesSignal() *ui.Signal[[]library.HistoryEntry] {
	a.ensureSignals()
	return a.historyEntriesSig
}

func (a *Browser) historyErrSignal() *ui.Signal[string] {
	a.ensureSignals()
	return a.historyErrSig
}

func (a *Browser) bookmarkEntriesSignal() *ui.Signal[[]library.BookmarkEntry] {
	a.ensureSignals()
	return a.bookmarkEntriesSig
}

func (a *Browser) bookmarkErrSignal() *ui.Signal[string] {
	a.ensureSignals()
	return a.bookmarkErrSig
}

func (a *Browser) libraryVersionSignal() *ui.Signal[uint64] {
	a.ensureSignals()
	return a.libraryVersionSig
}

func (a *Browser) requestFocusAddress() {
	a.focusAddress = true
	if a.signalsInit {
		a.focusAddressSeqSig.Set(a.focusAddressSeqSig.Peek() + 1)
	}
}

func (a *Browser) requestRevealActiveTab() {
	a.revealActiveTab = true
	if a.signalsInit {
		a.revealActiveSeqSig.Set(a.revealActiveSeqSig.Peek() + 1)
	}
}

func (a *Browser) setStarNotice(msg string) {
	a.starNotice = msg
	if a.signalsInit {
		a.starNoticeSig.Set(msg)
	}
}

// clearLibrarySignals 锁定或清理时清空界面保留的全部明文记录信号。
func (a *Browser) clearLibrarySignals() {
	if !a.signalsInit {
		return
	}
	a.historyEnabledSig.Set(false)
	a.bookmarksEnabledSig.Set(false)
	a.historyEntriesSig.Set(nil)
	a.historyErrSig.Set("")
	a.bookmarkEntriesSig.Set(nil)
	a.bookmarkErrSig.Set("")
	a.libraryVersionSig.Set(a.libraryVersionSig.Peek() + 1)
}

// RefreshLibrary 必须在主线程调用：在未锁定时将最新开关和解密记录同步到界面信号；
// 锁定期间直接清空明文信号，确保过期回调无法恢复列表。
func (a *Browser) RefreshLibrary() {
	if !a.signalsInit {
		return
	}
	if a.locked.Load() || a.library == nil {
		a.clearLibrarySignals()
		return
	}
	histOn := a.library.HistoryEnabled()
	bookOn := a.library.BookmarksEnabled()
	a.historyEnabledSig.Set(histOn)
	a.bookmarksEnabledSig.Set(bookOn)
	if histOn {
		if entries, err := a.library.HistoryEntries(); err != nil {
			a.historyEntriesSig.Set(nil)
			a.historyErrSig.Set(err.Error())
		} else {
			a.historyEntriesSig.Set(entries)
			a.historyErrSig.Set("")
		}
	} else {
		a.historyEntriesSig.Set(nil)
		a.historyErrSig.Set("")
	}
	if bookOn {
		if entries, err := a.library.BookmarkEntries(); err != nil {
			a.bookmarkEntriesSig.Set(nil)
			a.bookmarkErrSig.Set(err.Error())
		} else {
			a.bookmarkEntriesSig.Set(entries)
			a.bookmarkErrSig.Set("")
		}
	} else {
		a.bookmarkEntriesSig.Set(nil)
		a.bookmarkErrSig.Set("")
	}
	a.libraryVersionSig.Set(a.libraryVersionSig.Peek() + 1)
	if !histOn && !bookOn && a.libraryPanel.open {
		a.closeLibraryPanel()
	} else if a.libraryPanel.open {
		a.syncLibraryActiveTab()
	}
}

// SetLibraryRunner 配置记录读写使用的后台串行执行器与主线程回调调度器，避免在 UI 线程等待钥匙串或磁盘 I/O。
func (a *Browser) SetLibraryRunner(runBg, dispatchMain func(func())) {
	a.runLibraryBg = runBg
	a.dispatchLibraryMain = dispatchMain
}

func (a *Browser) runLibBg(fn func()) {
	if a.runLibraryBg != nil {
		a.runLibraryBg(fn)
		return
	}
	fn()
}

func (a *Browser) dispatchLibMain(fn func()) {
	if a.dispatchLibraryMain != nil {
		a.dispatchLibraryMain(fn)
		return
	}
	fn()
}

// SetLibrary 接入历史记录与收藏夹管理器，并在记录变更时投递到主线程更新界面信号。
func (a *Browser) SetLibrary(lib *library.Manager) {
	a.library = lib
	if lib != nil {
		lib.SetOnChange(func() {
			a.dispatchLibMain(func() {
				a.RefreshLibrary()
			})
		})
	}
	a.RefreshLibrary()
}

// LockSession 在应用锁定时暂停全部标签媒体、停止轮询、关闭列表面板，并取消待处理的导航与网站认证。
func (a *Browser) LockSession() {
	a.locked.Store(true)
	a.lockGeneration.Add(1)
	a.stopAddressPolling()
	a.closeLibraryPanel()
	a.setStarNotice("")
	a.clearLibrarySignals()
	for _, tab := range a.tabs.items {
		a.cancelTabAuth(tab)
		tab.beginNavigation()
		tab.pending = false
		wasLoading := tab.cancelPageLoad()
		if wasLoading && tab.view != nil {
			tab.view.Page().Stop()
		}
	}
	a.pauseAllMedia()
	if a.signalsInit {
		a.lockedSig.Set(true)
	}
}

// UnlockSession 在独立密码验证通过后解除媒体挂起并恢复地址轮询，不强制播放已暂停的媒体，也不自动展开旧列表。
func (a *Browser) UnlockSession() {
	a.locked.Store(false)
	a.resumeAllMedia()
	if a.win != nil && a.win.IsVisible() {
		a.startAddressPolling()
	}
	if a.signalsInit {
		a.lockedSig.Set(false)
	}
	a.RefreshLibrary()
}

// ResetToBlank 在忘记密码确认重置后丢弃所有旧标签页，重新打开一个空白标签页。
func (a *Browser) ResetToBlank() error {
	a.locked.Store(false)
	a.lockGeneration.Add(1)
	a.stopAddressPolling()
	a.closeLibraryPanel()
	a.setStarNotice("")
	a.clearLibrarySignals()
	for _, tab := range a.tabs.items {
		a.cancelTabAuth(tab)
		tab.beginNavigation()
		if tab.view != nil {
			view := tab.view
			tab.setView(nil)
			view.Destroy()
		}
	}
	a.tabs.reset()
	if a.signalsInit {
		a.lockedSig.Set(false)
	}
	if a.win != nil {
		if _, err := a.createTab(); err != nil {
			return err
		}
		a.FocusAddress()
	}
	return nil
}

func (a *Browser) pauseAllMedia() {
	ctrl := a.media
	if ctrl == nil {
		ctrl = defaultMediaController()
	}
	ctrl.PauseAll(a.win)
}

func (a *Browser) resumeAllMedia() {
	ctrl := a.media
	if ctrl == nil {
		ctrl = defaultMediaController()
	}
	ctrl.ResumeAll(a.win)
}

// Start 创建首个标签页并接入窗口生命周期。
func (a *Browser) Start() error {
	_, err := a.createTab()
	if err != nil {
		return err
	}
	a.win.OnShow(a.startAddressPolling)
	a.win.OnHide(a.stopAddressPolling)
	a.win.OnClosed(func() {
		a.stopAddressPolling()
		for _, item := range a.tabs.items {
			a.cancelTabAuth(item)
			item.beginNavigation()
		}
	})
	return nil
}

// FocusAddress 在空白首标签显示后聚焦地址输入。
func (a *Browser) FocusAddress() {
	if tab := a.tabs.active; tab != nil && tab.showsAddress() {
		mygo.App.Focus()
		a.win.Focus()
		a.requestFocusAddress()
	}
}

// LoadStartup 在系统控制入口注册后加载启动网址。
func (a *Browser) LoadStartup(target string) {
	if target != "" {
		a.startNavigation(a.tabs.active, target, true)
	}
}
