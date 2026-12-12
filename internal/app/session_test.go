package app

import (
	"errors"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ghostfish/internal/applock"
	cfg "ghostfish/internal/config"
	"ghostfish/internal/library"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type memSecrets struct {
	items  map[string][]byte
	getErr error
}

func newMemSecrets() *memSecrets {
	return &memSecrets{items: make(map[string][]byte)}
}

func (s *memSecrets) Get(k string) ([]byte, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
	v, ok := s.items[k]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *memSecrets) Set(k string, v []byte) error {
	s.items[k] = append([]byte(nil), v...)
	return nil
}

func (s *memSecrets) Delete(k string) error {
	delete(s.items, k)
	return nil
}

type fakeMainHost struct {
	events          []string
	startedTargets  []string
	visible         bool
	locked          bool
	settingsOpen    bool
	noDisplayEntry  bool
	disabledSynced  int
	resetBlankCalls int
}

func (f *fakeMainHost) StartMain(target string) error {
	f.events = append(f.events, "start_main")
	f.startedTargets = append(f.startedTargets, target)
	f.visible = true
	return nil
}

func (f *fakeMainHost) MainVisible() bool     { return f.visible }
func (f *fakeMainHost) HasDisplayEntry() bool { return !f.noDisplayEntry }

func (f *fakeMainHost) LockMain() {
	f.events = append(f.events, "lock_main")
	f.locked = true
	f.visible = false
}

func (f *fakeMainHost) UnlockMain(showMain bool) {
	f.events = append(f.events, "unlock_main")
	f.locked = false
	if showMain {
		f.visible = true
	}
}

func (f *fakeMainHost) ResetMainToBlank() error {
	f.events = append(f.events, "reset_blank")
	f.resetBlankCalls++
	return nil
}

func (f *fakeMainHost) CloseSettings() {
	if f.settingsOpen {
		f.events = append(f.events, "close_settings")
		f.settingsOpen = false
	}
}

func (f *fakeMainHost) SyncAppLockDisabled() {
	f.events = append(f.events, "sync_disabled")
	f.disabledSynced++
}

type fakeUnlockHost struct {
	events      *[]string
	shownCount  int
	closedCount int
	quitCount   int
	lastOnClose func()
	visible     bool
	lastCold    bool
	bgQueue     []func()
	mainQueue   []func()
	syncRun     bool
	asyncMain   bool
}

func (u *fakeUnlockHost) ShowUnlock(_ *UnlockViewController, coldStart bool, onClose func()) {
	*u.events = append(*u.events, "show_unlock")
	u.shownCount++
	u.visible = true
	u.lastCold = coldStart
	u.lastOnClose = onClose
}

func (u *fakeUnlockHost) simulateUserClose() {
	u.visible = false
	if u.lastOnClose != nil {
		u.lastOnClose()
	}
}

func (u *fakeUnlockHost) InvalidateUnlock() {}

func (u *fakeUnlockHost) CloseUnlock() {
	*u.events = append(*u.events, "close_unlock")
	u.closedCount++
	u.visible = false
}

func (u *fakeUnlockHost) Quit() {
	*u.events = append(*u.events, "quit")
	u.quitCount++
}

func (u *fakeUnlockHost) DispatchMain(fn func()) {
	if !u.asyncMain {
		fn()
		return
	}
	u.mainQueue = append(u.mainQueue, fn)
}

func (u *fakeUnlockHost) RunBackground(fn func()) {
	if u.syncRun {
		fn()
		return
	}
	u.bgQueue = append(u.bgQueue, fn)
}

func (u *fakeUnlockHost) runOneBg() bool {
	if len(u.bgQueue) == 0 {
		return false
	}
	fn := u.bgQueue[0]
	u.bgQueue = u.bgQueue[1:]
	fn()
	return true
}

func (u *fakeUnlockHost) runOneMain() bool {
	if len(u.mainQueue) == 0 {
		return false
	}
	fn := u.mainQueue[0]
	u.mainQueue = u.mainQueue[1:]
	fn()
	return true
}

func newLockedTestSession(t *testing.T, dir string, store *memSecrets) (*Session, *applock.Manager, *fakeMainHost, *fakeUnlockHost) {
	t.Helper()
	statePath := filepath.Join(dir, "state.json")
	mgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	main := &fakeMainHost{}
	unlock := &fakeUnlockHost{events: &main.events, syncRun: true}
	sess := NewSession(mgr, statePath, main, unlock)
	t.Cleanup(sess.Release)
	return sess, mgr, main, unlock
}

func TestStartupLockedDelaysBrowserAndConsumesTargetOnce(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()

	// 先启用应用锁。
	setup := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setup.CheckStartup()
	if err := setup.Enable("pw-start"); err != nil {
		t.Fatal(err)
	}

	// 带启动网址启动：验证通过前不得初始化浏览器。
	sess, _, main, unlock := newLockedTestSession(t, dir, store)
	if err := sess.Start(dir, "https://example.com/private"); err != nil {
		t.Fatal(err)
	}
	if len(main.startedTargets) != 0 || !unlock.visible {
		t.Fatalf("验证前不应启动浏览器：targets=%v unlockVisible=%v", main.startedTargets, unlock.visible)
	}

	// 同目录重复启动在 Unix/macOS 平台必须被阻止。
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		sess2, _, main2, _ := newLockedTestSession(t, dir, store)
		if err := sess2.Start(dir, "https://example.com/bypass"); !errors.Is(err, applock.ErrInstanceRunning) {
			t.Fatalf("重复启动应被拒绝，got %v", err)
		}
		if len(main2.startedTargets) != 0 {
			t.Fatal("第二个实例不得启动浏览器")
		}
	}

	// 输错密码不进入浏览器且清空密码框。
	ctrl := sess.UnlockController()
	ctrl.Password = "wrong"
	ctrl.Submit()
	if len(main.startedTargets) != 0 || ctrl.Password != "" || ctrl.ErrorText == "" {
		t.Fatalf("错误密码后状态异常：targets=%v pw=%q err=%q", main.startedTargets, ctrl.Password, ctrl.ErrorText)
	}

	// 输入正确密码：先创建主窗口，再关闭解锁窗口，且启动网址只消费一次。
	ctrl.Password = "pw-start"
	ctrl.Submit()
	if len(main.startedTargets) != 1 || main.startedTargets[0] != "https://example.com/private" {
		t.Fatalf("解锁后应只导航一次启动网址：%v", main.startedTargets)
	}
	if unlock.visible {
		t.Fatal("解锁成功后应关闭解锁窗口")
	}
	// 验证先 start_main 再 close_unlock（防止触发最后一个窗口关闭即退出）。
	startIdx, closeIdx := -1, -1
	for i, ev := range main.events {
		if ev == "start_main" {
			startIdx = i
		}
		if ev == "close_unlock" {
			closeIdx = i
		}
	}
	if startIdx < 0 || closeIdx < 0 || startIdx > closeIdx {
		t.Fatalf("冷启动顺序错误，应先建主窗口再关解锁窗口：%v", main.events)
	}

	// 再次锁定并解锁不会重新导航启动网址。
	sess.HandleQuickLock()
	sess.RequestShowUnlock()
	ctrl.Password = "pw-start"
	ctrl.Submit()
	if len(main.startedTargets) != 1 {
		t.Fatalf("运行中解锁不应重复执行启动导航：%v", main.startedTargets)
	}
}

