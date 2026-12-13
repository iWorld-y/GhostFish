package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ghostfish/internal/applock"
	cfg "ghostfish/internal/config"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type memSecretStore struct {
	items  map[string][]byte
	setErr error
}

func newMemSecretStore() *memSecretStore {
	return &memSecretStore{items: make(map[string][]byte)}
}

func (s *memSecretStore) Get(key string) ([]byte, error) {
	v, ok := s.items[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *memSecretStore) Set(key string, val []byte) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.items[key] = append([]byte(nil), val...)
	return nil
}

func (s *memSecretStore) Delete(key string) error {
	delete(s.items, key)
	return nil
}

func newAppLockSettingsFixture(t *testing.T) (*settingsFixture, *applock.Manager, *memSecretStore, map[cfg.ShortcutBinding]bool, map[cfg.ShortcutBinding]bool) {
	t.Helper()
	dir := t.TempDir()
	store := newMemSecretStore()
	mgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	mgr.CheckStartup()

	m, active, blocked := fakeShortcutManager()
	defaults := cfg.DefaultSettings()
	if failures := m.startAll(defaults.Shortcuts, defaults.AppLockEnabled, defaults.EffectiveQuickLockShortcut()); len(failures) != 0 {
		t.Fatal(failures)
	}
	ctrl := &Controller{
		st:            cfg.State{Opacity: .85, Settings: &defaults},
		keys:          m,
		trayAvailable: true,
		statePath:     filepath.Join(dir, "state.json"),
		tray:          &trayControls{through: &mygo.MenuItem{Type: mygo.MenuItemCheckbox}, visible: &mygo.MenuItem{}},
		trayWarning:   func(string) {},
	}
	ctrl.SetAppLockHooks(mgr, nil, nil)
	m.quickLockAction = ctrl.TriggerQuickLock
	return newSettingsFixture(ctrl), mgr, store, active, blocked
}

