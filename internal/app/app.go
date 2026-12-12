// Package app 组装浏览器、设置、应用锁和桌面组件，并管理应用启动。
package app

import (
	"fmt"
	"os"
	"runtime"
	"sync"

	"ghostfish/internal/applock"
	"ghostfish/internal/browser"
	cfg "ghostfish/internal/config"
	"ghostfish/internal/desktop"
	"ghostfish/internal/library"
	"ghostfish/internal/settings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// Run 启动应用主循环，返回框架报告的错误。
func Run(target string) error {
	mygo.App.SetName("GhostFish")
	mygo.App.WhenReady(func() { start(target) })
	return mygo.App.Run()
}

// start 按平台组装应用：macOS 先完成单实例和应用锁核对，再初始化浏览器窗口；
// Windows 和 Linux 保持原有启动顺序。
func start(target string) {
	if runtime.GOOS != "darwin" {
		startWithoutAppLock(target)
		return
	}
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	dir := userDataDir()
	path := ""
	if dir != "" {
		path = stateFilePath()
	}
	state := cfg.LoadState(path, true)
	hintEnabled := state.Settings != nil && state.Settings.AppLockEnabled
	histEnabled := state.Settings != nil && state.Settings.HistoryEnabled
	bookEnabled := state.Settings != nil && state.Settings.BookmarksEnabled
	lockMgr := applock.New(applock.Options{
		DataDir:           dir,
		Secrets:           mygo.Secrets,
		ConfigHintEnabled: hintEnabled,
	})
	libMgr := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   histEnabled,
		BookmarksEnabled: bookEnabled,
	})
	lockMgr.AddObserver(libMgr.Observer())

	rt := &darwinRuntime{
		statePath: path,
		lockMgr:   lockMgr,
		libMgr:    libMgr,
		libWorker: newOrderedWorker(),
	}
	session := NewSession(lockMgr, path, rt, rt)
	rt.session = session
	lockMgr.AddObserver(applock.Observer{
		OnUncertainLock: func(uint64) {
			mygo.RunOnMain(session.HandleUncertainLock)
		},
	})

	offSuspend := mygo.Power.OnSuspend(func() {
		mygo.RunOnMain(session.HandleSuspend)
	})
	offResume := mygo.Power.OnResume(func() {
		mygo.RunOnMain(session.HandleResume)
	})
	mygo.App.OnWillQuit(func(*mygo.QuitEvent) {
		offSuspend()
		offResume()
		rt.libWorker.close()
		session.Release()
	})

	if err := session.Start(dir, target); err != nil {
		mygo.App.Quit()
	}
}

// startWithoutAppLock 保留 Windows 和 Linux 的原有启动与运行行为。
func startWithoutAppLock(target string) {
	path := stateFilePath()
	state := cfg.LoadState(path, false)
	var pages *browser.Browser
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "GhostFish", Hidden: true, Width: 960, Height: 720, StateKey: "main", AlwaysOnTop: true,
		Opacity: state.Opacity, BackgroundColor: "light-dark(#f5f5f7, #1e1e1e)", TitleBarStyle: mygo.TitleBarHidden,
		Content: ui.View(func(c *ui.Context) {
			pages.View(c)
		}),
	})
	controls := desktop.New(win, state, path)
	pages = browser.New(win, nil)
	if err := pages.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", err)
		win.Close()
		return
	}
	trayErr := controls.Start()
	pages.LoadStartup(target)
	controls.ShowStartup()
	pages.FocusAddress()
	controls.FinishStartup(trayErr)
}

type orderedWorker struct {
	mu     sync.Mutex
	cond   *sync.Cond
	queue  []func()
	closed bool
	done   chan struct{}
}

func newOrderedWorker() *orderedWorker {
	w := &orderedWorker{done: make(chan struct{})}
	w.cond = sync.NewCond(&w.mu)
	go w.run()
	return w
}

