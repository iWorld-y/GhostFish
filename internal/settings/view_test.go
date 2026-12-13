package settings

import (
	"errors"
	"math"
	"strings"
	"testing"

	cfg "ghostfish/internal/config"

	"github.com/egoist/mygo/ui"
)

type fakeSettingsHost struct {
	current       cfg.Settings
	open          bool
	suspendCalls  int
	resumeCalls   int
	applyCalls    int
	lastApplied   cfg.Settings
	lastLockOp    AppLockChange
	applyErr      error
	restoreErr    string
	pendingHist   bool
	pendingBook   bool
	retryErr      error
	retryCalls    int
	unavailableID map[int]bool
}

func newFakeSettingsHost() *fakeSettingsHost {
	return &fakeSettingsHost{
		current:       cfg.DefaultSettings(),
		unavailableID: map[int]bool{},
	}
}

func (h *fakeSettingsHost) CurrentSettings() cfg.Settings { return h.current }
func (h *fakeSettingsHost) SetSettingsOpen(open bool)     { h.open = open }
func (h *fakeSettingsHost) SuspendShortcuts() [4]bool {
	h.suspendCalls++
	return [4]bool{true, true, true, true}
}
func (h *fakeSettingsHost) ResumeShortcuts([4]bool) { h.resumeCalls++ }
func (h *fakeSettingsHost) ShortcutAvailable(idx int) bool {
	return !h.unavailableID[idx]
}
func (h *fakeSettingsHost) RestoreError() string { return h.restoreErr }
func (h *fakeSettingsHost) ApplySettings(s cfg.Settings) error {
	return h.ApplySettingsWithLock(s, AppLockChange{})
}
func (h *fakeSettingsHost) ApplySettingsWithLock(s cfg.Settings, op AppLockChange) error {
	h.applyCalls++
	h.lastApplied = s
	h.lastLockOp = op
	if h.applyErr != nil {
		return h.applyErr
	}
	h.current = s
	return nil
}
func (h *fakeSettingsHost) PendingLibraryCleanup() (bool, bool) {
	return h.pendingHist, h.pendingBook
}
func (h *fakeSettingsHost) RetryLibraryCleanup() error {
	h.retryCalls++
	if h.retryErr != nil {
		return h.retryErr
	}
	h.pendingHist = false
	h.pendingBook = false
	return nil
}

func TestShortcutFromInput(t *testing.T) {
	binding, ok := shortcutFromInput(ui.KeyEvent{Key: ui.KeyT, Physical: ui.KeyT, Mods: ui.Super | ui.Shift})
	if !ok || binding != (cfg.ShortcutBinding{Key: "T", Command: true, Shift: true}) {
		t.Fatalf("binding=%+v, ok=%v", binding, ok)
	}
	quickLock, ok := shortcutFromInput(ui.KeyEvent{Key: ui.Key1, Physical: ui.Key1, Mods: ui.Super | ui.Shift})
	if !ok || quickLock != cfg.DefaultQuickLockShortcut() {
		t.Fatalf("quickLock=%+v, ok=%v", quickLock, ok)
	}
	if _, ok := shortcutFromInput(ui.KeyEvent{Key: ui.KeyT, Mods: ui.Shift}); ok {
		t.Fatal("modifier required")
	}
	if _, ok := shortcutFromInput(ui.KeyEvent{Key: ui.KeyEscape, Mods: ui.Super}); ok {
		t.Fatal("unsupported key accepted")
	}
}

