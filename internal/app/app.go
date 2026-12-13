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
		return
	}
	// 单实例锁已获取，且后台 CheckStartup 的主线程回调不会早于当前函数返回执行；
	// 先创建唯一主窗口外壳、托盘与窗口快捷键，验证通过前绝不初始化浏览器或网页。
	rt.initMainShell(state)
}

type viewRenderer interface {
	View()
}

func simpleMainView(contentSig *ui.Signal[viewRenderer]) func() {
	return func() {
		ui.Dynamic(func() {
			if v := contentSig.Get(); v != nil {
				v.View()
			}
		})
	}
}

// startWithoutAppLock 保留 Windows 和 Linux 的原有启动与运行行为。
func startWithoutAppLock(target string) {
	path := stateFilePath()
	state := cfg.LoadState(path, false)
	pagesSig := ui.NewSignal[viewRenderer](nil)
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "GhostFish", Hidden: true, Width: 960, Height: 720, StateKey: "main", AlwaysOnTop: true,
		Opacity: state.Opacity, BackgroundColor: "light-dark(#f5f5f7, #1e1e1e)", TitleBarStyle: mygo.TitleBarHidden,
		Content: ui.View(simpleMainView(pagesSig)),
	})
	controls := desktop.New(win, state, path)
	pages := browser.New(win, nil)
	if err := pages.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", err)
		win.Close()
		return
	}
	pagesSig.Set(pages)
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

	mainWin              *mygo.Window
	controls             *desktop.Controller
	dialog               *settings.Controller
	pages                *browser.Browser
	trayErr              error
	startupFinished      bool
	pendingTemporaryShow bool

	showUnlockSig *ui.Signal[bool]
	pagesSig      *ui.Signal[viewRenderer]
	dialogSig     *ui.Signal[viewRenderer]
}

func (r *darwinRuntime) pagesRenderer() viewRenderer {
	if r.pages == nil {
		return nil
	}
	return r.pages
}

func (r *darwinRuntime) dialogRenderer() viewRenderer {
	if r.dialog == nil {
		return nil
	}
	return r.dialog
}

func (r *darwinRuntime) ensureViewSignals() {
	if r.showUnlockSig == nil {
		r.showUnlockSig = ui.NewSignal(r.showingUnlock())
	}
	if r.pagesSig == nil {
		r.pagesSig = ui.NewSignal[viewRenderer](r.pagesRenderer())
	}
	if r.dialogSig == nil {
		r.dialogSig = ui.NewSignal[viewRenderer](r.dialogRenderer())
	}
}

func (r *darwinRuntime) syncMainView() {
	r.ensureViewSignals()
	if r.pages != nil {
		r.pagesSig.Set(r.pages)
	} else {
		r.pagesSig.Set(nil)
	}
	if r.dialog != nil {
		r.dialogSig.Set(r.dialog)
	} else {
		r.dialogSig.Set(nil)
	}
	r.showUnlockSig.Set(r.showingUnlock())
}

func (r *darwinRuntime) mainView() {
	r.ensureViewSignals()
	ui.Show(r.showUnlockSig, func() {
		r.session.UnlockController().View()
	}, func() {
		ui.Dynamic(func() {
			if b := r.pagesSig.Get(); b != nil {
				b.View()
			}
		})
		ui.Dynamic(func() {
			if d := r.dialogSig.Get(); d != nil {
				d.View()
			}
		})
	})
}