func TestClosingColdStartUnlockWindowQuitsApp(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()
	setup := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setup.CheckStartup()
	if err := setup.Enable("pw-1"); err != nil {
		t.Fatal(err)
	}

	sess, _, main, unlock := newLockedTestSession(t, dir, store)
	if err := sess.Start(dir, ""); err != nil {
		t.Fatal(err)
	}
	// 模拟关闭冷启动解锁窗口。
	unlock.lastOnClose()
	if unlock.quitCount != 1 || len(main.startedTargets) != 0 {
		t.Fatalf("关闭冷启动解锁窗口应直接退出应用：quit=%d targets=%v", unlock.quitCount, main.startedTargets)
	}
}

func TestSleepAndWakeBehaviorRespectsVisibilityAndNoFlash(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()
	setup := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setup.CheckStartup()
	if err := setup.Enable("pw-sleep"); err != nil {
		t.Fatal(err)
	}

	sess, mgr, main, unlock := newLockedTestSession(t, dir, store)
	if err := sess.Start(dir, ""); err != nil {
		t.Fatal(err)
	}
	sess.UnlockController().Password = "pw-sleep"
	sess.UnlockController().Submit()
	main.settingsOpen = true

	// 1. 窗口可见时休眠 -> 锁定、关闭设置、隐藏主窗口；唤醒 -> 弹出解锁窗口且主窗口保持隐藏。
	sess.HandleSuspend()
	if !mgr.IsLocked() || main.visible || main.settingsOpen {
		t.Fatalf("休眠前应立即锁定并隐藏窗口和设置：locked=%v visible=%v settings=%v", mgr.IsLocked(), main.visible, main.settingsOpen)
	}
	beforeShow := unlock.shownCount
	sess.HandleResume()
	if main.visible || !unlock.visible || unlock.shownCount != beforeShow+1 {
		t.Fatalf("可见窗口唤醒后应只显示解锁界面且主窗口保持隐藏：mainVisible=%v unlockVisible=%v", main.visible, unlock.visible)
	}

	// 2. 解锁后先普通隐藏窗口，再休眠和唤醒 -> 唤醒后保持隐藏不弹出解锁界面。
	sess.UnlockController().Password = "pw-sleep"
	sess.UnlockController().Submit()
	main.visible = false // 模拟普通隐藏状态
	sess.HandleSuspend()
	beforeShow = unlock.shownCount
	sess.HandleResume()
	if !mgr.IsLocked() || main.visible || unlock.visible || unlock.shownCount != beforeShow {
		t.Fatalf("原先隐藏的窗口唤醒后应保持隐藏：locked=%v mainVisible=%v unlockVisible=%v", mgr.IsLocked(), main.visible, unlock.visible)
	}
}

