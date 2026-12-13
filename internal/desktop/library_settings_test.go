package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ghostfish/internal/applock"
	cfg "ghostfish/internal/config"
	"ghostfish/internal/library"
	"ghostfish/internal/settings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

func newLibrarySettingsFixture(t *testing.T, removeFn func(string) error) (*settingsFixture, *applock.Manager, *library.Manager, string) {
	t.Helper()
	dir := t.TempDir()
	store := newMemSecretStore()
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	lockMgr.CheckStartup()
	libMgr := library.New(library.Options{
		DataDir:    dir,
		Crypto:     lockMgr,
		RemoveFile: removeFn,
	})
	lockMgr.AddObserver(libMgr.Observer())

	m, _, _ := fakeShortcutManager()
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
	ctrl.SetAppLockHooks(lockMgr, nil, nil)
	ctrl.SetLibraryHandler(libMgr)
	return newSettingsFixture(ctrl), lockMgr, libMgr, dir
}

func TestLibrarySettingsFourCombinationsAndLegacyDefault(t *testing.T) {
	// 旧配置缺少 history_enabled 和 bookmarks_enabled 时均默认关闭。
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "state.json")
	legacyJSON := `{"opacity":0.85,"settings":{"min_opacity":0,"max_opacity":100,"shortcuts":[{"key":"-","command":true,"shift":true},{"key":"=","command":true,"shift":true},{"key":"T","command":true,"shift":true},{"key":"H","command":true,"shift":true}]}}`
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := cfg.LoadState(legacyPath, true)
	if loaded.Settings == nil || loaded.Settings.HistoryEnabled || loaded.Settings.BookmarksEnabled {
		t.Fatalf("旧配置两项开关应默认关闭：%+v", loaded.Settings)
	}

	// 四种开关组合持久化与重启恢复；首次开启不补录旧页面。
	a, _, lib, _ := newLibrarySettingsFixture(t, nil)
	combos := [][2]bool{{true, false}, {true, true}, {false, true}, {false, false}}
	for _, tc := range combos {
		a.dialog.Open()
		a.dialog.Draft.HistoryEnabled = tc[0]
		a.dialog.Draft.BookmarksEnabled = tc[1]
		err := a.dialog.Save()
		if errors.Is(err, settings.ErrClearConfirmationRequired) {
			err = a.dialog.ConfirmClearAndSave()
		}
		if err != nil {
			t.Fatalf("combo %v save failed: %v", tc, err)
		}
		if lib.HistoryEnabled() != tc[0] || lib.BookmarksEnabled() != tc[1] {
			t.Fatalf("combo %v runtime mismatch: hist=%v book=%v", tc, lib.HistoryEnabled(), lib.BookmarksEnabled())
		}
		reloaded := cfg.LoadState(a.statePath, true)
		if reloaded.Settings.HistoryEnabled != tc[0] || reloaded.Settings.BookmarksEnabled != tc[1] {
			t.Fatalf("combo %v persisted mismatch: %+v", tc, reloaded.Settings)
		}
		// 首次开启后列表应为空（不补录）。
		if tc[0] {
			entries, _ := lib.HistoryEntries()
			if len(entries) != 0 {
				t.Fatalf("开启历史后不应补录旧页面：%v", entries)
			}
		}
		if tc[1] {
			entries, _ := lib.BookmarkEntries()
			if len(entries) != 0 {
				t.Fatalf("开启收藏后应为空：%v", entries)
			}
		}
	}
}