func TestSettingsTabsSeparationDraftRecordingValidationAndClearConfirm(t *testing.T) {
	t.Run("默认常规页与隐私与安全页内容隔离、标签宽度均衡且无重复标题", func(t *testing.T) {
		host := newFakeSettingsHost()
		ctrl := New(host)
		ctrl.Open()

		tester := ui.NewTester(ctrl.View, 640, 720)
		// 1. 默认显示「常规」，包含不透明度、原四键与拖动修饰键，不包含隐私项。
		if !tester.HasText("常规") || !tester.HasText("隐私与安全") {
			t.Fatalf("缺少设置标签页：%v", tester.Texts())
		}
		genTab, ok1 := tester.AccessByRole(ui.RoleTab, "常规")
		privTab, ok2 := tester.AccessByRole(ui.RoleTab, "隐私与安全")
		if !ok1 || !ok2 {
			t.Fatalf("两个标签应使用 RoleTab：gen=%v priv=%v", ok1, ok2)
		}
		if !genTab.Selected || privTab.Selected {
			t.Fatalf("打开设置默认应选中「常规」：gen=%v priv=%v", genTab.Selected, privTab.Selected)
		}
		genRect, _ := tester.Find("常规")
		privRect, _ := tester.Find("隐私与安全")
		if math.Abs(float64(genRect.Y-privRect.Y)) > 4 {
			t.Fatalf("两个标签应在同一行：gen=%+v priv=%+v", genRect, privRect)
		}
		if !tester.HasText("不透明度范围") || !tester.HasText("窗口拖动修饰键") || !tester.HasText("切换穿透") {
			t.Fatalf("常规页缺少应有内容：%v", tester.Texts())
		}
		if tester.HasText("启用应用锁") || tester.HasText("快速锁定") || tester.HasText("历史记录") || tester.HasText("收藏夹") {
			t.Fatalf("常规页不应混入隐私与安全内容：%v", tester.Texts())
		}

		// 2. 切到「隐私与安全」：只显示隐私内容，不重复显示同名小标题，也不含常规内容。
		if err := tester.Click("隐私与安全"); err != nil {
			t.Fatalf("点击隐私与安全标签失败：%v", err)
		}
		genTab, _ = tester.AccessByRole(ui.RoleTab, "常规")
		privTab, _ = tester.AccessByRole(ui.RoleTab, "隐私与安全")
		if genTab.Selected || !privTab.Selected {
			t.Fatalf("切页后应选中「隐私与安全」：gen=%v priv=%v", genTab.Selected, privTab.Selected)
		}
		if !tester.HasText("启用应用锁") || !tester.HasText("快速锁定") || !tester.HasText("历史记录") || !tester.HasText("收藏夹") {
			t.Fatalf("隐私与安全页缺少应有内容：%v", tester.Texts())
		}
		if tester.HasText("不透明度范围") || tester.HasText("窗口拖动修饰键") || tester.HasText("切换穿透") {
			t.Fatalf("隐私与安全页不应显示常规页内容：%v", tester.Texts())
		}
		privacyHeadingCount := 0
		for _, txt := range tester.Texts() {
			if txt == "隐私与安全" {
				privacyHeadingCount++
			}
		}
		if privacyHeadingCount != 1 {
			t.Fatalf("隐私与安全页内不应重复显示同名标题，出现次数=%d texts=%v", privacyHeadingCount, tester.Texts())
		}
	})

	t.Run("切换标签保留两页草稿、结束快捷键录入并恢复注册，取消后丢弃且重开回到常规", func(t *testing.T) {
		host := newFakeSettingsHost()
		ctrl := New(host)
		ctrl.Open()

		tester := ui.NewTester(ctrl.View, 640, 720)
		// 在常规页改草稿并开始录入快捷键。
		ctrl.Min = "25"
		ctrl.BeginRecording(cfg.ShortcutThrough)
		if host.suspendCalls != 1 || host.resumeCalls != 0 {
			t.Fatalf("开始录入应暂停快捷键：suspend=%d resume=%d", host.suspendCalls, host.resumeCalls)
		}

		// 切到隐私页：应自动结束录入并恢复快捷键，保留常规草稿，且不触发保存。
		if err := tester.Click("隐私与安全"); err != nil {
			t.Fatal(err)
		}
		if host.resumeCalls != 1 || ctrl.recording != -1 {
			t.Fatalf("切页应结束快捷键录入并恢复注册：resume=%d recording=%d", host.resumeCalls, ctrl.recording)
		}
		if host.applyCalls != 0 || ctrl.Min != "25" {
			t.Fatalf("切页不应保存且应保留常规草稿：apply=%d min=%q", host.applyCalls, ctrl.Min)
		}

		// 在隐私页修改草稿与密码并开始录入快速锁定键，再切回常规页。
		ctrl.Draft.AppLockEnabled = true
		ctrl.AppLockNewPassword = "pw-draft"
		ctrl.AppLockConfirmPassword = "pw-draft"
		ctrl.Draft.HistoryEnabled = true
		ctrl.BeginRecording(cfg.ShortcutQuickLock)
		tester.Frame()
		if err := tester.Click("常规"); err != nil {
			t.Fatal(err)
		}
		if host.resumeCalls != 2 || ctrl.recording != -1 {
			t.Fatalf("从隐私页切回常规页也应结束录入并恢复注册：resume=%d recording=%d", host.resumeCalls, ctrl.recording)
		}
		if !ctrl.Draft.AppLockEnabled || ctrl.AppLockNewPassword != "pw-draft" || !ctrl.Draft.HistoryEnabled {
			t.Fatal("切回常规页不应丢失隐私页草稿")
		}

		// 点击取消：丢弃两页草稿、清空密码；重新打开默认回到「常规」。
		if err := tester.Click("取消"); err != nil {
			t.Fatal(err)
		}
		if ctrl.IsOpen() || ctrl.AppLockNewPassword != "" || ctrl.AppLockConfirmPassword != "" || host.applyCalls != 0 {
			t.Fatalf("取消应关闭设置、清空密码且不保存：open=%v pw=%q apply=%d", ctrl.IsOpen(), ctrl.AppLockNewPassword, host.applyCalls)
		}
		ctrl.Open()
		testerReopen := ui.NewTester(ctrl.View, 640, 720)
		genTab, _ := testerReopen.AccessByRole(ui.RoleTab, "常规")
		if !genTab.Selected || ctrl.Min != "0" || ctrl.Draft.AppLockEnabled || ctrl.Draft.HistoryEnabled {
			t.Fatalf("重开设置应回到常规页且草稿已还原：genSelected=%v min=%q lock=%v hist=%v", genTab.Selected, ctrl.Min, ctrl.Draft.AppLockEnabled, ctrl.Draft.HistoryEnabled)
		}
	})

	t.Run("跨页保存统一校验并定位到出错页面，两页合法时一起保存", func(t *testing.T) {
		host := newFakeSettingsHost()
		ctrl := New(host)
		ctrl.Open()

		tester := ui.NewTester(ctrl.View, 640, 720)
		// 在隐私页勾选启用应用锁但不填密码，切回常规页点击保存 -> 应定位到隐私页并显示错误。
		if err := tester.Click("隐私与安全"); err != nil {
			t.Fatal(err)
		}
		ctrl.Draft.AppLockEnabled = true
		if err := tester.Click("常规"); err != nil {
			t.Fatal(err)
		}
		if err := tester.Click("保存"); err != nil {
			t.Fatal(err)
		}
		privTab, _ := tester.AccessByRole(ui.RoleTab, "隐私与安全")
		if !privTab.Selected || !tester.HasText("独立密码") || !ctrl.IsOpen() {
			t.Fatalf("隐私页校验失败应自动切到隐私页并显示错误：privSelected=%v texts=%v", privTab.Selected, tester.Texts())
		}

		// 补全合法密码，但常规页输入非法不透明度范围 -> 在隐私页点击保存应定位到常规页并显示错误。
		ctrl.AppLockNewPassword = "valid-pw"
		ctrl.AppLockConfirmPassword = "valid-pw"
		ctrl.Min = "80"
		ctrl.Max = "20"
		if err := tester.Click("保存"); err != nil {
			t.Fatal(err)
		}
		genTab, _ := tester.AccessByRole(ui.RoleTab, "常规")
		if !genTab.Selected || !tester.HasText("下限不能大于上限") || !ctrl.IsOpen() {
			t.Fatalf("常规页校验失败应自动切到常规页并显示错误：genSelected=%v texts=%v", genTab.Selected, tester.Texts())
		}

		// 修正不透明度后点击保存 -> 两页修改一起保存并关闭。
		ctrl.Min = "15"
		ctrl.Max = "95"
		if err := tester.Click("保存"); err != nil {
			t.Fatal(err)
		}
		if ctrl.IsOpen() || host.applyCalls != 1 || host.lastApplied.MinOpacity != 15 || !host.lastApplied.AppLockEnabled {
			t.Fatalf("修正后应统一保存两页草稿：open=%v calls=%d applied=%+v", ctrl.IsOpen(), host.applyCalls, host.lastApplied)
		}
	})

	t.Run("跨页关闭历史触发底部清空确认，返回修改不删数据，确认后统一保存", func(t *testing.T) {
		host := newFakeSettingsHost()
		host.current.HistoryEnabled = true
		ctrl := New(host)
		ctrl.Open()

		tester := ui.NewTester(ctrl.View, 640, 720)
		// 在隐私页关闭历史，再切回常规页修改下限并点保存。
		if err := tester.Click("隐私与安全"); err != nil {
			t.Fatal(err)
		}
		ctrl.Draft.HistoryEnabled = false
		if err := tester.Click("常规"); err != nil {
			t.Fatal(err)
		}
		ctrl.Min = "10"
		if err := tester.Click("保存"); err != nil {
			t.Fatal(err)
		}
		if !ctrl.ConfirmingClear() || !tester.HasText("无法恢复") || !tester.HasText("确认清空并保存") {
			t.Fatalf("跨页关闭历史应在底部可见清空确认：confirming=%v texts=%v", ctrl.ConfirmingClear(), tester.Texts())
		}
		if host.applyCalls != 0 {
			t.Fatal("未确认清空前不得执行保存")
		}

		// 点返回修改：留在设置内不保存；再次切页不触发清空。
		if err := tester.Click("返回修改"); err != nil {
			t.Fatal(err)
		}
		if ctrl.ConfirmingClear() || host.applyCalls != 0 {
			t.Fatal("返回修改后应退出确认且不保存")
		}
		if err := tester.Click("隐私与安全"); err != nil {
			t.Fatal(err)
		}
		if host.applyCalls != 0 {
			t.Fatal("切页不得触发清空")
		}

		// 再次保存并点击「确认清空并保存」：两页草稿一起生效。
		if err := tester.Click("保存"); err != nil {
			t.Fatal(err)
		}
		if err := tester.Click("确认清空并保存"); err != nil {
			t.Fatal(err)
		}
		if ctrl.IsOpen() || host.applyCalls != 1 || host.lastApplied.MinOpacity != 10 || host.lastApplied.HistoryEnabled {
			t.Fatalf("确认清空并保存后应统一保存两页修改：open=%v calls=%d applied=%+v", ctrl.IsOpen(), host.applyCalls, host.lastApplied)
		}
	})

	t.Run("隐私页待清理重试入口仅在隐私页可见且支持一键重试", func(t *testing.T) {
		host := newFakeSettingsHost()
		host.pendingHist = true
		ctrl := New(host)
		ctrl.Open()

		tester := ui.NewTester(ctrl.View, 640, 720)
		if tester.HasText("重试清理") {
			t.Fatal("常规页不应显示隐私页的待清理重试入口")
		}
		if err := tester.Click("隐私与安全"); err != nil {
			t.Fatal(err)
		}
		if !tester.HasText("重试清理") {
			t.Fatalf("隐私页应显示重试清理入口：%v", tester.Texts())
		}
		if err := tester.Click("重试清理"); err != nil {
			t.Fatal(err)
		}
		if host.retryCalls != 1 || host.pendingHist {
			t.Fatalf("点击重试清理应触发清理并清除待清理态：calls=%d pending=%v", host.retryCalls, host.pendingHist)
		}
		for _, txt := range tester.Texts() {
			if strings.Contains(txt, "上次清空尚未完成") {
				t.Fatalf("重试成功后不应再显示待清理警告：%q", txt)
			}
		}
	})
}