func TestUnlockViewUIResetCancelConfirmAndKeychainError(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()
	setup := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setup.CheckStartup()
	if err := setup.Enable("pw-ui"); err != nil {
		t.Fatal(err)
	}
	// 保存 0% 范围的普通设置，确认重置和解锁视图不受主窗口外观影响。
	st := cfg.DefaultSettings()
	st.MinOpacity, st.MaxOpacity = 0, 0
	st.AppLockEnabled = true
	if err := cfg.SaveState(filepath.Join(dir, "state.json"), cfg.State{Opacity: 0, ClickThrough: true, Settings: &st}); err != nil {
		t.Fatal(err)
	}

	sess, mgr, main, _ := newLockedTestSession(t, dir, store)
	cleaned := false
	sess.SetResetCleaner(func() error {
		cleaned = true
		return nil
	})
	if err := sess.Start(dir, "https://example.com/discard-on-reset"); err != nil {
		t.Fatal(err)
	}

	ctrl := sess.UnlockController()
	tester := ui.NewTester(ctrl.View, 420, 340)
	if !tester.HasText("GhostFish 已锁定") {
		t.Fatalf("解锁界面标题缺失：%v", tester.Texts())
	}

	// 点忘记密码 -> 展示不可恢复警告 -> 点取消保持锁定且不清理。
	if err := tester.Click("忘记密码并重置…"); err != nil {
		t.Fatal(err)
	}
	if !tester.HasText("无法恢复") || !tester.HasText("历史记录") {
		t.Fatalf("重置确认缺少不可恢复提示：%v", tester.Texts())
	}
	if err := tester.Click("取消"); err != nil {
		t.Fatal(err)
	}
	if cleaned || !mgr.IsLocked() {
		t.Fatal("取消重置不应修改数据或解除锁定")
	}

	// 再次点忘记密码并明确确认重置 -> 清理数据、关闭应用锁、从空白页开始（丢弃启动网址）。
	if err := tester.Click("忘记密码并重置…"); err != nil {
		t.Fatal(err)
	}
	if err := tester.Click("确认清空并重置"); err != nil {
		t.Fatal(err)
	}
	if !cleaned || mgr.Enabled() || mgr.IsLocked() {
		t.Fatalf("确认重置后应清空并关闭应用锁：cleaned=%v enabled=%v locked=%v", cleaned, mgr.Enabled(), mgr.IsLocked())
	}
	if len(main.startedTargets) != 1 || main.startedTargets[0] != "" {
		t.Fatalf("重置后应从空白页开始，不应加载旧启动网址：%v", main.startedTargets)
	}
	saved := cfg.LoadState(filepath.Join(dir, "state.json"), true)
	if saved.Settings == nil || saved.Settings.AppLockEnabled || saved.Settings.MaxOpacity != 0 {
		t.Fatalf("重置应关闭应用锁但保留原不透明度设置：%+v", saved.Settings)
	}
}