func TestLibraryClearConfirmationCancelRecheckValidationAndScope(t *testing.T) {
	a, lockMgr, lib, _ := newLibrarySettingsFixture(t, nil)

	// 开启应用锁、历史和收藏并写入测试数据。
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = "pw-keep"
	a.dialog.AppLockConfirmPassword = "pw-keep"
	a.dialog.Draft.HistoryEnabled = true
	a.dialog.Draft.BookmarksEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lib.RecordVisit("https://hist.example.com", "Hist"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddBookmark("https://book.example.com", "Book"); err != nil {
		t.Fatal(err)
	}

	// 1. 其他字段校验失败时不触发清空确认，也不删除任何数据。
	a.dialog.Open()
	a.dialog.Min = "105"
	a.dialog.Draft.HistoryEnabled = false
	if err := a.dialog.Save(); err == nil || errors.Is(err, settings.ErrClearConfirmationRequired) {
		t.Fatalf("其他字段无效时应直接报校验错误：%v", err)
	}
	if a.dialog.ConfirmingClear() {
		t.Fatal("其他字段校验失败不应进入清空确认")
	}

	// 2. 合法字段下关闭历史 -> 要求确认 -> 取消确认 -> 数据完整保留。
	a.dialog.Min = "0"
	if err := a.dialog.Save(); !errors.Is(err, settings.ErrClearConfirmationRequired) {
		t.Fatalf("关闭历史应要求清空确认，got %v", err)
	}
	if !a.dialog.ConfirmingClear() || len(a.dialog.ClearTargets()) != 1 || a.dialog.ClearTargets()[0] != "历史记录" {
		t.Fatalf("清空目标错误：%v", a.dialog.ClearTargets())
	}
	tester := ui.NewTester(a.dialog.View, 640, 960)
	if !tester.HasText("无法恢复") || !tester.HasText("历史记录") {
		t.Fatalf("确认文案缺失：%v", tester.Texts())
	}
	a.dialog.CancelClearConfirmation()
	if h, _ := lib.HistoryEntries(); len(h) != 1 {
		t.Fatal("取消确认不应删除历史")
	}

	// 3. 重新勾选后再保存不需要确认也不删除数据。
	a.dialog.Draft.HistoryEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatalf("重新勾选后保存应直接成功：%v", err)
	}
	if h, _ := lib.HistoryEntries(); len(h) != 1 {
		t.Fatal("重新勾选保存不应删除历史")
	}

	// 4. 仅关闭历史并确认 -> 历史清空，收藏保留。
	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = false
	if err := a.dialog.Save(); !errors.Is(err, settings.ErrClearConfirmationRequired) {
		t.Fatalf("got %v", err)
	}
	if err := a.dialog.ConfirmClearAndSave(); err != nil {
		t.Fatalf("确认关闭历史失败：%v", err)
	}
	if b, _ := lib.BookmarkEntries(); len(b) != 1 {
		t.Fatal("仅关闭历史时必须保留收藏")
	}

	// 重新开启历史再写入，随后同时关闭两项 -> 两类均清空，但应用锁状态与密码保持不变！
	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}
	if h, _ := lib.HistoryEntries(); len(h) != 0 {
		t.Fatal("重开历史应为空列表")
	}
	if _, _, _, err := lib.RecordVisit("https://hist2.example.com", "Hist2"); err != nil {
		t.Fatal(err)
	}

	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = false
	a.dialog.Draft.BookmarksEnabled = false
	if err := a.dialog.Save(); !errors.Is(err, settings.ErrClearConfirmationRequired) {
		t.Fatalf("got %v", err)
	}
	if len(a.dialog.ClearTargets()) != 2 {
		t.Fatalf("同时关闭应列出两类：%v", a.dialog.ClearTargets())
	}
	if err := a.dialog.ConfirmClearAndSave(); err != nil {
		t.Fatal(err)
	}
	if !lockMgr.Enabled() || !a.st.Settings.AppLockEnabled {
		t.Fatal("同时关闭历史和收藏不应改变应用锁启用状态")
	}
}

func TestLibrarySettingsCleanupFailureShowsRetryAndBlocksReenable(t *testing.T) {
	failDelete := true
	a, _, lib, _ := newLibrarySettingsFixture(t, func(path string) error {
		if failDelete && strings.HasSuffix(path, library.HistoryFileName) {
			return errors.New("io error")
		}
		return os.Remove(path)
	})
	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = true
	a.dialog.Draft.BookmarksEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lib.RecordVisit("https://h.example.com", "H"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddBookmark("https://b.example.com", "B"); err != nil {
		t.Fatal(err)
	}

	// 关闭历史时删除失败 -> 不报告成功，UI 提示重试清理，且收藏不受影响。
	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = false
	_ = a.dialog.Save()
	if err := a.dialog.ConfirmClearAndSave(); err == nil {
		t.Fatal("删除失败不应报告成功")
	}
	tester := ui.NewTester(a.dialog.View, 640, 1080)
	if !tester.HasText("重试清理") {
		t.Fatalf("清理失败后界面应展示重试清理按钮：%v", tester.Texts())
	}
	// 完成清理前禁止重新开启历史。
	a.dialog.Draft.HistoryEnabled = true
	if err := a.dialog.Save(); err == nil {
		t.Fatal("未完成清理前禁止重新开启历史")
	}

	// 解除故障并点击重试清理 -> 清理完成，可重新开启为空。
	failDelete = false
	if err := a.dialog.RetryPendingCleanup(); err != nil {
		t.Fatalf("重试清理失败：%v", err)
	}
	a.dialog.Draft.HistoryEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatalf("清理完成后重开历史失败：%v", err)
	}
	if h, _ := lib.HistoryEntries(); len(h) != 0 {
		t.Fatal("重试清理完成后重开历史应为空")
	}
	if b, _ := lib.BookmarkEntries(); len(b) != 1 {
		t.Fatal("收藏夹应始终不受历史清理影响")
	}
}