func (w *orderedWorker) run() {
	defer close(w.done)
	for {
		w.mu.Lock()
		for len(w.queue) == 0 && !w.closed {
			w.cond.Wait()
		}
		if len(w.queue) == 0 && w.closed {
			w.mu.Unlock()
			return
		}
		fn := w.queue[0]
		w.queue[0] = nil
		w.queue = w.queue[1:]
		if len(w.queue) == 0 {
			w.queue = nil
		}
		w.mu.Unlock()
		fn()
	}
}

func (w *orderedWorker) enqueue(fn func()) {
	if w == nil || fn == nil {
		return
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return
	}
	w.queue = append(w.queue, fn)
	w.cond.Signal()
	w.mu.Unlock()
}

func (w *orderedWorker) isClosed() bool {
	if w == nil {
		return true
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	return closed
}

// close 停止接收新任务，等待全部已入队任务按 FIFO 顺序完成后返回。
// 队列内任务不得同步阻塞等待主线程，避免正常退出时与 OnWillQuit 发生互等。
func (w *orderedWorker) close() {
	if w == nil {
		return
	}
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		w.cond.Broadcast()
	}
	w.mu.Unlock()
	<-w.done
}

// scheduleInitialLibraryReload 将启动首次记录加载放到串行后台队列执行，
// 绑定入队时的会话与类别代次，完成后通知界面刷新且不覆盖新会话。
func scheduleInitialLibraryReload(worker *orderedWorker, libMgr *library.Manager, onUpdated func()) {
	if worker == nil || libMgr == nil {
		return
	}
	sess, histEpoch, bookEpoch := libMgr.Snapshot()
	worker.enqueue(func() {
		updated, _ := libMgr.ReloadForSnapshot(sess, histEpoch, bookEpoch)
		if updated && onUpdated != nil && !worker.isClosed() {
			onUpdated()
		}
	})
}

type darwinRuntime struct {
	statePath string
	lockMgr   *applock.Manager
	libMgr    *library.Manager
	libWorker *orderedWorker
	session   *Session

	mainWin     *mygo.Window
	controls    *desktop.Controller
	dialog      *settings.Controller
	pages       *browser.Browser
	unlockWin   *mygo.Window
	closingLock bool
}

func (r *darwinRuntime) StartMain(target string) error {
	state := cfg.LoadState(r.statePath, true)
	if state.Settings == nil {
		defaults := cfg.DefaultSettings()
		state.Settings = &defaults
	}
	// 以钥匙串和应用锁实际启用状态以及待清理隔离状态同步普通设置显示值；
	// 首次记录读取在接入界面刷新通知后放到后台串行队列执行，避免在 UI 主线程等待钥匙串。
	state.Settings.AppLockEnabled = r.lockMgr.Enabled()
	if r.libMgr != nil {
		state.Settings.HistoryEnabled = r.libMgr.HistoryEnabled()
		state.Settings.BookmarksEnabled = r.libMgr.BookmarksEnabled()
	}

	var pages *browser.Browser
	var dialog *settings.Controller
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "GhostFish", Hidden: true, Width: 960, Height: 720, StateKey: "main", AlwaysOnTop: true,
		Opacity: state.Opacity, BackgroundColor: "light-dark(#f5f5f7, #1e1e1e)", TitleBarStyle: mygo.TitleBarHidden,
		Content: ui.View(func(c *ui.Context) {
			pages.View(c)
			dialog.View(c)
		}),
	})
	controls := desktop.New(win, state, r.statePath)
	controls.SetAppLockHooks(r.lockMgr, r.session.HandleQuickLock, r.session.RequestShowUnlock)
	controls.SetLibraryHandler(r.libMgr)
	controls.SetAsyncRunner(func(fn func()) { go fn() }, mygo.RunOnMain)
	dialog = settings.New(controls)
	pages = browser.New(win, dialog.Open)
	pages.SetLibrary(r.libMgr)
	// 使用非阻塞 win.Update 投递主线程 UI 回调，避免 OnWillQuit 调用 libWorker.close() 时与主线程互等。
	dispatchLibraryMain := func(fn func()) {
		if fn == nil || r.libWorker.isClosed() {
			return
		}
		win.Update(func() {
			if r.libWorker.isClosed() || win.IsDestroyed() {
				return
			}
			fn()
		})
	}
	pages.SetLibraryRunner(r.libWorker.enqueue, dispatchLibraryMain)
	scheduleInitialLibraryReload(r.libWorker, r.libMgr, func() {
		win.Invalidate()
	})
	if err := pages.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", err)
		win.Close()
		return err
	}
	// 主窗口显示事件二次把关：锁定期间即使系统尝试恢复主窗口，也立即隐藏并引导至解锁界面。
	win.OnShow(func() {
		r.session.HandleMainWindowShown()
	})
	r.mainWin = win
	r.controls = controls
	r.dialog = dialog
	r.pages = pages

	trayErr := controls.Start()
	pages.LoadStartup(target)
	controls.ShowStartup()
	pages.FocusAddress()
	controls.FinishStartup(trayErr)
	return nil
}