func TestAsyncUnlockCloseCancelDuplicateShowSleepAndMissingEntry(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()
	setup := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setup.CheckStartup()
	if err := setup.Enable("pw-async"); err != nil {
		t.Fatal(err)
	}

	sess, mgr, main, unlock := newLockedTestSession(t, dir, store)
	if err := sess.Start(dir, ""); err != nil {
		t.Fatal(err)
	}
	sess.UnlockController().Password = "pw-async"
	sess.UnlockController().Submit()
	if !main.visible {
		t.Fatal("initial unlock should show main")
	}

	// 进入运行中锁定，并切换为可控异步执行。
	sess.HandleQuickLock()
	unlock.syncRun = false
	sess.RequestShowUnlock()

	// 1. 提交正确密码后进入 Busy；重复调用 RequestShowUnlock 不得重置 Busy。
	ctrl := sess.UnlockController()
	ctrl.Password = "pw-async"
	ctrl.Submit()
	if !ctrl.Busy || len(unlock.bgQueue) != 1 {
		t.Fatalf("expected busy queued verify: busy=%v queue=%d", ctrl.Busy, len(unlock.bgQueue))
	}
	sess.RequestShowUnlock()
	if !ctrl.Busy {
		t.Fatal("重复 ShowUnlock 不得把 Busy 重置为 false")
	}

	// 2. 验证中途关闭解锁窗口 -> 放行迟到的正确密码回调 -> 不得显示主窗口，必须保持锁定。
	unlock.simulateUserClose()
	if ctrl.Busy || unlock.visible || sess.unlockShown {
		t.Fatalf("关闭解锁窗口后应取消 Busy 并标记不可见：busy=%v visible=%v shown=%v", ctrl.Busy, unlock.visible, sess.unlockShown)
	}
	for len(unlock.bgQueue) > 0 {
		fn := unlock.bgQueue[0]
		unlock.bgQueue = unlock.bgQueue[1:]
		fn()
	}
	if main.visible || !mgr.IsLocked() {
		t.Fatalf("关闭解锁窗口后迟到的正确密码不得解锁或显示主窗口：mainVisible=%v locked=%v", main.visible, mgr.IsLocked())
	}

	// 3. 验证中途触发休眠 -> 放行回调 -> 保持锁定且不显示主窗口。
	sess.RequestShowUnlock()
	ctrl.Password = "pw-async"
	ctrl.Submit()
	sess.HandleSuspend()
	for len(unlock.bgQueue) > 0 {
		fn := unlock.bgQueue[0]
		unlock.bgQueue = unlock.bgQueue[1:]
		fn()
	}
	if main.visible || !mgr.IsLocked() {
		t.Fatalf("验证途中休眠后迟到回调不得解锁：mainVisible=%v locked=%v", main.visible, mgr.IsLocked())
	}

	// 4. 锁定期间系统直接触发主窗口显示（OnShow）-> 立刻隐藏主窗口并转为解锁界面。
	main.visible = true
	sess.HandleMainWindowShown()
	if main.visible || !unlock.visible {
		t.Fatalf("锁定期间 OnShow 必须立刻隐藏主窗口并显示解锁界面：mainVisible=%v unlockVisible=%v", main.visible, unlock.visible)
	}

	// 5. 缺失任何显示入口时关闭运行中解锁窗口 -> 直接退出应用，不留下不可恢复进程。
	main.noDisplayEntry = true
	beforeQuit := unlock.quitCount
	unlock.simulateUserClose()
	if unlock.quitCount != beforeQuit+1 {
		t.Fatalf("缺失显示入口时关闭解锁窗口应退出应用：quit=%d", unlock.quitCount)
	}
}