// initMainShell 创建唯一的主窗口外壳（初始隐藏）并提前接通托盘与窗口快捷键。
// 验证通过前不创建 Browser、WebView，也不触发任何网页请求或受保护记录读取。
func (r *darwinRuntime) initMainShell(state cfg.State) {
	if state.Settings == nil {
		defaults := cfg.DefaultSettings()
		state.Settings = &defaults
	}
	r.ensureViewSignals()
	win := mygo.NewWindow(mygo.WindowOptions{
		Title: "GhostFish", Hidden: true, Width: 960, Height: 720, StateKey: "main", AlwaysOnTop: true,
		Opacity: state.Opacity, BackgroundColor: "light-dark(#f5f5f7, #1e1e1e)", TitleBarStyle: mygo.TitleBarHidden,
		Content: ui.View(r.mainView),
	})
	controls := desktop.New(win, state, r.statePath)
	controls.SetAppLockHooks(r.lockMgr, r.session.HandleQuickLock, r.session.RequestShowUnlock)
	controls.SetAppLockDisplayHooks(r.session.HandleUnlockHidden, func() {
		r.pendingTemporaryShow = true
		r.session.RequestShowUnlockTemporary()
	})
	controls.SetLibraryHandler(r.libMgr)
	controls.SetAsyncRunner(func(fn func()) { go fn() }, mygo.RunOnMain)

	win.OnShow(func() {
		r.session.HandleMainWindowShown()
	})
	win.OnClose(func(e *mygo.CloseEvent) {
		if r.session.IsResetRunning() {
			e.PreventDefault()
			r.session.MarkQuitAfterReset()
			controls.HideLockedWindow()
			return
		}
		if r.showingUnlock() {
			r.session.HandleUnlockClosed()
		}
	})

	r.mainWin = win
	r.controls = controls
	r.trayErr = controls.Start()
}

func (r *darwinRuntime) showingUnlock() bool {
	if r.lockMgr != nil && r.lockMgr.IsLocked() {
		return true
	}
	if r.session != nil && r.session.IsUnlockActive() {
		return true
	}
	return r.pages == nil
}

func (r *darwinRuntime) finishStartupOnce() {
	if r.startupFinished || r.controls == nil {
		return
	}
	r.startupFinished = true
	r.controls.FinishStartup(r.trayErr)
}

func (r *darwinRuntime) StartMain(target string) error {
	if r.mainWin == nil || r.controls == nil {
		r.initMainShell(cfg.LoadState(r.statePath, true))
	}
	// 以钥匙串和应用锁实际启用状态以及待清理隔离状态同步设置显示值，不重复注册托盘与已有快捷键。
	histOn, bookOn := false, false
	if r.libMgr != nil {
		histOn = r.libMgr.HistoryEnabled()
		bookOn = r.libMgr.BookmarksEnabled()
	}
	r.controls.SyncAppLockState(r.lockMgr.Enabled(), histOn, bookOn)

	win := r.mainWin
	dialog := settings.New(r.controls)
	pages := browser.New(win, dialog.Open)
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
	pages.SetLibrary(r.libMgr)
	// ReloadForSnapshot 更新内存后会通过 lib.notifyChange -> SetOnChange -> dispatchLibraryMain 刷新界面信号。
	scheduleInitialLibraryReload(r.libWorker, r.libMgr, nil)
	if err := pages.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", err)
		win.Close()
		return err
	}
	r.dialog = dialog
	r.pages = pages
	r.syncMainView()

	pages.LoadStartup(target)
	// 先结束任何临时 100% 解锁显示并恢复保存的不透明度，再切换主窗口进入浏览界面。
	r.controls.UnlockColdStart()
	pages.FocusAddress()
	r.finishStartupOnce()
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
	r.syncMainView()
}

func (r *darwinRuntime) UnlockMain(showMain bool) {
	// 网页出现前必须先结束临时 100% 解锁显示并恢复当前保存的不透明度。
	if r.controls != nil {
		r.controls.EndTemporaryUnlock()
	}
	if r.pages != nil {
		r.pages.UnlockSession()
	}
	r.syncMainView()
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

func (r *darwinRuntime) ShowUnlock(_ *UnlockViewController, _ bool, _ func()) {
	temporary := r.pendingTemporaryShow
	r.pendingTemporaryShow = false
	r.syncMainView()
	if r.controls != nil {
		r.controls.ShowLockedWindow(temporary)
	}
	r.finishStartupOnce()
}

func (r *darwinRuntime) InvalidateUnlock() {
	if r.session != nil {
		r.session.UnlockController().Sync()
	}
	r.syncMainView()
}

// CloseUnlock 在单主窗模式下只刷新内容切换回浏览界面，绝不关闭主窗口。
func (r *darwinRuntime) CloseUnlock() {
	r.syncMainView()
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