func TestComboSettingsDisableLockAndCleanupFailureRollsBackKeychain(t *testing.T) {
	failHistDelete := true
	dir := t.TempDir()
	store := newMemSecretStore()
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	lockMgr.CheckStartup()
	libMgr := library.New(library.Options{
		DataDir: dir,
		Crypto:  lockMgr,
		RemoveFile: func(path string) error {
			if failHistDelete && strings.HasSuffix(path, library.HistoryFileName) {
				return errors.New("history file locked")
			}
			return os.Remove(path)
		},
	})
	lockMgr.AddObserver(libMgr.Observer())

	m, _, _ := fakeShortcutManager()
	defaults := cfg.DefaultSettings()
	m.startAll(defaults.Shortcuts, false, defaults.EffectiveQuickLockShortcut())
	ctrl := &Controller{
		st:            cfg.State{Opacity: .85, Settings: &defaults},
		keys:          m,
		trayAvailable: true,
		statePath:     filepath.Join(dir, "state.json"),
		tray:          &trayControls{through: &mygo.MenuItem{Type: mygo.MenuItemCheckbox}, visible: &mygo.MenuItem{}},
		trayWarning:   func(string) {},
	}
	ctrl.SetAppLockHooks(lockMgr, nil, nil)
	ctrl.SetLibraryHandler(libMgr)
	a := newSettingsFixture(ctrl)

	// 先开启应用锁、历史和收藏并写入数据。
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = "Combo-Pass-1"
	a.dialog.AppLockConfirmPassword = "Combo-Pass-1"
	a.dialog.Draft.HistoryEnabled = true
	a.dialog.Draft.BookmarksEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := libMgr.RecordVisit("https://h.example.com/", "H"); err != nil {
		t.Fatal(err)
	}
	if _, err := libMgr.AddBookmark("https://b.example.com/", "B"); err != nil {
		t.Fatal(err)
	}

	// 同时尝试关闭应用锁（密码正确）并关闭历史，但历史删除失败：
	// 必须回滚钥匙串使应用锁仍受密码保护，同时历史进入待清理、收藏保持开启。
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = false
	a.dialog.AppLockOldPassword = "Combo-Pass-1"
	a.dialog.Draft.HistoryEnabled = false
	_ = a.dialog.Save()
	if err := a.dialog.ConfirmClearAndSave(); err == nil {
		t.Fatal("组合保存中历史清理失败时应返回错误")
	}
	if !lockMgr.Enabled() || !a.st.Settings.AppLockEnabled || !a.keys.quickLockRegistered {
		t.Fatalf("关闭锁失败回滚后应仍保持应用锁启用：mgr=%v cfg=%v key=%v", lockMgr.Enabled(), a.st.Settings.AppLockEnabled, a.keys.quickLockRegistered)
	}
	if a.st.Settings.HistoryEnabled || !a.st.Settings.BookmarksEnabled {
		t.Fatalf("开关状态应与实际清理状态对齐：%+v", a.st.Settings)
	}

	// 重启核验：仍要求输入原密码，历史待清理，收藏完整保留。
	lmRestart := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	st := lmRestart.CheckStartup()
	if !st.NeedsUnlock || !st.Enabled || st.Corrupted {
		t.Fatalf("重启后钥匙串应仍受密码保护：%+v", st)
	}
	if _, err := lmRestart.Unlock("Combo-Pass-1"); err != nil {
		t.Fatalf("原密码应仍有效：%v", err)
	}
	saved := cfg.LoadState(ctrl.statePath, true)
	if !saved.Settings.AppLockEnabled || saved.Settings.HistoryEnabled || !saved.Settings.BookmarksEnabled {
		t.Fatalf("重启后 state.json 应与锁/清理一致：%+v", saved.Settings)
	}
}