func TestConfirmedResetClosedOrSleptStillFinalizesAndDoesNotAutoShow(t *testing.T) {
	t.Run("运行中重置后台未完成时关闭解锁窗仍执行必要收尾且不自动展示", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecrets()
		setup := applock.New(applock.Options{
			DataDir:   dir,
			Secrets:   store,
			KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		})
		setup.CheckStartup()
		if err := setup.Enable("pw-reset-1"); err != nil {
			t.Fatal(err)
		}

		sess, mgr, main, unlock := newLockedTestSession(t, dir, store)
		resetCleanerCalls := 0
		sess.SetResetCleaner(func() error {
			resetCleanerCalls++
			return nil
		})
		if err := sess.Start(dir, ""); err != nil {
			t.Fatal(err)
		}
		sess.UnlockController().Password = "pw-reset-1"
		sess.UnlockController().Submit()
		sess.HandleQuickLock()
		sess.RequestShowUnlock()

		// 切为分离的异步队列。
		unlock.syncRun = false
		unlock.asyncMain = true

		// 确认重置；再次重复调用 confirmReset 不得入队第二次。
		sess.UnlockController().RequestResetConfirm()
		sess.UnlockController().ConfirmReset()
		sess.confirmReset()
		if len(unlock.bgQueue) != 1 {
			t.Fatalf("进行中的确认重置只允许执行一次，实际 bgQueue=%d", len(unlock.bgQueue))
		}

		// 在后台完成前关闭解锁窗口，随后再唤起也不得跳过收尾或允许输入密码。
		unlock.simulateUserClose()
		if !unlock.runOneBg() {
			t.Fatal("expected reset bg task")
		}
		if !unlock.runOneMain() {
			t.Fatal("expected reset main callback")
		}

		if resetCleanerCalls != 1 {
			t.Fatalf("resetCleanerCalls = %d, want 1", resetCleanerCalls)
		}
		if mgr.Enabled() || mgr.IsLocked() {
			t.Fatalf("重置完成后应用锁应关闭：enabled=%v locked=%v", mgr.Enabled(), mgr.IsLocked())
		}
		if main.disabledSynced != 1 || main.resetBlankCalls != 1 || main.locked {
			t.Fatalf("关闭解锁窗不得跳过丢弃旧标签与同步开关：disabledSynced=%d resetBlank=%d locked=%v", main.disabledSynced, main.resetBlankCalls, main.locked)
		}
		if main.visible {
			t.Fatal("重置期间关闭了解锁窗，完成后不得自动展示主窗口")
		}
	})

	t.Run("运行中重置期间休眠与重复唤起仍丢弃旧标签且不自动展示", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecrets()
		setup := applock.New(applock.Options{
			DataDir:   dir,
			Secrets:   store,
			KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		})
		setup.CheckStartup()
		if err := setup.Enable("pw-reset-2"); err != nil {
			t.Fatal(err)
		}

		sess, mgr, main, unlock := newLockedTestSession(t, dir, store)
		if err := sess.Start(dir, ""); err != nil {
			t.Fatal(err)
		}
		sess.UnlockController().Password = "pw-reset-2"
		sess.UnlockController().Submit()
		sess.HandleQuickLock()
		sess.RequestShowUnlock()

		unlock.syncRun = false
		unlock.asyncMain = true

		sess.UnlockController().RequestResetConfirm()
		sess.UnlockController().ConfirmReset()

		// 后台已完成重置，但主线程回调尚未执行前发生休眠 + 重复唤起。
		if !unlock.runOneBg() {
			t.Fatal("expected reset bg task")
		}
		sess.HandleSuspend()
		sess.RequestShowUnlock()
		if !sess.UnlockController().Busy {
			t.Fatal("重置进行中重复唤起应保持 Busy 态")
		}
		if !unlock.runOneMain() {
			t.Fatal("expected reset main callback")
		}
		if mgr.Enabled() || mgr.IsLocked() || main.disabledSynced != 1 || main.resetBlankCalls != 1 || main.locked {
			t.Fatalf("休眠不得跳过重置收尾：enabled=%v locked=%v synced=%d blank=%d mainLocked=%v", mgr.Enabled(), mgr.IsLocked(), main.disabledSynced, main.resetBlankCalls, main.locked)
		}
		if main.visible {
			t.Fatal("休眠后重置完成不得自动展示主窗口")
		}
		sess.HandleResume()
		if main.visible {
			t.Fatal("唤醒后也不得自动展示主窗口，等待用户主动显示空白页")
		}
	})

	t.Run("重置失败时即使关闭窗口也保持隔离且重开可重试", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecrets()
		setup := applock.New(applock.Options{
			DataDir:   dir,
			Secrets:   store,
			KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		})
		setup.CheckStartup()
		if err := setup.Enable("pw-reset-fail"); err != nil {
			t.Fatal(err)
		}

		sess, mgr, main, unlock := newLockedTestSession(t, dir, store)
		failClean := true
		sess.SetResetCleaner(func() error {
			if failClean {
				return errors.New("cleanup busy")
			}
			return nil
		})
		if err := sess.Start(dir, ""); err != nil {
			t.Fatal(err)
		}
		sess.UnlockController().Password = "pw-reset-fail"
		sess.UnlockController().Submit()
		sess.HandleQuickLock()
		sess.RequestShowUnlock()

		unlock.syncRun = false
		unlock.asyncMain = true

		sess.UnlockController().RequestResetConfirm()
		sess.UnlockController().ConfirmReset()
		unlock.simulateUserClose()
		unlock.runOneBg()
		unlock.runOneMain()

		if !mgr.IsLocked() || !mgr.NeedsResetCompletion() || main.resetBlankCalls != 0 {
			t.Fatalf("失败重置必须保持锁定隔离：locked=%v needsReset=%v blank=%d", mgr.IsLocked(), mgr.NeedsResetCompletion(), main.resetBlankCalls)
		}

		// 解除故障、重开解锁窗并重试重置 -> 正常完成并展示空白页。
		failClean = false
		sess.RequestShowUnlock()
		if !sess.UnlockController().NeedsResetCompletion {
			t.Fatal("重开解锁窗应处于继续清理状态")
		}
		sess.UnlockController().ConfirmReset()
		unlock.runOneBg()
		unlock.runOneMain()
		if mgr.IsLocked() || mgr.Enabled() || main.resetBlankCalls != 1 || !main.visible {
			t.Fatalf("重试重置应完成并展示空白页：locked=%v enabled=%v blank=%d visible=%v", mgr.IsLocked(), mgr.Enabled(), main.resetBlankCalls, main.visible)
		}
	})
}