func TestSettingsContinuousDialogLifecycleOnSingleTester(t *testing.T) {
	host := newFakeSettingsHost()
	ctrl := New(host)
	tester := ui.NewTester(ctrl.View, 640, 720)

	// 1. 初始关闭无弹窗 -> 打开后显示常规页并聚焦下限输入框。
	if tester.HasText("不透明度范围") {
		t.Fatalf("未打开设置时不应显示设置弹窗：%v", tester.Texts())
	}
	ctrl.Open()
	tester.Frame()
	if !tester.HasText("不透明度范围") || !tester.Focused("不透明度下限") {
		t.Fatalf("打开设置应显示常规页并聚焦下限：focused=%v texts=%v", tester.Focused("不透明度下限"), tester.Texts())
	}

	// 2. 边界与非法值校验 -> 保存失败留窗显示错误 -> 取消后重开还原草稿与清除错误。
	ctrl.Min, ctrl.Max = "101", "100"
	ctrl.SyncUI()
	tester.Frame()
	if err := tester.Click("保存"); err != nil {
		t.Fatal(err)
	}
	if !ctrl.IsOpen() || !tester.HasText("0% 至 100%") {
		t.Fatalf("非法透明度边界应拦截并展示错误：open=%v texts=%v", ctrl.IsOpen(), tester.Texts())
	}
	if err := tester.Click("取消"); err != nil {
		t.Fatal(err)
	}
	if ctrl.IsOpen() || tester.HasText("不透明度范围") {
		t.Fatalf("取消应关闭弹窗：open=%v texts=%v", ctrl.IsOpen(), tester.Texts())
	}

	// 同一视图重开：草稿还原为 0-100，错误提示消失。
	ctrl.Open()
	tester.Frame()
	if ctrl.Min != "0" || ctrl.Max != "100" || tester.HasText("0% 至 100%") {
		t.Fatalf("重开设置应恢复保存值并清空错误：min=%q max=%q texts=%v", ctrl.Min, ctrl.Max, tester.Texts())
	}

	// 3. 宿主保存失败保留草稿并展示错误，修复后保存成功关闭弹窗。
	host.applyErr = errors.New("磁盘写入失败")
	ctrl.Min, ctrl.Max = "0", "100"
	ctrl.SyncUI()
	tester.Frame()
	if err := tester.Click("保存"); err != nil {
		t.Fatal(err)
	}
	if !ctrl.IsOpen() || !tester.HasText("磁盘写入失败") {
		t.Fatalf("保存失败应留在弹窗并显示错误：open=%v texts=%v", ctrl.IsOpen(), tester.Texts())
	}
	host.applyErr = nil
	if err := tester.Click("保存"); err != nil {
		t.Fatal(err)
	}
	if ctrl.IsOpen() || host.current.MinOpacity != 0 || host.current.MaxOpacity != 100 {
		t.Fatalf("修复后应保存边界值并关闭弹窗：open=%v cur=%+v", ctrl.IsOpen(), host.current)
	}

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