func TestAppLockSettingsEnableChangeDisableAndNoPlaintextLeak(t *testing.T) {
	a, mgr, store, active, blocked := newAppLockSettingsFixture(t)

	// 初始关闭：快速锁定键不应注册。
	if a.keys.quickLockRegistered || active[cfg.DefaultQuickLockShortcut()] {
		t.Fatal("未开启应用锁时不应注册快速锁定快捷键")
	}

	// 密码为空或两次不一致应拒绝保存。
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = ""
	a.dialog.AppLockConfirmPassword = ""
	if err := a.dialog.Save(); err == nil {
		t.Fatal("空密码不应通过")
	}
	a.dialog.AppLockNewPassword = "SuperSecret!123"
	a.dialog.AppLockConfirmPassword = "Different!456"
	if err := a.dialog.Save(); err == nil {
		t.Fatal("不一致的密码不应通过")
	}

	// 取消编辑必须清空密码草稿且不改变锁状态。
	a.dialog.Close()
	if a.dialog.AppLockNewPassword != "" || a.dialog.AppLockConfirmPassword != "" || mgr.Enabled() {
		t.Fatal("取消后应清空密码草稿并保持未开启")
	}

	// 正常启用应用锁，并核对普通配置与日志均不包含密码。
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = "SuperSecret!123"
	a.dialog.AppLockConfirmPassword = "SuperSecret!123"
	var saveErr error
	logOut := captureStderr(t, func() { saveErr = a.dialog.Save() })
	if saveErr != nil {
		t.Fatalf("启用应用锁失败：%v", saveErr)
	}
	if !mgr.Enabled() || !a.st.Settings.AppLockEnabled || !a.keys.quickLockRegistered {
		t.Fatalf("启用后状态异常：mgr=%v cfg=%v reg=%v", mgr.Enabled(), a.st.Settings.AppLockEnabled, a.keys.quickLockRegistered)
	}
	stateBytes, err := os.ReadFile(a.statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stateBytes), "SuperSecret!123") || strings.Contains(logOut, "SuperSecret!123") {
		t.Fatal("普通配置或日志中不得出现独立密码")
	}

	// 修改密码：原密码错误必须失败且原密码仍有效。
	a.dialog.Open()
	a.dialog.StartChangePassword()
	a.dialog.AppLockOldPassword = "WrongOld"
	a.dialog.AppLockNewPassword = "NewSecret!456"
	a.dialog.AppLockConfirmPassword = "NewSecret!456"
	logOut = captureStderr(t, func() { saveErr = a.dialog.Save() })
	if saveErr == nil {
		t.Fatal("错误原密码修改应失败")
	}
	if strings.Contains(logOut, "WrongOld") || strings.Contains(logOut, "NewSecret!456") {
		t.Fatal("错误日志不得泄漏密码")
	}

	// 正确修改密码。
	a.dialog.AppLockOldPassword = "SuperSecret!123"
	if err := a.dialog.Save(); err != nil {
		t.Fatalf("修改密码失败：%v", err)
	}

	// 改键注册失败必须回滚到旧快速锁定键。
	a.dialog.Open()
	badKey := cfg.ShortcutBinding{Key: "L", Command: true, Shift: true}
	blocked[badKey] = true
	a.dialog.Draft.QuickLockShortcut = badKey
	if err := a.dialog.Save(); err == nil {
		t.Fatal("快速锁定键注册失败时应报错")
	}
	if a.st.Settings.QuickLockShortcut != cfg.DefaultQuickLockShortcut() || !active[cfg.DefaultQuickLockShortcut()] {
		t.Fatalf("改键失败应恢复原快速锁定键：st=%+v active=%v", a.st.Settings.QuickLockShortcut, active)
	}

	// 钥匙串写入失败时关闭应用锁应失败并保留原保护。
	a.dialog.Draft.QuickLockShortcut = cfg.DefaultQuickLockShortcut()
	a.dialog.Draft.AppLockEnabled = false
	a.dialog.AppLockOldPassword = "NewSecret!456"
	store.setErr = errors.New("keychain write denied")
	if err := a.dialog.Save(); err == nil {
		t.Fatal("钥匙串失败时关闭应用锁应失败")
	}
	store.setErr = nil
	if !mgr.Enabled() || !a.st.Settings.AppLockEnabled || !a.keys.quickLockRegistered {
		t.Fatal("关闭失败后应保持应用锁启用和快速锁定快捷键注册")
	}

	// 原密码错误关闭失败，原密码正确则关闭并注销快速锁定键。
	a.dialog.AppLockOldPassword = "SuperSecret!123"
	if err := a.dialog.Save(); err == nil {
		t.Fatal("旧密码已失效，关闭应失败")
	}
	a.dialog.AppLockOldPassword = "NewSecret!456"
	if err := a.dialog.Save(); err != nil {
		t.Fatalf("关闭应用锁失败：%v", err)
	}
	if mgr.Enabled() || a.st.Settings.AppLockEnabled || a.keys.quickLockRegistered || active[cfg.DefaultQuickLockShortcut()] {
		t.Fatalf("关闭应用锁后应注销快速锁定键：mgr=%v reg=%v active=%v", mgr.Enabled(), a.keys.quickLockRegistered, active)
	}
}

func TestQuickLockRecordingSuspendsAndHintsVisible(t *testing.T) {
	a, _, _, active, _ := newAppLockSettingsFixture(t)
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = "pw-1"
	a.dialog.AppLockConfirmPassword = "pw-1"
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}

	lockCalls := 0
	a.onQuickLock = func() { lockCalls++ }

	a.dialog.Open()
	tester := ui.NewTester(a.dialog.View, 640, 960)
	if err := tester.Click("隐私与安全"); err != nil {
		t.Fatalf("切换到隐私与安全标签失败：%v", err)
	}
	if !tester.HasText("隐私与安全") || !tester.HasText("⌘ ⇧ 1") || !tester.HasText("历史记录") {
		t.Fatalf("设置文案缺少必要说明：%v", tester.Texts())
	}
	if tester.HasText("注销") {
		t.Fatalf("默认快速锁定键为 ⌘⇧1 时不应显示 macOS 注销冲突提示：%v", tester.Texts())
	}

	// 选用 ⌘⇧Q 时应明确提示 macOS 注销冲突；改回其他键后提示消失。
	if err := tester.Click("快速锁定快捷键"); err != nil {
		t.Fatalf("点击快速锁定快捷键按钮失败：%v", err)
	}
	tester.Key(ui.Super|ui.Shift, ui.KeyQ)
	if !tester.HasText("注销") {
		t.Fatalf("选用 ⌘⇧Q 时应提示 macOS 注销冲突：%v", tester.Texts())
	}
	if err := tester.Click("快速锁定快捷键"); err != nil {
		t.Fatalf("再次点击快速锁定快捷键按钮失败：%v", err)
	}
	tester.Key(ui.Super|ui.Shift, ui.Key1)
	if tester.HasText("注销") {
		t.Fatalf("改离 ⌘⇧Q 后不应继续显示注销冲突提示：%v", tester.Texts())
	}

	// 开始录入快速锁定键时，所有快捷键（含快速锁定）均应暂停且不触发锁定。
	a.dialog.BeginRecording(cfg.ShortcutQuickLock)
	if len(active) != 0 || !a.keys.suppressed {
		t.Fatalf("录入期间应暂停所有快捷键：active=%v", active)
	}
	if lockCalls != 0 || a.IsLocked() {
		t.Fatal("录入期间不应触发锁定")
	}
	a.dialog.EndRecording()
	if !a.keys.quickLockRegistered || !active[cfg.DefaultQuickLockShortcut()] {
		t.Fatal("结束录入后应恢复快速锁定键")
	}
	if a.st.Settings.QuickLockShortcut.Accelerator() != "Command+Shift+1" {
		t.Fatalf("默认注册的快速锁定键应为 Command+Shift+1，实际 %q", a.st.Settings.QuickLockShortcut.Accelerator())
	}
}