func TestTwoPhaseUnlockSeparateBgAndMainQueues(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()
	setup := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	setup.CheckStartup()
	if err := setup.Enable("pw-good"); err != nil {
		t.Fatal(err)
	}

	sess, mgr, main, unlock := newLockedTestSession(t, dir, store)
	unlockedEvents := 0
	mgr.AddObserver(applock.Observer{
		OnUnlocked: func(uint64) { unlockedEvents++ },
	})
	if err := sess.Start(dir, ""); err != nil {
		t.Fatal(err)
	}
	sess.UnlockController().Password = "pw-good"
	sess.UnlockController().Submit()
	if unlockedEvents != 1 {
		t.Fatalf("initial unlockedEvents = %d, want 1", unlockedEvents)
	}

	sess.HandleQuickLock()
	unlock.syncRun = false
	unlock.asyncMain = true

	// 场景 A：关闭解锁窗发生在旧后台任务启动之前 -> 旧任务迟到后不得解锁也不得触发 OnUnlocked。
	sess.RequestShowUnlock()
	sess.UnlockController().Password = "pw-good"
	sess.UnlockController().Submit()
	unlock.simulateUserClose()
	if !unlock.runOneBg() || !unlock.runOneMain() {
		t.Fatal("expected queued bg + main")
	}
	if !mgr.IsLocked() || main.visible || unlockedEvents != 1 {
		t.Fatalf("取消后迟到任务不得发布解锁状态：locked=%v visible=%v events=%d", mgr.IsLocked(), main.visible, unlockedEvents)
	}

	// 场景 B：正确密码后台已算完、主线程回调尚未执行 -> 此时仍未发布解锁状态 -> 关闭重开并输入错误密码必须失败！
	sess.RequestShowUnlock()
	sess.UnlockController().Password = "pw-good"
	sess.UnlockController().Submit()
	if !unlock.runOneBg() {
		t.Fatal("expected bg verify")
	}
	// 后台完成但主线程回调尚未执行前，不得提前发布解锁或触发 OnUnlocked！
	if !mgr.IsLocked() || unlockedEvents != 1 {
		t.Fatalf("主线程批准前不得提前发布解锁或读记录：locked=%v events=%d", mgr.IsLocked(), unlockedEvents)
	}
	// 暂扣旧 main 回调，关闭窗口并重开输入错误密码。
	unlock.simulateUserClose()
	sess.RequestShowUnlock()
	sess.UnlockController().Password = "pw-wrong"
	sess.UnlockController().Submit()
	if !unlock.runOneBg() {
		t.Fatal("expected wrong pw bg")
	}
	// 先执行错误密码的 main 回调，再执行陈旧正确密码的 main 回调（队列中 [0] 是旧回调，[1] 是新回调）。
	if len(unlock.mainQueue) != 2 {
		t.Fatalf("expected 2 main callbacks, got %d", len(unlock.mainQueue))
	}
	staleCorrectMain := unlock.mainQueue[0]
	wrongMain := unlock.mainQueue[1]
	unlock.mainQueue = nil
	wrongMain()
	if !mgr.IsLocked() || main.visible || unlockedEvents != 1 || sess.UnlockController().ErrorText == "" {
		t.Fatalf("关闭重开后错误密码必须失败：locked=%v visible=%v events=%d err=%q", mgr.IsLocked(), main.visible, unlockedEvents, sess.UnlockController().ErrorText)
	}
	staleCorrectMain()
	if !mgr.IsLocked() || main.visible || unlockedEvents != 1 {
		t.Fatalf("过期正确结果回调不得解锁：locked=%v visible=%v events=%d", mgr.IsLocked(), main.visible, unlockedEvents)
	}

	// 场景 C：有效新验证已解锁后，旧回调才到达 -> 绝不得把新会话重新锁掉！
	sess.UnlockController().Password = "pw-good"
	sess.UnlockController().Submit()
	unlock.runOneBg() // 产出 attempt A 的已验证结果，暂留在 mainQueue[0]
	unlock.simulateUserClose()

	sess.RequestShowUnlock()
	sess.UnlockController().Password = "pw-good"
	sess.UnlockController().Submit()
	unlock.runOneBg() // 产出 attempt B 的已验证结果，在 mainQueue[1]
	if len(unlock.mainQueue) != 2 {
		t.Fatalf("expected 2 main callbacks, got %d", len(unlock.mainQueue))
	}
	staleMain := unlock.mainQueue[0]
	validNewMain := unlock.mainQueue[1]
	unlock.mainQueue = nil

	validNewMain()
	if mgr.IsLocked() || !main.visible || unlockedEvents != 2 {
		t.Fatalf("有效新验证应成功解锁：locked=%v visible=%v events=%d", mgr.IsLocked(), main.visible, unlockedEvents)
	}
	validSession := mgr.Session()

	// 陈旧回调随后到达：不得锁掉新会话、不得改变 session 编号！
	staleMain()
	if mgr.IsLocked() || !main.visible || mgr.Session() != validSession {
		t.Fatalf("过期回调不得更改或锁掉新会话：locked=%v visible=%v sess=%d want=%d", mgr.IsLocked(), main.visible, mgr.Session(), validSession)
	}
}