func (r *darwinRuntime) MainVisible() bool {
	return r.mainWin != nil && r.mainWin.IsVisible()
}

func (r *darwinRuntime) HasDisplayEntry() bool {
	return r.controls != nil && r.controls.HasDisplayEntry()
}

func (r *darwinRuntime) LockMain() {
	if r.pages != nil {
		r.pages.LockSession()
	}
	if r.controls != nil {
		r.controls.LockForAppLock()
	}
}

func (r *darwinRuntime) UnlockMain(showMain bool) {
	if r.pages != nil {
		r.pages.UnlockSession()
	}
	if r.controls != nil {
		r.controls.UnlockForAppLock(showMain)
	}
}

func (r *darwinRuntime) ResetMainToBlank() error {
	if r.pages == nil {
		return nil
	}
	return r.pages.ResetToBlank()
}

func (r *darwinRuntime) CloseSettings() {
	if r.dialog != nil && r.dialog.IsOpen() {
		r.dialog.Close()
	}
}

func (r *darwinRuntime) SyncAppLockDisabled() {
	if r.controls != nil {
		r.controls.SyncAppLockDisabled()
	}
}

func (r *darwinRuntime) ShowUnlock(ctrl *UnlockViewController, _ bool, onClose func()) {
	if r.unlockWin != nil && !r.unlockWin.IsDestroyed() {
		r.unlockWin.SetOpacity(1.0)
		r.unlockWin.SetIgnoreMouseEvents(false)
		r.unlockWin.Show()
		mygo.App.Focus()
		r.unlockWin.Focus()
		r.unlockWin.Invalidate()
		return
	}
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "GhostFish — 解锁", Width: 420, Height: 340, AlwaysOnTop: true,
		Opacity: 1.0, BackgroundColor: "light-dark(#f5f5f7, #1e1e1e)",
		Content: ui.View(ctrl.View),
	})
	win.SetOpacity(1.0)
	win.SetIgnoreMouseEvents(false)
	win.OnClosed(func() {
		if r.unlockWin == win {
			r.unlockWin = nil
		}
		if !r.closingLock && onClose != nil {
			onClose()
		}
	})
	r.unlockWin = win
	win.Show()
	mygo.App.Focus()
	win.Focus()
}

func (r *darwinRuntime) InvalidateUnlock() {
	if r.unlockWin != nil && !r.unlockWin.IsDestroyed() {
		r.unlockWin.Invalidate()
	}
}

func (r *darwinRuntime) CloseUnlock() {
	if r.unlockWin == nil {
		return
	}
	win := r.unlockWin
	r.unlockWin = nil
	r.closingLock = true
	win.Close()
	r.closingLock = false
}

func (r *darwinRuntime) Quit() {
	mygo.App.Quit()
}

func (r *darwinRuntime) DispatchMain(fn func()) {
	mygo.RunOnMain(fn)
}

func (r *darwinRuntime) RunBackground(fn func()) {
	go fn()
}