func TestDesktopQuickLockEventMatrixAndDisplayGuards(t *testing.T) {
	a, _, _, _, _ := newAppLockSettingsFixture(t)
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = "pw-1"
	a.dialog.AppLockConfirmPassword = "pw-1"
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}

	lockCount := 0
	unlockPromptCount := 0
	a.SetAppLockHooks(nil, func() {
		lockCount++
		a.LockForAppLock()
	}, func() {
		unlockPromptCount++
	})
	a.showWindow()
	a.toggleClickThrough() // 穿透状态

	// 1. 未收到按键时不宣称锁定。
	if a.IsLocked() || lockCount != 0 {
		t.Fatal("未收到事件前不应锁定")
	}

	// 2. 在穿透/后台状态触发快速锁定 -> 只锁定一次并隐藏，保留原穿透配置。
	a.TriggerQuickLock()
	if !a.IsLocked() || a.windowShown() || lockCount != 1 {
		t.Fatalf("快速锁定状态异常：locked=%v visible=%v count=%d", a.IsLocked(), a.windowShown(), lockCount)
	}
	if unlockPromptCount != 0 {
		t.Fatalf("存在托盘与快捷键入口时，快速锁定后应保持隐藏而非弹出解锁界面：%d", unlockPromptCount)
	}

	// 3. 长按/重复事件不解锁且不重复触发锁定回调。
	a.TriggerQuickLock()
	a.TriggerQuickLock()
	if !a.IsLocked() || a.windowShown() || lockCount != 1 {
		t.Fatalf("重复事件不应解锁或重复触发：locked=%v visible=%v count=%d", a.IsLocked(), a.windowShown(), lockCount)
	}

	// 4. 锁定期间允许按快捷键调整不透明度并保存，但禁止切换穿透（保留原穿透偏好）。
	a.changeOpacity(-cfg.OpacityStep)
	a.toggleClickThrough()
	if a.st.Opacity != .75 || !a.st.ClickThrough || a.ignoringMouse {
		t.Fatalf("锁定期间应允许调不透明度且禁止切换/启用穿透：st=%+v ignoring=%v", a.st, a.ignoringMouse)
	}

	// 5. 锁定期间通过快捷键或托盘请求显示 -> 触发主窗解锁页显示，不直接露出浏览内容。
	a.ToggleHidden()
	if a.windowShown() || unlockPromptCount != 1 {
		t.Fatalf("锁定时请求显示应触发解锁页显示：visible=%v prompts=%d", a.windowShown(), unlockPromptCount)
	}

	// 6. 锁定期间托盘失效且隐藏快捷键也不可用 -> 触发主窗解锁页显示。
	a.keys.registered[cfg.ShortcutHidden] = false
	a.setTrayAvailable(false)
	if a.windowShown() || unlockPromptCount != 2 {
		t.Fatalf("锁定期间托盘故障恢复应引导显示解锁页：visible=%v prompts=%d", a.windowShown(), unlockPromptCount)
	}

	// 7. 解锁后沿用锁定期间调整后的最新不透明度（75%）与可见性。
	a.UnlockForAppLock(true)
	if a.IsLocked() || !a.windowShown() || a.st.Opacity != .75 {
		t.Fatalf("解锁后未沿用最新不透明度或恢复主窗口：locked=%v visible=%v opacity=%v", a.IsLocked(), a.windowShown(), a.st.Opacity)
	}

	// 8. 无任何显示入口时触发快速锁定 -> 浏览窗口隐藏，立即显示独立解锁界面。
	a.trayAvailable = false
	a.keys.registered[cfg.ShortcutHidden] = false
	beforePrompt := unlockPromptCount
	a.TriggerQuickLock()
	if !a.IsLocked() || a.windowShown() || unlockPromptCount != beforePrompt+1 {
		t.Fatalf("无显示入口快速锁定应保持隐藏并显示解锁界面：locked=%v visible=%v prompts=%d", a.IsLocked(), a.windowShown(), unlockPromptCount)
	}

	// 9. 解锁后普通隐藏不触发锁定。
	a.trayAvailable = true
	a.UnlockForAppLock(true)
	a.ToggleHidden()
	if a.IsLocked() || a.windowShown() {
		t.Fatalf("普通隐藏不应加锁：locked=%v visible=%v", a.IsLocked(), a.windowShown())
	}
	// 普通隐藏后再触发快速锁定 -> 保持隐藏并进入锁定。
	a.TriggerQuickLock()
	if !a.IsLocked() || a.windowShown() {
		t.Fatalf("隐藏期间快速锁定应进入锁定并保持隐藏：locked=%v visible=%v", a.IsLocked(), a.windowShown())
	}
}

