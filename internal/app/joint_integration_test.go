package app

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"ghostfish/internal/applock"
	cfg "ghostfish/internal/config"
	"ghostfish/internal/library"
)

// TestJointAppLockAndLibraryLifecycle 在隔离目录联合验证两项变更：
// 启锁、换密、关闭锁、分别清空、重启、重新开启与忘记密码重置，核对内存列表与磁盘密文。
func TestJointAppLockAndLibraryLifecycle(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecrets()
	now := time.Date(2026, 12, 12, 14, 0, 0, 0, time.UTC)
	nextTime := func() time.Time { now = now.Add(time.Second); return now }

	newStack := func(histOn, bookOn bool) (*applock.Manager, *library.Manager) {
		lm := applock.New(applock.Options{
			DataDir:   dir,
			Secrets:   store,
			KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
			Now:       nextTime,
		})
		lib := library.New(library.Options{
			DataDir:          dir,
			Crypto:           lm,
			HistoryEnabled:   histOn,
			BookmarksEnabled: bookOn,
			Now:              nextTime,
		})
		lm.AddObserver(lib.Observer())
		return lm, lib
	}

	// 1. 无锁启用历史与收藏并写入记录，核对磁盘始终是密文。
	lm1, lib1 := newStack(true, true)
	if st := lm1.CheckStartup(); st.NeedsUnlock {
		t.Fatalf("unexpected lock: %+v", st)
	}
	if _, _, _, err := lib1.RecordVisit("https://alpha.example.com/secret", "Alpha Page"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib1.AddBookmark("https://beta.example.com/doc", "Beta Doc"); err != nil {
		t.Fatal(err)
	}
	histRaw, err := os.ReadFile(filepath.Join(dir, library.HistoryFileName))
	if err != nil || bytes.Contains(histRaw, []byte("alpha.example.com")) {
		t.Fatalf("history.enc 应存在且为密文: err=%v", err)
	}
	bookRaw, err := os.ReadFile(filepath.Join(dir, library.BookmarksFileName))
	if err != nil || bytes.Contains(bookRaw, []byte("beta.example.com")) {
		t.Fatalf("bookmarks.enc 应存在且为密文: err=%v", err)
	}

	// 2. 开启应用锁 -> 重启 -> 锁定期间无法读取内存/磁盘 -> 解锁后内容原样恢复。
	if err := lm1.Enable("Joint-Pass-1"); err != nil {
		t.Fatal(err)
	}
	lm2, lib2 := newStack(true, true)
	if st := lm2.CheckStartup(); !st.NeedsUnlock {
		t.Fatalf("重启后应锁定：%+v", st)
	}
	if _, err := lib2.HistoryEntries(); !errors.Is(err, applock.ErrLocked) {
		t.Fatalf("锁定期间应拒绝读取历史：%v", err)
	}
	if _, err := lib2.BookmarkEntries(); !errors.Is(err, applock.ErrLocked) {
		t.Fatalf("锁定期间应拒绝读取收藏：%v", err)
	}
	if _, err := lm2.Unlock("Joint-Pass-1"); err != nil {
		t.Fatal(err)
	}
	if h, err := lib2.HistoryEntries(); err != nil || len(h) != 1 || h[0].Title != "Alpha Page" {
		t.Fatalf("解锁后历史恢复异常：%+v err=%v", h, err)
	}
	if b, err := lib2.BookmarkEntries(); err != nil || len(b) != 1 || b[0].Title != "Beta Doc" {
		t.Fatalf("解锁后收藏恢复异常：%+v err=%v", b, err)
	}

	// 3. 修改密码 -> 锁定 -> 旧密码失败、新密码成功且记录可读。
	if err := lm2.ChangePassword("Joint-Pass-1", "Joint-Pass-2"); err != nil {
		t.Fatal(err)
	}
	lm2.Lock()
	if _, err := lm2.Unlock("Joint-Pass-1"); !errors.Is(err, applock.ErrWrongPassword) {
		t.Fatalf("旧密码应失效：%v", err)
	}
	if _, err := lm2.Unlock("Joint-Pass-2"); err != nil {
		t.Fatal(err)
	}
	if b, err := lib2.BookmarkEntries(); err != nil || len(b) != 1 {
		t.Fatalf("换密后收藏可读性异常：%+v err=%v", b, err)
	}

	// 4. 关闭应用锁 -> 重启免密码 -> 记录仍加密且可读。
	if err := lm2.Disable("Joint-Pass-2"); err != nil {
		t.Fatal(err)
	}
	lm3, lib3 := newStack(true, true)
	if st := lm3.CheckStartup(); st.NeedsUnlock {
		t.Fatalf("关闭锁后重启不应锁定：%+v", st)
	}
	if err := lib3.Reload(); err != nil {
		t.Fatal(err)
	}
	if h, _ := lib3.HistoryEntries(); len(h) != 1 {
		t.Fatalf("关闭锁后历史应保留：%+v", h)
	}
	if b, _ := lib3.BookmarkEntries(); len(b) != 1 {
		t.Fatalf("关闭锁后收藏应保留：%+v", b)
	}

	// 5. 单独清空历史 -> 重启并重新开启历史为空，收藏始终保留。
	if err := lib3.ApplyToggleChange(false, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, library.HistoryFileName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("关闭历史应删除 history.enc: %v", err)
	}
	lm4, lib4 := newStack(false, true)
	lm4.CheckStartup()
	_ = lib4.Reload()
	if err := lib4.ApplyToggleChange(true, true); err != nil {
		t.Fatal(err)
	}
	if h, _ := lib4.HistoryEntries(); len(h) != 0 {
		t.Fatalf("重启再开历史应为空：%+v", h)
	}
	if b, _ := lib4.BookmarkEntries(); len(b) != 1 || b[0].Title != "Beta Doc" {
		t.Fatalf("单独清空历史不得影响收藏：%+v", b)
	}

	// 6. 重新开启应用锁 -> 写入新历史 -> 通过 Session 忘记密码确认重置 -> 两类文件和密钥全部清空，开关与状态一致。
	if err := lm4.Enable("Joint-Pass-3"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lib4.RecordVisit("https://gamma.example.com/", "Gamma"); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	stCfg := cfg.DefaultSettings()
	stCfg.AppLockEnabled = true
	stCfg.HistoryEnabled = true
	stCfg.BookmarksEnabled = true
	if err := cfg.SaveState(statePath, cfg.State{Opacity: .85, Settings: &stCfg}); err != nil {
		t.Fatal(err)
	}

	lm5, lib5 := newStack(true, true)
	main := &fakeMainHost{}
	unlock := &fakeUnlockHost{events: &main.events, syncRun: true}
	sess := NewSession(lm5, statePath, main, unlock)
	t.Cleanup(sess.Release)
	if err := sess.Start(dir, "https://ignored-after-reset.example.com"); err != nil {
		t.Fatal(err)
	}
	sess.UnlockController().RequestResetConfirm()
	sess.UnlockController().ConfirmReset()

	if lm5.Enabled() || lm5.IsLocked() {
		t.Fatalf("重置后应关闭应用锁并解除锁定：enabled=%v locked=%v", lm5.Enabled(), lm5.IsLocked())
	}
	if lib5.HistoryEnabled() || lib5.BookmarksEnabled() {
		t.Fatalf("重置后记录状态应已清空关闭：hist=%v book=%v", lib5.HistoryEnabled(), lib5.BookmarksEnabled())
	}
	for _, f := range []string{library.HistoryFileName, library.BookmarksFileName} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("忘记密码重置后应删除 %s: err=%v", f, err)
		}
	}
	savedAfterReset := cfg.LoadState(statePath, true)
	if savedAfterReset.Settings == nil || savedAfterReset.Settings.AppLockEnabled ||
		savedAfterReset.Settings.HistoryEnabled || savedAfterReset.Settings.BookmarksEnabled {
		t.Fatalf("重置后 state.json 开关应同步关闭：%+v", savedAfterReset.Settings)
	}

	// 7. 验证冷启动重置后无需重启即可直接重新启用历史和收藏、保存并回读！
	if err := lib5.EnableCategories(true, true); err != nil {
		t.Fatalf("冷启动重置后重新启用失败：%v", err)
	}
	if _, _, recorded, err := lib5.RecordVisit("https://after-cold-reset.example.com/", "After Cold Reset"); err != nil || !recorded {
		t.Fatalf("冷启动重置后记录历史失败：recorded=%v err=%v", recorded, err)
	}
	if _, err := lib5.AddBookmark("https://fav-cold-reset.example.com/", "Fav Cold Reset"); err != nil {
		t.Fatalf("冷启动重置后收藏失败：%v", err)
	}
	if err := lib5.Reload(); err != nil {
		t.Fatalf("冷启动重置后回读失败：%v", err)
	}
	if h, err := lib5.HistoryEntries(); err != nil || len(h) != 1 || h[0].Title != "After Cold Reset" {
		t.Fatalf("冷启动重置后历史回读异常：%+v err=%v", h, err)
	}
	if b, err := lib5.BookmarkEntries(); err != nil || len(b) != 1 || b[0].Title != "Fav Cold Reset" {
		t.Fatalf("冷启动重置后收藏回读异常：%+v err=%v", b, err)
	}

	// 8. 验证运行中锁定后确认重置，同样无需重启即可立即重新启用、保存并回读。
	if err := lm5.Enable("Joint-Pass-4"); err != nil {
		t.Fatal(err)
	}
	sess.HandleQuickLock()
	sess.RequestShowUnlock()
	sess.UnlockController().RequestResetConfirm()
	sess.UnlockController().ConfirmReset()
	if err := lib5.EnableCategories(true, true); err != nil {
		t.Fatalf("运行中重置后重新启用失败：%v", err)
	}
	if _, _, recorded, err := lib5.RecordVisit("https://after-run-reset.example.com/", "After Run Reset"); err != nil || !recorded {
		t.Fatalf("运行中重置后记录历史失败：recorded=%v err=%v", recorded, err)
	}
	if _, err := lib5.AddBookmark("https://fav-run-reset.example.com/", "Fav Run Reset"); err != nil {
		t.Fatalf("运行中重置后收藏失败：%v", err)
	}
	if err := lib5.Reload(); err != nil {
		t.Fatalf("运行中重置后回读失败：%v", err)
	}
	if h, err := lib5.HistoryEntries(); err != nil || len(h) != 1 || h[0].Title != "After Run Reset" {
		t.Fatalf("运行中重置后历史回读异常：%+v err=%v", h, err)
	}
	if b, err := lib5.BookmarkEntries(); err != nil || len(b) != 1 || b[0].Title != "Fav Run Reset" {
		t.Fatalf("运行中重置后收藏回读异常：%+v err=%v", b, err)
	}

	// 9. 验证重置时 state.json 保存失败会保留 NeedsResetCompletion，修复后可继续完成重置。
	if err := lm5.Enable("Joint-Pass-5"); err != nil {
		t.Fatal(err)
	}
	blockedStatePath := filepath.Join(dir, "state-as-dir")
	if err := os.MkdirAll(blockedStatePath, 0o700); err != nil {
		t.Fatal(err)
	}
	// 先放一个指向已存在 state.json 但写临时文件会失败的场景：创建 state.json.tmp 目录阻塞 os.WriteFile。
	badStatePath := filepath.Join(dir, "blocked-state.json")
	if err := os.WriteFile(badStatePath, []byte(`{"opacity":0.85,"settings":{"app_lock_enabled":true}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(badStatePath+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	sessFail := NewSession(lm5, badStatePath, main, unlock)
	sessFail.mainStarted = true
	lm5.Lock()
	sessFail.RequestShowUnlock()
	sessFail.UnlockController().RequestResetConfirm()
	sessFail.UnlockController().ConfirmReset()
	if !lm5.NeedsResetCompletion() || !lm5.IsLocked() {
		t.Fatalf("state.json 写入失败时重置不应视为完成：needsReset=%v locked=%v", lm5.NeedsResetCompletion(), lm5.IsLocked())
	}
	// 移除阻塞目录后重试完成重置。
	if err := os.RemoveAll(badStatePath + ".tmp"); err != nil {
		t.Fatal(err)
	}
	sessFail.UnlockController().ConfirmReset()
	if lm5.NeedsResetCompletion() || lm5.IsLocked() || lm5.Enabled() {
		t.Fatalf("移除阻塞后重试重置应成功：needsReset=%v locked=%v enabled=%v", lm5.NeedsResetCompletion(), lm5.IsLocked(), lm5.Enabled())
	}
}
