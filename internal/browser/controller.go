// Package browser 管理标签页、网页导航和网站认证窗口。
package browser

import (
	"sync/atomic"
	"time"

	"ghostfish/internal/library"

	"github.com/egoist/mygo"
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
}

// New 将浏览器连接到主窗口，并接收设置入口动作。
func New(win *mygo.Window, openSettings func()) *Browser {
	return &Browser{win: win, openSettings: openSettings, media: defaultMediaController()}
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

// SetLibrary 接入历史记录与收藏夹管理器，并在记录变更时以非阻塞方式刷新界面。
func (a *Browser) SetLibrary(lib *library.Manager) {
	a.library = lib
	if lib != nil {
		lib.SetOnChange(func() {
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}
}

// LockSession 在应用锁定时暂停全部标签媒体、停止轮询、关闭列表面板，并取消待处理的导航与网站认证。
func (a *Browser) LockSession() {
	a.locked.Store(true)
	a.lockGeneration.Add(1)
	a.stopAddressPolling()
	a.closeLibraryPanel()
	a.starNotice = ""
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
	if a.win != nil {
		a.win.Invalidate()
	}
}

// UnlockSession 在独立密码验证通过后解除媒体挂起并恢复地址轮询，不强制播放已暂停的媒体，也不自动展开旧列表。
func (a *Browser) UnlockSession() {
	a.locked.Store(false)
	a.resumeAllMedia()
	if a.win != nil && a.win.IsVisible() {
		a.startAddressPolling()
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// ResetToBlank 在忘记密码确认重置后丢弃所有旧标签页，重新打开一个空白标签页。
func (a *Browser) ResetToBlank() error {
	a.locked.Store(false)
	a.lockGeneration.Add(1)
	a.stopAddressPolling()
	a.closeLibraryPanel()
	a.starNotice = ""
	for _, tab := range a.tabs.items {
		a.cancelTabAuth(tab)
		tab.beginNavigation()
		if tab.view != nil {
			view := tab.view
			tab.view = nil
			view.Destroy()
		}
	}
	a.tabs = tabSet{}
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
		a.focusAddress = true
		a.win.Invalidate()
	}
}

// LoadStartup 在系统控制入口注册后加载启动网址。
func (a *Browser) LoadStartup(target string) {
	if target != "" {
		a.startNavigation(a.tabs.active, target, true)
	}
}