func TestLockedOpacityTempShowClickThroughAndTrayRecovery(t *testing.T) {
	newLockedDesktop := func(t *testing.T, opacity float64, minOp, maxOp int, clickThrough bool, trayAvail bool) *Controller {
		t.Helper()
		dir := t.TempDir()
		stCfg := cfg.DefaultSettings()
		stCfg.MinOpacity = minOp
		stCfg.MaxOpacity = maxOp
		stCfg.AppLockEnabled = true
		m, _, _ := fakeShortcutManager()
		if failures := m.startAll(stCfg.Shortcuts, true, stCfg.EffectiveQuickLockShortcut()); len(failures) != 0 {
			t.Fatal(failures)
		}
		statePath := filepath.Join(dir, "state.json")
		st := cfg.State{Opacity: opacity, ClickThrough: clickThrough, Settings: &stCfg}
		if err := cfg.SaveState(statePath, st); err != nil {
			t.Fatal(err)
		}
		ctrl := &Controller{
			st:            st,
			statePath:     statePath,
			keys:          m,
			trayAvailable: trayAvail,
			tray: &trayControls{
				through:    &mygo.MenuItem{Type: mygo.MenuItemCheckbox},
				visible:    &mygo.MenuItem{},
				tempUnlock: &mygo.MenuItem{Label: "临时显示解锁页", Hidden: true},
			},
			trayWarning: func(string) {},
			opacity:     opacity,
		}
		return ctrl
	}

	t.Run("解锁期间调整不透明度遵守范围并在解锁与重启后沿用，暂停并恢复穿透", func(t *testing.T) {
		c := newLockedDesktop(t, 0.65, 20, 80, true, true)
		c.applyClickThrough()
		if !c.ignoringMouse {
			t.Fatal("锁定前穿透应处于生效状态")
		}

		c.LockForAppLock()
		c.ShowLockedWindow(false)
		if c.ignoringMouse || !c.st.ClickThrough {
			t.Fatalf("锁定期间应暂停实际穿透但保留原偏好：ignoring=%v pref=%v", c.ignoringMouse, c.st.ClickThrough)
		}
		if c.opacity != 0.65 || c.tray.tempUnlock.IsVisible() {
			t.Fatalf("非 0%% 锁定应沿用 65%% 且不显示临时显示菜单：op=%v tempVisible=%v", c.opacity, c.tray.tempUnlock.IsVisible())
		}

		// 调高一次变 75%，再调高受上限 80% 约束，再调回 75%。
		c.changeOpacity(cfg.OpacityStep)
		if c.opacity != 0.75 || c.st.Opacity != 0.75 {
			t.Fatalf("调高一次应为 75%%：runtime=%v saved=%v", c.opacity, c.st.Opacity)
		}
		c.changeOpacity(cfg.OpacityStep)
		if c.opacity != 0.80 || c.st.Opacity != 0.80 {
			t.Fatalf("应受上限 80%% 约束：runtime=%v saved=%v", c.opacity, c.st.Opacity)
		}
		c.changeOpacity(-cfg.OpacityStep)
		c.changeOpacity(cfg.OpacityStep)
		// 再次锁定期间禁止修改穿透偏好。
		c.toggleClickThrough()
		if !c.st.ClickThrough || c.ignoringMouse {
			t.Fatal("锁定期间不得修改穿透偏好或启用实际穿透")
		}

		// 解锁后沿用最新 80%，并按恢复入口恢复穿透；重启加载磁盘仍为 80%。
		c.UnlockForAppLock(true)
		if c.opacity != 0.80 || !c.ignoringMouse {
			t.Fatalf("解锁后应保持 80%% 并恢复穿透：op=%v ignoring=%v", c.opacity, c.ignoringMouse)
		}
		reloaded := cfg.LoadState(c.statePath, true)
		if reloaded.Opacity != 0.80 || !reloaded.ClickThrough {
			t.Fatalf("重启后应沿用锁定期间保存的 80%% 与原穿透偏好：%+v", reloaded)
		}
	})

	t.Run("0% 固定范围通过托盘临时显示解锁页，不写盘，隐藏和解锁前恢复 0%", func(t *testing.T) {
		c := newLockedDesktop(t, 0.0, 0, 0, true, true)
		hiddenCalls := 0
		c.SetAppLockDisplayHooks(func() { hiddenCalls++ }, nil)

		c.LockForAppLock()
		if !c.tray.tempUnlock.IsVisible() {
			t.Fatal("0% 锁定时托盘应提供「临时显示解锁页」")
		}

		// 选择托盘「临时显示解锁页」：即使上下限均为 0%，运行时临时以 100% 显示，绝不写盘或改范围。
		c.TemporaryShowUnlock()
		if c.opacity != 1.0 || !c.tempUnlockVisible || c.st.Opacity != 0.0 || !c.windowShown() {
			t.Fatalf("临时显示状态异常：runtime=%v temp=%v stOp=%v shown=%v", c.opacity, c.tempUnlockVisible, c.st.Opacity, c.windowShown())
		}
		disk := cfg.LoadState(c.statePath, true)
		if disk.Opacity != 0.0 || disk.Settings.MinOpacity != 0 || disk.Settings.MaxOpacity != 0 {
			t.Fatalf("临时显示不得写入磁盘或改变上下限：%+v %+v", disk, disk.Settings)
		}

		// 固定 0%-0% 范围下按调高快捷键仍停在 0%，保持临时 100% 不落盘。
		c.changeOpacity(cfg.OpacityStep)
		if c.opacity != 1.0 || !c.tempUnlockVisible || c.st.Opacity != 0.0 {
			t.Fatalf("0%%-0%% 范围下按调高不应破坏临时显示或写盘：runtime=%v temp=%v stOp=%v", c.opacity, c.tempUnlockVisible, c.st.Opacity)
		}

		// 隐藏主窗：结束临时显示，恢复 0%，并通知会话清空输入/取消验证。
		c.ToggleHidden()
		if c.windowShown() || c.tempUnlockVisible || c.opacity != 0.0 || hiddenCalls != 1 {
			t.Fatalf("隐藏主窗应结束临时显示并恢复 0%%：shown=%v temp=%v op=%v hiddenCalls=%d", c.windowShown(), c.tempUnlockVisible, c.opacity, hiddenCalls)
		}

		// 再次临时显示后直接解锁：网页出现前先结束临时显示并恢复 0%，磁盘仍为 0%。
		c.TemporaryShowUnlock()
		if c.opacity != 1.0 {
			t.Fatalf("再次临时显示应为 100%%：op=%v", c.opacity)
		}
		c.UnlockForAppLock(true)
		if c.tempUnlockVisible || c.opacity != 0.0 || c.st.Opacity != 0.0 || c.tray.tempUnlock.IsVisible() {
			t.Fatalf("解锁前必须结束临时显示并恢复 0%%：temp=%v runtime=%v saved=%v menu=%v", c.tempUnlockVisible, c.opacity, c.st.Opacity, c.tray.tempUnlock.IsVisible())
		}
		disk = cfg.LoadState(c.statePath, true)
		if disk.Opacity != 0.0 || disk.Settings.MaxOpacity != 0 {
			t.Fatalf("解锁后磁盘仍须保持 0%% 与原范围：%+v %+v", disk, disk.Settings)
		}
	})

	t.Run("0% 临时显示期间手动调到可见值则结束临时模式并保存新值", func(t *testing.T) {
		c := newLockedDesktop(t, 0.0, 0, 100, false, true)
		c.LockForAppLock()
		c.TemporaryShowUnlock()
		if c.opacity != 1.0 || !c.tempUnlockVisible {
			t.Fatalf("预期进入临时显示：op=%v temp=%v", c.opacity, c.tempUnlockVisible)
		}
		// 主动调高一次（0% -> 10%）：采用可见新值并结束临时模式。
		c.changeOpacity(cfg.OpacityStep)
		if c.tempUnlockVisible || c.opacity != 0.1 || c.st.Opacity != 0.1 {
			t.Fatalf("手动调到可见值应结束临时模式并采用 10%%：temp=%v runtime=%v st=%v", c.tempUnlockVisible, c.opacity, c.st.Opacity)
		}
		c.UnlockForAppLock(true)
		if c.opacity != 0.1 || cfg.LoadState(c.statePath, true).Opacity != 0.1 {
			t.Fatalf("解锁和重启后应沿用手动调出的 10%%：runtime=%v disk=%v", c.opacity, cfg.LoadState(c.statePath, true).Opacity)
		}
	})

	t.Run("完全透明且托盘不可用时自动临时显示解锁页，不写盘且解锁前恢复 0%", func(t *testing.T) {
		c := newLockedDesktop(t, 0.0, 0, 0, false, false)
		c.EnterLockedColdStart()
		c.ShowLockedWindow(false)
		if !c.tempUnlockVisible || c.opacity != 1.0 || c.st.Opacity != 0.0 {
			t.Fatalf("0%% 且托盘不可用时应自动临时显示解锁页：temp=%v runtime=%v saved=%v", c.tempUnlockVisible, c.opacity, c.st.Opacity)
		}
		if disk := cfg.LoadState(c.statePath, true); disk.Opacity != 0.0 || disk.Settings.MaxOpacity != 0 {
			t.Fatalf("自动临时显示不得改写磁盘配置：%+v %+v", disk, disk.Settings)
		}
		// 解锁前恢复 0%。
		c.UnlockColdStart()
		if c.tempUnlockVisible || c.opacity != 0.0 || c.st.Opacity != 0.0 {
			t.Fatalf("冷启动解锁前应恢复保存的 0%%：temp=%v runtime=%v saved=%v", c.tempUnlockVisible, c.opacity, c.st.Opacity)
		}
	})
}