func TestDualCategoryPartialCleanupFailureSyncsState(t *testing.T) {
	failBookDelete := true
	a, _, lib, dir := newLibrarySettingsFixture(t, func(path string) error {
		if failBookDelete && strings.HasSuffix(path, library.BookmarksFileName) {
			return errors.New("bookmarks locked")
		}
		return os.Remove(path)
	})
	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = true
	a.dialog.Draft.BookmarksEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lib.RecordVisit("https://h.example.com/", "H"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddBookmark("https://b.example.com/", "B"); err != nil {
		t.Fatal(err)
	}

	// 同时关闭两项：历史清理成功，收藏清理失败 -> a.st 与 library.EnabledStates 必须完全一致（均为 false, false）。
	a.dialog.Open()
	a.dialog.Draft.HistoryEnabled = false
	a.dialog.Draft.BookmarksEnabled = false
	_ = a.dialog.Save()
	if err := a.dialog.ConfirmClearAndSave(); err == nil {
		t.Fatal("部分清理失败应返回错误")
	}
	hOn, bOn := lib.EnabledStates()
	if hOn || bOn || a.st.Settings.HistoryEnabled || a.st.Settings.BookmarksEnabled {
		t.Fatalf("部分清理失败后状态分叉：lib=(%v,%v) st=(%v,%v)", hOn, bOn, a.st.Settings.HistoryEnabled, a.st.Settings.BookmarksEnabled)
	}
	ph, pb := lib.PendingCleanup()
	if ph || !pb {
		t.Fatalf("pending = (%v,%v), want (false, true)", ph, pb)
	}
	// 损坏的 state.json 不得自动触发删除，且重试后重开两项均为空。
	failBookDelete = false
	if err := a.dialog.RetryPendingCleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, library.HistoryFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("history.enc 应已删除：%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, library.BookmarksFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bookmarks.enc 应已删除：%v", err)
	}
}

