package app

import (
	"errors"
	"path/filepath"
	"testing"

	"ghostfish/internal/applock"
	"ghostfish/internal/library"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func assertCleanSignalGraph(t *testing.T, tester *ui.Tester) {
	t.Helper()
	if u := tester.Untracked(); len(u) > 0 {
		t.Fatalf("untracked signal reads: %v", u)
	}
	if se := tester.StaticEffects(); len(se) > 0 {
		t.Fatalf("static effects detected: %v", se)
	}
	if ow := tester.OwnedWrites(); len(ow) > 0 {
		t.Fatalf("owned writes detected: %v", ow)
	}
}

type fakePageView struct {
	title *ui.Signal[string]
	addr  *ui.Signal[string]
}

func (f *fakePageView) View() {
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Text(f.title)
		ui.TextInput(f.addr).Label("地址栏")
	})
}

// TestSimpleMainViewTransitionsFromNotReadyToContent 验证非 macOS 入口在同一窗口内
// 从浏览器未就绪（nil）过渡到就绪后能及时挂载并显示内容。
func TestSimpleMainViewTransitionsFromNotReadyToContent(t *testing.T) {
	pagesSig := ui.NewSignal[viewRenderer](nil)
	tester := ui.NewTester(simpleMainView(pagesSig), 800, 600)
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("浏览器未就绪时不应渲染地址栏")
	}

	page := &fakePageView{
		title: ui.NewSignal("新标签页"),
		addr:  ui.NewSignal(""),
	}
	pagesSig.Set(page)
	tester.Frame()
	if _, ok := tester.Find("地址栏"); !ok {
		t.Fatal("浏览器就绪后同一窗口应立即显示地址栏")
	}
	if !tester.HasText("新标签页") {
		t.Fatalf("浏览器就绪后应显示标签标题：%v", tester.Texts())
	}
	assertCleanSignalGraph(t, tester)
}