func TestOrderedWorkerStrictFIFOOver64AndGracefulClose(t *testing.T) {
	w := newOrderedWorker()
	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})

	var mu sync.Mutex
	var got []int

	// 阻塞首项，确保后续 >64 项全部积压在队列中。
	w.enqueue(func() {
		close(firstStarted)
		<-releaseFirst
		mu.Lock()
		got = append(got, 0)
		mu.Unlock()
	})
	<-firstStarted

	const totalAfterFirst = 100
	for i := 1; i <= totalAfterFirst; i++ {
		idx := i
		w.enqueue(func() {
			mu.Lock()
			got = append(got, idx)
			mu.Unlock()
		})
	}

	// 在调用 close 的同时放行首项：close 必须等待全部已入队项按严格 FIFO 完成后返回。
	closeDone := make(chan struct{})
	go func() {
		w.close()
		close(closeDone)
	}()

	// 给 close 机会先标记 closed，确认关闭中不会提前丢弃未执行任务。
	close(releaseFirst)
	select {
	case <-closeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("orderedWorker.close() 超时未返回")
	}

	// close 后再入队应被静默忽略，不得 panic 或阻塞。
	w.enqueue(func() {
		mu.Lock()
		got = append(got, 9999)
		mu.Unlock()
	})
	// 重复 close 必须幂等。
	w.close()

	mu.Lock()
	defer mu.Unlock()
	wantLen := totalAfterFirst + 1
	if len(got) != wantLen {
		t.Fatalf("close 返回前应完成全部已入队任务：got=%d want=%d", len(got), wantLen)
	}
	for i := 0; i < wantLen; i++ {
		if got[i] != i {
			t.Fatalf("FIFO 顺序破坏：index %d got %d", i, got[i])
		}
	}
}

type blockingReloadSecrets struct {
	mu      sync.Mutex
	items   map[string][]byte
	started chan struct{}
	release chan struct{}
	block   bool
	blocked bool
}

func (s *blockingReloadSecrets) Get(k string) ([]byte, error) {
	s.mu.Lock()
	doBlock := s.block && !s.blocked
	if doBlock {
		s.blocked = true
	}
	s.mu.Unlock()
	if doBlock {
		close(s.started)
		<-s.release
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.items[k]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *blockingReloadSecrets) Set(k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[k] = append([]byte(nil), v...)
	return nil
}

func (s *blockingReloadSecrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, k)
	return nil
}

type blockingDecryptCrypto struct {
	*applock.Manager
	mu      sync.Mutex
	started chan struct{}
	release chan struct{}
	block   bool
	blocked bool
}

func (c *blockingDecryptCrypto) Decrypt(session uint64, aad, ciphertext []byte) ([]byte, error) {
	plain, err := c.Manager.Decrypt(session, aad, ciphertext)
	c.mu.Lock()
	doBlock := c.block && !c.blocked
	if doBlock {
		c.blocked = true
	}
	c.mu.Unlock()
	if doBlock {
		close(c.started)
		<-c.release
	}
	return plain, err
}