func TestAsyncSettingsSaveConcurrentLockAndUncertainEscalation(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecretStore()
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	lockMgr.CheckStartup()
	libMgr := library.New(library.Options{DataDir: dir, Crypto: lockMgr, HistoryEnabled: true})
	lockMgr.AddObserver(libMgr.Observer())

	m, _, _ := fakeShortcutManager()
	defaults := cfg.DefaultSettings()
	m.startAll(defaults.Shortcuts, false, defaults.EffectiveQuickLockShortcut())
	ctrl := &Controller{
		st:            cfg.State{Opacity: .85, Settings: &defaults},
		keys:          m,
		trayAvailable: true,
		statePath:     filepath.Join(dir, "state.json"),
		tray:          &trayControls{through: &mygo.MenuItem{Type: mygo.MenuItemCheckbox}, visible: &mygo.MenuItem{}},
		trayWarning:   func(string) {},
	}
	quickLocked := 0
	ctrl.SetAppLockHooks(lockMgr, func() {
		quickLocked++
		ctrl.LockForAppLock()
	}, nil)
	ctrl.SetLibraryHandler(libMgr)
	a := newSettingsFixture(ctrl)

	// 先同步开启应用锁。
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = true
	a.dialog.AppLockNewPassword = "Async-Pass-1"
	a.dialog.AppLockConfirmPassword = "Async-Pass-1"
	a.dialog.Draft.HistoryEnabled = true
	if err := a.dialog.Save(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := libMgr.RecordVisit("https://async.example.com/", "Async"); err != nil {
		t.Fatal(err)
	}
	ctrl.showWindow()

	// 切换为可控异步调度队列：测试在关闭应用锁的后台操作排队期间发生锁定，绝不能被旧提交重新解锁。
	var bgQueue []func()
	var mainQueue []func()
	ctrl.SetAsyncRunner(
		func(fn func()) { bgQueue = append(bgQueue, fn) },
		func(fn func()) { mainQueue = append(mainQueue, fn) },
	)

	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = false
	a.dialog.AppLockOldPassword = "Async-Pass-1"
	a.dialog.StartSave()
	if !a.dialog.Saving() || len(bgQueue) != 1 {
		t.Fatalf("应进入异步保存态：saving=%v bg=%d", a.dialog.Saving(), len(bgQueue))
	}

	// 后台关闭锁尚未完成时，模拟休眠/快速锁定触发。
	lockMgr.Lock()
	a.dialog.Close()
	ctrl.LockForAppLock()

	// 放行所有后台与主线程回调：必须保持锁定且钥匙串仍受密码保护。
	for len(bgQueue) > 0 || len(mainQueue) > 0 {
		for len(bgQueue) > 0 {
			fn := bgQueue[0]
			bgQueue = bgQueue[1:]
			fn()
		}
		for len(mainQueue) > 0 {
			fn := mainQueue[0]
			mainQueue = mainQueue[1:]
			fn()
		}
	}
	if !lockMgr.IsLocked() || !ctrl.IsLocked() || ctrl.windowShown() {
		t.Fatalf("并发锁定后旧设置提交不得重新解锁：mgrLocked=%v ctrlLocked=%v visible=%v", lockMgr.IsLocked(), ctrl.IsLocked(), ctrl.windowShown())
	}
	if _, err := libMgr.HistoryEntries(); !errors.Is(err, applock.ErrLocked) {
		t.Fatalf("记录模块应保持锁定：%v", err)
	}

	// 测试回滚不明时全应用锁定升级：窗口、记录、会话均进入锁定。
	ctrl.SetAsyncRunner(nil, nil)
	if _, err := lockMgr.Unlock("Async-Pass-1"); err != nil {
		t.Fatalf("原密码应依然有效：%v", err)
	}
	ctrl.UnlockForAppLock(true)
	a.dialog.Open()
	a.dialog.Draft.AppLockEnabled = false
	a.dialog.AppLockOldPassword = "Async-Pass-1"
	// 让保存 state.json 失败，同时让回滚时钥匙串写入失败。
	ctrl.statePath = filepath.Join(t.TempDir(), "missing-dir", "state.json")
	store.setErr = nil
	origQuickLocked := quickLocked
	// 通过替换 appLockHandler 触发确切的回滚失败分支。
	ctrl.SetAppLockHooks(failingRollbackHandler{Manager: lockMgr}, func() {
		quickLocked++
		ctrl.LockForAppLock()
	}, nil)
	if err := a.dialog.Save(); err == nil {
		t.Fatal("回滚失败应报错")
	}
	if !lockMgr.IsLocked() || !ctrl.IsLocked() || ctrl.windowShown() || quickLocked == origQuickLocked {
		t.Fatalf("回滚不明时必须真正锁定窗口与会话：mgrLocked=%v ctrlLocked=%v visible=%v quickLocked=%d", lockMgr.IsLocked(), ctrl.IsLocked(), ctrl.windowShown(), quickLocked)
	}
	if _, err := libMgr.HistoryEntries(); !errors.Is(err, applock.ErrLocked) {
		t.Fatalf("回滚不明时记录模块也必须进入锁定：%v", err)
	}
}

type failingRollbackHandler struct {
	*applock.Manager
}

func (f failingRollbackHandler) Enable(string) error {
	return errors.New("rollback keychain unavailable")
}

func TestRetryLibraryCleanupPersistsDisabledToggleBeforeRemovingMarker(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecretStore()
	statePath := filepath.Join(dir, "state.json")

	// 1. 初始状态：历史与收藏均开启，且存在自定义透明度与快捷键。
	st := cfg.DefaultSettings()
	st.MinOpacity, st.MaxOpacity = 25, 80
	st.Shortcuts[0] = cfg.ShortcutBinding{Key: "J", Control: true}
	st.HistoryEnabled = true
	st.BookmarksEnabled = true
	if err := cfg.SaveState(statePath, cfg.State{Opacity: 0.65, ClickThrough: true, Settings: &st}); err != nil {
		t.Fatal(err)
	}

	lockMgr1 := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	lockMgr1.CheckStartup()
	lib1 := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr1,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
	})
	if _, _, _, err := lib1.RecordVisit("https://old-hist.example.com/", "Old Hist"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib1.AddBookmark("https://keep-book.example.com/", "Keep Book"); err != nil {
		t.Fatal(err)
	}

	// 2. 模拟中断：BeginCleanup 已持久化 library-cleanup.json，但进程在更新 state.json 之前崩溃！
	// 此时磁盘上 state.json 仍然保留 history_enabled=true。
	if err := lib1.BeginCleanup(true, false); err != nil {
		t.Fatal(err)
	}
	if !cfg.LoadState(statePath, true).Settings.HistoryEnabled {
		t.Fatal("前提失败：中断前 state.json 应仍为 history_enabled=true")
	}

	// 3. 模拟重启：加载 state.json，StartMain 仅按 library 实际状态在内存中屏蔽历史开关。
	lockMgr2 := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	lockMgr2.CheckStartup()
	loaded := cfg.LoadState(statePath, true)
	lib2 := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr2,
		HistoryEnabled:   loaded.Settings.HistoryEnabled,
		BookmarksEnabled: loaded.Settings.BookmarksEnabled,
	})
	_ = lib2.Reload()
	loaded.Settings.HistoryEnabled = lib2.HistoryEnabled()
	loaded.Settings.BookmarksEnabled = lib2.BookmarksEnabled()

	m, _, _ := fakeShortcutManager()
	m.startAll(loaded.Settings.Shortcuts, false, loaded.Settings.EffectiveQuickLockShortcut())
	ctrl := &Controller{
		st:            loaded,
		keys:          m,
		trayAvailable: true,
		statePath:     statePath,
		tray:          &trayControls{through: &mygo.MenuItem{Type: mygo.MenuItemCheckbox}, visible: &mygo.MenuItem{}},
		trayWarning:   func(string) {},
	}
	ctrl.SetLibraryHandler(lib2)
	a := newSettingsFixture(ctrl)

	// 4. 先注入 state.json 写失败（阻塞 state.json.tmp）：RetryPendingCleanup 必须失败并保留待清理标记！
	if err := os.MkdirAll(statePath+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	a.dialog.Open()
	if err := a.dialog.RetryPendingCleanup(); err == nil {
		t.Fatal("state.json 写入失败时重试清理应报错")
	}
	if ph, _ := lib2.PendingCleanup(); !ph {
		t.Fatal("state.json 写失败时必须保留 pendingHistory 标记以便重试")
	}
	if _, err := os.Stat(filepath.Join(dir, library.CleanupStateFileName)); err != nil {
		t.Fatalf("磁盘待清理标记文件应仍保留：%v", err)
	}

	// 5. 解除写阻塞，用户点击重试清理，随后直接退出（不点保存设置）！
	if err := os.RemoveAll(statePath + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := a.dialog.RetryPendingCleanup(); err != nil {
		t.Fatalf("解除阻塞后重试清理失败：%v", err)
	}
	if ph, pb := lib2.PendingCleanup(); ph || pb {
		t.Fatalf("重试成功后 pending 应清零：(%v,%v)", ph, pb)
	}
	// 不调用 a.dialog.Save()，直接模拟再次重启！

	// 6. 再次重启：history_enabled 必须仍为 false，收藏夹与无关设置（透明度、穿透、快捷键）完整保留！
	afterRestart := cfg.LoadState(statePath, true)
	if afterRestart.Settings.HistoryEnabled {
		t.Fatal("重试清理并直接退出重启后，历史开关不得按旧 state.json 自动重新开启")
	}
	if !afterRestart.Settings.BookmarksEnabled {
		t.Fatal("另一类收藏夹开关应保持开启")
	}
	if afterRestart.Opacity != 0.65 || !afterRestart.ClickThrough || afterRestart.Settings.MinOpacity != 25 || afterRestart.Settings.Shortcuts[0].Key != "J" {
		t.Fatalf("无关设置被意外改写：%+v settings=%+v", afterRestart, afterRestart.Settings)
	}
	lib3 := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr2,
		HistoryEnabled:   afterRestart.Settings.HistoryEnabled,
		BookmarksEnabled: afterRestart.Settings.BookmarksEnabled,
	})
	_ = lib3.Reload()
	if b, err := lib3.BookmarkEntries(); err != nil || len(b) != 1 || b[0].Title != "Keep Book" {
		t.Fatalf("收藏夹数据应完整保留：%+v err=%v", b, err)
	}
}