// TestDarwinMainViewColdStartUnlockHideStaleAndRelock 在同一主窗口视图上验证：
// 受保护冷启动只挂载纯白解锁页、不创建网页不读记录；隐藏清空密码且迟到结果无效；
// 解锁后消费一次启动网址并切换内容；再次锁定后旧标题与旧内容彻底不可见。
func TestDarwinMainViewColdStartUnlockHideStaleAndRelock(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()

	// 预先启用应用锁并写入加密历史记录，验证冷启动解锁前不会读取记录。
	setupLock := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setupLock.CheckStartup()
	setupLib := library.New(library.Options{
		DataDir:          dir,
		Crypto:           setupLock,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
	})
	setupLock.AddObserver(setupLib.Observer())
	if _, _, _, err := setupLib.RecordVisit("https://secret.example.com/private", "Secret History"); err != nil {
		t.Fatal(err)
	}
	if err := setupLock.Enable("pw-main-view"); err != nil {
		t.Fatal(err)
	}

	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	libMgr := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
	})
	lockMgr.AddObserver(libMgr.Observer())

	rt := &darwinRuntime{
		statePath: filepath.Join(dir, "state.json"),
		lockMgr:   lockMgr,
		libMgr:    libMgr,
	}
	var startedTargets []string
	var browserCreated int
	fakePage := &fakePageView{
		title: ui.NewSignal("绝密网页标题"),
		addr:  ui.NewSignal("https://secret.example.com/private"),
	}

	mainHost := &fakeMainHost{}
	unlockHost := &fakeUnlockHost{events: &mainHost.events, syncRun: false, asyncMain: true}

	// 将主窗口壳的信号直接连到 Session 生命周期，完整复用 darwinRuntime.mainView()。
	sess := NewSession(lockMgr, rt.statePath, &darwinTestMainAdapter{
		fakeMainHost: mainHost,
		onStartMain: func(target string) error {
			browserCreated++
			startedTargets = append(startedTargets, target)
			rt.ensureViewSignals()
			rt.pagesSig.Set(fakePage)
			return nil
		},
		onLockMain: func() {
			rt.ensureViewSignals()
			rt.showUnlockSig.Set(true)
		},
		onUnlockMain: func(bool) {
			rt.ensureViewSignals()
			rt.showUnlockSig.Set(false)
		},
	}, &darwinTestUnlockAdapter{
		fakeUnlockHost: unlockHost,
		onShow: func() {
			rt.ensureViewSignals()
			rt.showUnlockSig.Set(true)
		},
		onClose: func() {
			rt.ensureViewSignals()
			rt.showUnlockSig.Set(false)
		},
	})
	t.Cleanup(sess.Release)
	rt.session = sess

	// 1. 先创建唯一主窗口视图，再启动会话（模拟真实冷启动时序）。
	tester := ui.NewTester(rt.mainView, 960, 720)
	tester.SetDark(true)
	if err := sess.Start(dir, "https://secret.example.com/private"); err != nil {
		t.Fatal(err)
	}
	// 执行后台 CheckStartup 及其主线程回调。
	for unlockHost.runOneBg() {
	}
	for unlockHost.runOneMain() {
	}
	tester.Frame()

	// 解锁前：深色模式下仍为纯白背景，不创建网页，不读取受保护记录。
	corner := tester.Image().RGBAAt(8, 8)
	if corner.R != 255 || corner.G != 255 || corner.B != 255 {
		t.Fatalf("受保护冷启动在深色模式下背景须为纯白，实际=%+v", corner)
	}
	if browserCreated != 0 || len(startedTargets) != 0 {
		t.Fatalf("解锁前不得创建浏览器或请求网址：created=%d targets=%v", browserCreated, startedTargets)
	}
	if _, err := libMgr.HistoryEntries(); !errors.Is(err, applock.ErrLocked) {
		t.Fatalf("解锁前不得读取受保护记录：err=%v", err)
	}
	if tester.HasText("绝密网页标题") || !tester.HasText("GhostFish 已锁定") {
		t.Fatalf("冷启动应只挂载解锁页：%v", tester.Texts())
	}

	// 2. 输入正确密码回车提交进入 Busy，随后隐藏主窗 -> 清空密码，迟到的后台验证结果无效。
	tester.Type("pw-main-view")
	tester.Key(0, ui.KeyEnter)
	if !tester.HasText("正在验证…") {
		t.Fatalf("提交后应显示验证中状态：%v", tester.Texts())
	}
	// 运行后台验证（产生待回主线程的成功结果），但在回到主线程前隐藏主窗口。
	unlockHost.runOneBg()
	sess.HandleUnlockHidden()
	tester.Frame()
	if sess.UnlockController().Password != "" || sess.UnlockController().Busy {
		t.Fatalf("隐藏后必须清空密码并结束忙碌态：pw=%q busy=%v", sess.UnlockController().Password, sess.UnlockController().Busy)
	}
	// 放行迟到的主线程回调：必须被丢弃，仍保持锁定且未创建浏览器。
	for unlockHost.runOneMain() {
	}
	tester.Frame()
	if !lockMgr.IsLocked() || browserCreated != 0 || tester.HasText("绝密网页标题") {
		t.Fatalf("迟到结果不得解锁或露出浏览器：locked=%v created=%d texts=%v", lockMgr.IsLocked(), browserCreated, tester.Texts())
	}

	// 3. 重新显示解锁页，输错密码按回车 -> 显示错误且重新聚焦；再输正确密码解锁。
	sess.RequestShowUnlock()
	tester.Frame()
	tester.Type("wrong-pw")
	tester.Key(0, ui.KeyEnter)
	for unlockHost.runOneBg() {
	}
	for unlockHost.runOneMain() {
	}
	tester.Frame()
	if !lockMgr.IsLocked() || sess.UnlockController().ErrorText == "" || !tester.Focused("独立密码") {
		t.Fatalf("错密后应报错并重聚焦密码框：locked=%v err=%q focused=%v", lockMgr.IsLocked(), sess.UnlockController().ErrorText, tester.Focused("独立密码"))
	}

	tester.Type("pw-main-view")
	tester.Key(0, ui.KeyEnter)
	for unlockHost.runOneBg() {
	}
	for unlockHost.runOneMain() {
	}
	tester.Frame()
	if lockMgr.IsLocked() || browserCreated != 1 || len(startedTargets) != 1 || startedTargets[0] != "https://secret.example.com/private" {
		t.Fatalf("解锁后应初始化浏览器并只消费一次启动网址：locked=%v created=%d targets=%v", lockMgr.IsLocked(), browserCreated, startedTargets)
	}
	if !tester.HasText("绝密网页标题") || tester.HasText("GhostFish 已锁定") {
		t.Fatalf("解锁后同一主窗口应切到浏览器视图：%v", tester.Texts())
	}

	// 4. 运行中快速锁定再显示：同一窗口立刻切回纯白解锁页，旧网页标题和地址栏彻底消失。
	sess.HandleQuickLock()
	sess.RequestShowUnlock()
	tester.Frame()
	if tester.HasText("绝密网页标题") {
		t.Fatalf("锁定再显示不得露出旧网页标题：%v", tester.Texts())
	}
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("锁定再显示不得露出旧地址栏")
	}
	if !tester.HasText("GhostFish 已锁定") {
		t.Fatalf("锁定再显示应渲染解锁页：%v", tester.Texts())
	}
	relockCorner := tester.Image().RGBAAt(8, 8)
	if relockCorner.R != 255 || relockCorner.G != 255 || relockCorner.B != 255 {
		t.Fatalf("锁定再显示背景须保持纯白：%+v", relockCorner)
	}

	assertCleanSignalGraph(t, tester)
}