func TestInitialAsyncLibraryReloadNotifiesUIAndDoesNotOverwriteNewSession(t *testing.T) {
	t.Run("慢读取完成后通知刷新并使已展开列表可见", func(t *testing.T) {
		dir := t.TempDir()
		store := &blockingReloadSecrets{items: map[string][]byte{}}

		// 先写入一条持久化收藏和历史。
		lmInit := applock.New(applock.Options{DataDir: dir, Secrets: store, KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1}})
		lmInit.CheckStartup()
		libInit := library.New(library.Options{DataDir: dir, Crypto: lmInit, HistoryEnabled: true, BookmarksEnabled: true})
		if _, err := libInit.AddBookmark("https://slow-load.example.com/", "Slow Bookmark"); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := libInit.RecordVisit("https://slow-hist.example.com/", "Slow History"); err != nil {
			t.Fatal(err)
		}

		// 模拟重启后首次异步 Reload 阻塞在钥匙串读取上（在 CheckStartup 之后开启阻塞）。
		lm := applock.New(applock.Options{DataDir: dir, Secrets: store, KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1}})
		lm.CheckStartup()
		store.started = make(chan struct{})
		store.release = make(chan struct{})
		store.block = true
		lib := library.New(library.Options{DataDir: dir, Crypto: lm, HistoryEnabled: true, BookmarksEnabled: true})

		changeCh := make(chan struct{}, 4)
		lib.SetOnChange(func() {
			select {
			case changeCh <- struct{}{}:
			default:
			}
		})
		updatedCh := make(chan struct{}, 2)

		w := newOrderedWorker()
		t.Cleanup(w.close)
		scheduleInitialLibraryReload(w, lib, func() {
			select {
			case updatedCh <- struct{}{}:
			default:
			}
		})

		<-store.started
		// 慢读取完成前列表暂为空。
		if bm, err := lib.BookmarkEntries(); err != nil || len(bm) != 0 {
			t.Fatalf("读取未完成前预期为空：bm=%+v err=%v", bm, err)
		}

		// 放行读取，必须触发界面刷新且能立即读到加载的记录。
		close(store.release)
		select {
		case <-updatedCh:
		case <-time.After(5 * time.Second):
			t.Fatal("首次异步 Reload 完成后未触发 UI 刷新回调")
		}
		select {
		case <-changeCh:
		case <-time.After(5 * time.Second):
			t.Fatal("首次异步 Reload 完成后未触发 onChange 通知")
		}
		if bm, err := lib.BookmarkEntries(); err != nil || len(bm) != 1 || bm[0].Title != "Slow Bookmark" {
			t.Fatalf("异步加载后收藏异常：bm=%+v err=%v", bm, err)
		}
		if hist, err := lib.HistoryEntries(); err != nil || len(hist) != 1 || hist[0].Title != "Slow History" {
			t.Fatalf("异步加载后历史异常：hist=%+v err=%v", hist, err)
		}
	})

	t.Run("旧初始读取在途或排队期间切换会话与清空重开后不得覆盖新数据", func(t *testing.T) {
		dir := t.TempDir()
		store := &blockingReloadSecrets{items: map[string][]byte{}}

		lmInit := applock.New(applock.Options{DataDir: dir, Secrets: store, KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1}})
		lmInit.CheckStartup()
		libInit := library.New(library.Options{DataDir: dir, Crypto: lmInit, HistoryEnabled: true, BookmarksEnabled: true})
		if _, err := libInit.AddBookmark("https://old-disk.example.com/", "Old Disk BM"); err != nil {
			t.Fatal(err)
		}

		// 场景 A：初始 Reload 已经读到旧密文并在 Decrypt 返回前阻塞。
		lm := applock.New(applock.Options{DataDir: dir, Secrets: store, KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1}})
		lm.CheckStartup()
		bc := &blockingDecryptCrypto{
			Manager: lm,
			started: make(chan struct{}),
			release: make(chan struct{}),
			block:   true,
		}
		lib := library.New(library.Options{DataDir: dir, Crypto: bc, HistoryEnabled: true, BookmarksEnabled: true})
		lm.AddObserver(lib.Observer())

		var staleRefresh int32
		w := newOrderedWorker()
		t.Cleanup(w.close)
		scheduleInitialLibraryReload(w, lib, func() {
			atomic.AddInt32(&staleRefresh, 1)
		})

		<-bc.started
		// 初始读取在途期间：关闭并清空收藏、重新开启、开启应用锁并锁定解锁进入新会话、写入新收藏。
		if err := lib.ClearCategories(false, true); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(false, true); err != nil {
			t.Fatal(err)
		}
		if err := lm.Enable("New-Sess-Pass"); err != nil {
			t.Fatal(err)
		}
		lm.Lock()
		if _, err := lm.Unlock("New-Sess-Pass"); err != nil {
			t.Fatal(err)
		}
		if _, err := lib.AddBookmark("https://new-sess.example.com/", "New Session BM"); err != nil {
			t.Fatal(err)
		}

		// 场景 B：再模拟一个尚未开始执行就被切会话的陈旧 Reload 任务。
		oldSess := lm.Session()
		w.enqueue(func() {
			updated, _ := lib.ReloadForSnapshot(oldSess-1, 1, 1)
			if updated {
				atomic.AddInt32(&staleRefresh, 1)
			}
		})

		// 放行在途的旧初始读取并等待队列安全排空。
		close(bc.release)
		w.close()

		bm, err := lib.BookmarkEntries()
		if err != nil || len(bm) != 1 || bm[0].Title != "New Session BM" {
			t.Fatalf("旧初始读取覆盖了新会话数据：bm=%+v err=%v", bm, err)
		}
		if atomic.LoadInt32(&staleRefresh) != 0 {
			t.Fatalf("旧初始读取过期后不应触发新会话的刷新回调：count=%d", atomic.LoadInt32(&staleRefresh))
		}
	})
}