func TestSyncAppLockStateFalseUnregistersQuickLockAndKeepsFourShortcuts(t *testing.T) {
	stCfg := cfg.DefaultSettings()
	stCfg.AppLockEnabled = true
	stCfg.HistoryEnabled = true
	stCfg.BookmarksEnabled = true

	m, active, _ := fakeShortcutManager()
	quickLock := stCfg.EffectiveQuickLockShortcut()
	if failures := m.startAll(stCfg.Shortcuts, true, quickLock); len(failures) != 0 {
		t.Fatal(failures)
	}
	if !m.quickLockRegistered || !active[quickLock] {
		t.Fatalf("冷启动外壳应已注册快速锁定键：reg=%v active=%v", m.quickLockRegistered, active)
	}

	ctrl := &Controller{
		st:   cfg.State{Opacity: .85, Settings: &stCfg},
		keys: m,
		tray: &trayControls{
			through:    &mygo.MenuItem{Type: mygo.MenuItemCheckbox},
			visible:    &mygo.MenuItem{},
			tempUnlock: &mygo.MenuItem{Label: "临时显示解锁页", Hidden: true},
		},
	}

	// 冷启动确认重置后进入 StartMain，会调用 SyncAppLockState(false, false, false)：
	// 必须注销已注册的快速锁定键并清理启用状态，同时保留其余四组窗口快捷键。
	ctrl.SyncAppLockState(false, false, false)

	if ctrl.st.Settings.AppLockEnabled || ctrl.st.Settings.HistoryEnabled || ctrl.st.Settings.BookmarksEnabled {
		t.Fatalf("同步禁用状态失败：%+v", ctrl.st.Settings)
	}
	if m.quickLockRegistered || m.quickLockEnabled || active[quickLock] {
		t.Fatalf("同步为未启用后必须注销快速锁定键：reg=%v enabled=%v active=%v", m.quickLockRegistered, m.quickLockEnabled, active)
	}
	for i, binding := range stCfg.Shortcuts {
		if !m.registered[i] || !active[binding] {
			t.Fatalf("注销快速锁定键不得影响第 %d 组窗口快捷键 %+v：reg=%v active=%v", i, binding, m.registered[i], active)
		}
	}
}