type darwinTestMainAdapter struct {
	*fakeMainHost
	onStartMain  func(string) error
	onLockMain   func()
	onUnlockMain func(bool)
}

func (a *darwinTestMainAdapter) StartMain(target string) error {
	if err := a.fakeMainHost.StartMain(target); err != nil {
		return err
	}
	if a.onStartMain != nil {
		return a.onStartMain(target)
	}
	return nil
}

func (a *darwinTestMainAdapter) LockMain() {
	a.fakeMainHost.LockMain()
	if a.onLockMain != nil {
		a.onLockMain()
	}
}

func (a *darwinTestMainAdapter) UnlockMain(show bool) {
	a.fakeMainHost.UnlockMain(show)
	if a.onUnlockMain != nil {
		a.onUnlockMain(show)
	}
}

type darwinTestUnlockAdapter struct {
	*fakeUnlockHost
	onShow  func()
	onClose func()
}

func (u *darwinTestUnlockAdapter) ShowUnlock(ctrl *UnlockViewController, coldStart bool, onClose func()) {
	u.fakeUnlockHost.ShowUnlock(ctrl, coldStart, onClose)
	if u.onShow != nil {
		u.onShow()
	}
}

func (u *darwinTestUnlockAdapter) CloseUnlock() {
	u.fakeUnlockHost.CloseUnlock()
	if u.onClose != nil {
		u.onClose()
	}
}

// TestUnlockViewContinuousTransitionsOnSingleTester 在同一解锁视图实例上连续切换
// 启动错误重试、验证中、密码错误、重置确认、重置失败继续清理等全部界面状态。
func TestUnlockViewContinuousTransitionsOnSingleTester(t *testing.T) {
	ctrl := &UnlockViewController{}
	retryCalls := 0
	resetCalls := 0
	ctrl.OnRetry = func() {
		retryCalls++
		ctrl.Busy = true
		ctrl.Sync()
	}
	ctrl.OnReset = func() {
		resetCalls++
	}
	ctrl.Prepare(applock.StartupStatus{
		NeedsUnlock:   true,
		KeychainError: errors.New("keychain locked"),
		Message:       "无法访问系统钥匙串，请解锁后重试。",
	})

	tester := ui.NewTester(ctrl.View, 640, 480)
	if !tester.HasText("无法访问系统钥匙串") || !tester.HasText("重试") {
		t.Fatalf("应显示启动错误与重试入口：%v", tester.Texts())
	}

	// 点击重试进入 Busy，随后恢复正常密码输入页。
	if err := tester.Click("重试"); err != nil {
		t.Fatal(err)
	}
	if retryCalls != 1 || !ctrl.Busy {
		t.Fatalf("点击重试应进入忙碌态：calls=%d busy=%v", retryCalls, ctrl.Busy)
	}
	ctrl.Prepare(applock.StartupStatus{NeedsUnlock: true})
	tester.Frame()
	if tester.HasText("重试") || !tester.Focused("独立密码") {
		t.Fatalf("恢复正常密码页后应隐藏重试并聚焦密码框：focused=%v texts=%v", tester.Focused("独立密码"), tester.Texts())
	}

	// 空密码回车报错并保持焦点。
	tester.Key(0, ui.KeyEnter)
	if !tester.HasText("请输入独立密码。") || !tester.Focused("独立密码") {
		t.Fatalf("空密码提交应显示错误并保持聚焦：texts=%v", tester.Texts())
	}

	// 原地进入重置确认 -> 确认重置 -> 模拟重置失败切到“继续清理并重置”。
	if err := tester.Click("忘记密码？"); err != nil {
		t.Fatal(err)
	}
	if !tester.HasText("确认清空并重置") {
		t.Fatalf("应切到重置确认页：%v", tester.Texts())
	}
	if err := tester.Click("确认清空并重置"); err != nil {
		t.Fatal(err)
	}
	if resetCalls != 1 || !tester.HasText("正在清空数据并重置…") {
		t.Fatalf("确认重置后应显示忙碌状态：calls=%d texts=%v", resetCalls, tester.Texts())
	}
	ctrl.Busy = false
	ctrl.NeedsResetCompletion = true
	ctrl.ErrorText = "重置未完成：disk full"
	ctrl.Sync()
	tester.Frame()
	if !tester.HasText("继续清理并重置") || !tester.HasText("重置未完成：disk full") {
		t.Fatalf("重置失败后应显示继续清理按钮与错误：%v", tester.Texts())
	}

	assertCleanSignalGraph(t, tester)
}
