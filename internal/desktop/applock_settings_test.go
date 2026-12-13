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
	if !tester.HasText("隐私与安全") || !tester.HasText("⌘ ⇧ 1") || !tester.HasText("历史记录") {
		t.Fatalf("设置文案缺少必要说明：%v", tester.Texts())
	}
	if tester.HasText("注销") {
		t.Fatalf("默认快速锁定键为 ⌘⇧1 时不应显示 macOS 注销冲突提示：%v", tester.Texts())
	}

	// 选用 ⌘⇧Q 时应明确提示 macOS 注销冲突；改回其他键后提示消失。
	a.dialog.Draft.QuickLockShortcut = cfg.ShortcutBinding{Key: "Q", Command: true, Shift: true}
	testerQ := ui.NewTester(a.dialog.View, 640, 960)
	if !testerQ.HasText("注销") {
		t.Fatalf("选用 ⌘⇧Q 时应提示 macOS 注销冲突：%v", testerQ.Texts())
	}
	a.dialog.Draft.QuickLockShortcut = cfg.DefaultQuickLockShortcut()
	testerBack := ui.NewTester(a.dialog.View, 640, 960)
	if testerBack.HasText("注销") {
		t.Fatalf("改离 ⌘⇧Q 后不应继续显示注销冲突提示：%v", testerBack.Texts())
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

	// 4. 锁定期间调整透明度、穿透不得生效或修改配置。
	a.changeOpacity(-cfg.OpacityStep)
	a.toggleClickThrough()
	if a.st.Opacity != .85 || !a.st.ClickThrough {
		t.Fatalf("锁定期间不得改动已保存外观配置：%+v", a.st)
	}

	// 5. 锁定期间通过快捷键或托盘请求显示 -> 只触发解锁界面，不显示主窗口。
	a.ToggleHidden()
	if a.windowShown() || unlockPromptCount != 1 {
		t.Fatalf("锁定时请求显示应只打开解锁界面：visible=%v prompts=%d", a.windowShown(), unlockPromptCount)
	}

	// 6. 锁定期间托盘失效且隐藏快捷键也不可用 -> 不显示主窗口，转为显示解锁界面。
	a.keys.registered[cfg.ShortcutHidden] = false
	a.setTrayAvailable(false)
	if a.windowShown() || unlockPromptCount != 2 {
		t.Fatalf("锁定期间托盘故障恢复不得显示浏览窗口：visible=%v prompts=%d", a.windowShown(), unlockPromptCount)
	}

	// 7. 解锁后恢复原不透明度和可见性。
	a.UnlockForAppLock(true)
	if a.IsLocked() || !a.windowShown() || a.st.Opacity != .85 {
		t.Fatalf("解锁后未恢复主窗口：locked=%v visible=%v opacity=%v", a.IsLocked(), a.windowShown(), a.st.Opacity)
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
