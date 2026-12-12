package library

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"ghostfish/internal/applock"

	"github.com/egoist/mygo"
)

type memSecretStore struct {
	items  map[string][]byte
	getErr error
	setErr error
}

func newMemSecretStore() *memSecretStore {
	return &memSecretStore{items: make(map[string][]byte)}
}

func (s *memSecretStore) Get(key string) ([]byte, error) {
	if s.getErr != nil {
		return nil, s.getErr
	}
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

func newTestPair(t *testing.T, histOn, bookOn bool) (*applock.Manager, *Manager, *memSecretStore, string, *time.Time) {
	t.Helper()
	dir := t.TempDir()
	store := newMemSecretStore()
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		Now:       func() time.Time { return now },
	})
	lockMgr.CheckStartup()
	lib := New(Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   histOn,
		BookmarksEnabled: bookOn,
		Now:              func() time.Time { now = now.Add(time.Second); return now },
	})
	lockMgr.AddObserver(lib.Observer())
	return lockMgr, lib, store, dir, &now
}

func TestNormalizeURLRules(t *testing.T) {
	valid := []struct {
		in   string
		want string
	}{
		{"HTTPS://Example.COM:443", "https://example.com/"},
		{"http://EXAMPLE.com:80/", "http://example.com/"},
		{"https://example.com:8443/Path/Case?b=2&a=1#frag", "https://example.com:8443/Path/Case?b=2&a=1"},
		{"https://example.com/path/case?a=1&b=2#other", "https://example.com/path/case?a=1&b=2"},
		{"https://example.com/search?q=golang&page=2&lang=zh", "https://example.com/search?q=golang&page=2&lang=zh"},
	}
	for _, tc := range valid {
		got, reason, ok := NormalizeURL(tc.in)
		if !ok || got != tc.want {
			t.Fatalf("NormalizeURL(%q) = (%q, %q, %v), want (%q, true)", tc.in, got, reason, ok, tc.want)
		}
	}

	// 验证规范化等价和差异。
	a1, _, _ := NormalizeURL("HTTPS://Example.COM:443#top")
	a2, _, _ := NormalizeURL("https://example.com/#bottom")
	if a1 != a2 {
		t.Fatalf("等价网址规范化后应一致：%q != %q", a1, a2)
	}
	p1, _, _ := NormalizeURL("https://example.com/Docs")
	p2, _, _ := NormalizeURL("https://example.com/docs")
	if p1 == p2 {
		t.Fatal("路径大小写不同应区分")
	}
	q1, _, _ := NormalizeURL("https://example.com/s?a=1&b=2")
	q2, _, _ := NormalizeURL("https://example.com/s?b=2&a=1")
	if q1 == q2 {
		t.Fatal("普通查询参数顺序应保留")
	}

	rejected := []string{
		"",
		"about:blank",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"https://alice:secret@example.com/private",
		"https://alice@example.com/private",
		"https://example.com/cb?token=abc",
		"https://example.com/cb?ACCESS_TOKEN=abc",
		"https://example.com/cb?%74%6f%6b%65%6e=abc",
		"https://example.com/s3?X-Amz-Signature=deadbeef&foo=bar",
		"https://example.com/oauth?code=12345&state=ok",
		"https://example.com/login?Password=123",
		"https://example.com/api?api_key=xyz",
		"https://example.com/api?%61%70%69%5f%6b%65%79=xyz",
		"https://example.com/app?sessionId=999",
	}
	for _, raw := range rejected {
		if got, reason, ok := NormalizeURL(raw); ok || reason == "" {
			t.Fatalf("NormalizeURL(%q) should reject, got (%q, %q, %v)", raw, got, reason, ok)
		}
	}
}

func TestEncryptedRoundTripSwapFailurePermissionsAndFailurePreserve(t *testing.T) {
	lockMgr, lib, store, dir, _ := newTestPair(t, true, true)

	// 无锁状态下历史和收藏均加密保存。
	if _, _, recorded, err := lib.RecordVisit("https://example.com/secret-page", "Secret Title"); err != nil || !recorded {
		t.Fatalf("record visit failed: recorded=%v err=%v", recorded, err)
	}
	if _, err := lib.AddBookmark("https://docs.example.org/guide", "My Guide"); err != nil {
		t.Fatalf("add bookmark failed: %v", err)
	}

	histPath := filepath.Join(dir, HistoryFileName)
	bookPath := filepath.Join(dir, BookmarksFileName)
	histRaw, err := os.ReadFile(histPath)
	if err != nil {
		t.Fatal(err)
	}
	bookRaw, err := os.ReadFile(bookPath)
	if err != nil {
		t.Fatal(err)
	}
	// 无锁时也必须是密文，不得含明文网址或标题，且权限为 0600。
	if bytes.Contains(histRaw, []byte("secret-page")) || bytes.Contains(histRaw, []byte("Secret Title")) {
		t.Fatal("history.enc 不得包含明文")
	}
	if bytes.Contains(bookRaw, []byte("docs.example.org")) || bytes.Contains(bookRaw, []byte("My Guide")) {
		t.Fatal("bookmarks.enc 不得包含明文")
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{histPath, bookPath} {
			fi, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if perm := fi.Mode().Perm(); perm != 0o600 {
				t.Fatalf("%s permissions = %o, want 0600", p, perm)
			}
		}
	}

	// 验证独立往返。
	lib2 := New(Options{DataDir: dir, Crypto: lockMgr, HistoryEnabled: true, BookmarksEnabled: true})
	if err := lib2.Reload(); err != nil {
		t.Fatal(err)
	}
	hEntries, err := lib2.HistoryEntries()
	if err != nil || len(hEntries) != 1 || hEntries[0].Title != "Secret Title" {
		t.Fatalf("history reload = %+v err=%v", hEntries, err)
	}
	bEntries, err := lib2.BookmarkEntries()
	if err != nil || len(bEntries) != 1 || bEntries[0].Title != "My Guide" {
		t.Fatalf("bookmarks reload = %+v err=%v", bEntries, err)
	}

	// 互换两类密文文件必须触发认证失败，且不得覆盖原文件。
	if err := os.WriteFile(histPath, bookRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	libSwap := New(Options{DataDir: dir, Crypto: lockMgr, HistoryEnabled: true, BookmarksEnabled: true})
	if err := libSwap.Reload(); !errors.Is(err, ErrCorrupted) {
		t.Fatalf("swapped file reload = %v, want ErrCorrupted", err)
	}
	afterSwap, _ := os.ReadFile(histPath)
	if !bytes.Equal(afterSwap, bookRaw) {
		t.Fatal("损坏或类型不匹配的文件不得被覆盖")
	}
	// 还原 history.enc。
	if err := os.WriteFile(histPath, histRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	// 写入失败时保留原文件，不残留临时文件。
	failWrite := New(Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
		RenameFile: func(oldPath, newPath string) error {
			// 验证临时文件内也是密文、权限为 0600。
			tmpBytes, rErr := os.ReadFile(oldPath)
			if rErr != nil {
				return rErr
			}
			if bytes.Contains(tmpBytes, []byte("second.example.com")) {
				t.Error("临时文件不得含明文")
			}
			if runtime.GOOS != "windows" {
				if fi, sErr := os.Stat(oldPath); sErr == nil && fi.Mode().Perm() != 0o600 {
					t.Errorf("临时文件权限应为 0600，实际 %o", fi.Mode().Perm())
				}
			}
			return errors.New("injected rename failure")
		},
	})
	if err := failWrite.Reload(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := failWrite.RecordVisit("https://second.example.com", "Second"); err == nil {
		t.Fatal("expected write failure")
	}
	keptRaw, _ := os.ReadFile(histPath)
	if !bytes.Equal(keptRaw, histRaw) {
		t.Fatal("写入失败时应保留原文件")
	}
	// 确认无残留临时文件。
	dirEntries, _ := os.ReadDir(dir)
	for _, de := range dirEntries {
		if strings.Contains(de.Name(), ".tmp.") {
			t.Fatalf("写入失败后残留临时文件：%s", de.Name())
		}
	}

	// 钥匙串不可用时禁止回退到明文。
	store.getErr = errors.New("keychain unavailable")
	lockNoKey := applock.New(applock.Options{DataDir: dir, Secrets: store, KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1}})
	libNoKey := New(Options{DataDir: dir, Crypto: lockNoKey, HistoryEnabled: true, BookmarksEnabled: true})
	if _, _, _, err := libNoKey.RecordVisit("https://fallback.example.com", "No Plain"); err == nil {
		t.Fatal("钥匙串不可用时禁止回退明文写入")
	}
}

func TestLockUnlockResetAndLateWriteRejection(t *testing.T) {
	lockMgr, lib, _, dir, _ := newTestPair(t, true, true)
	if err := lockMgr.Enable("pw-lib"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lib.RecordVisit("https://one.example.com", "One"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddBookmark("https://fav.example.com", "Fav"); err != nil {
		t.Fatal(err)
	}

	// 捕获一次旧会话和旧代次的延迟写入。
	oldSess := lockMgr.Session()
	lib.mu.Lock()
	oldEpoch := lib.historyEpoch
	lib.mu.Unlock()

	// 锁定：内存列表清空，无法读写，磁盘密文保留。
	lockMgr.Lock()
	if _, err := lib.HistoryEntries(); !errors.Is(err, applock.ErrLocked) {
		t.Fatalf("locked history read = %v", err)
	}
	if lib.IsBookmarked("https://fav.example.com") {
		t.Fatal("锁定时不得暴露收藏星标状态")
	}
	if err := lib.writeCategoryEncrypted(true, oldSess, oldEpoch, historyFile{Version: 1, Entries: []HistoryEntry{{URL: "https://stale.example.com"}}}); err == nil {
		t.Fatal("锁定后延迟写入必须被拒绝")
	}

	// 解锁后恢复历史与收藏。
	if _, err := lockMgr.Unlock("pw-lib"); err != nil {
		t.Fatal(err)
	}
	h, err := lib.HistoryEntries()
	if err != nil || len(h) != 1 || h[0].URL != "https://one.example.com/" {
		t.Fatalf("unlocked history = %+v err=%v", h, err)
	}
	b, err := lib.BookmarkEntries()
	if err != nil || len(b) != 1 || b[0].URL != "https://fav.example.com/" {
		t.Fatalf("unlocked bookmarks = %+v err=%v", b, err)
	}

	// 延迟旧任务即便在解锁后也因会话编号过期而被拒绝。
	if err := lib.writeCategoryEncrypted(true, oldSess, oldEpoch, historyFile{Version: 1, Entries: []HistoryEntry{{URL: "https://stale.example.com"}}}); !errors.Is(err, applock.ErrStaleSession) {
		t.Fatalf("stale write after unlock = %v, want ErrStaleSession", err)
	}

	// 忘记密码确认重置：两类文件和内存均清空。
	lockMgr.Lock()
	if err := lockMgr.Reset(nil); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{HistoryFileName, BookmarksFileName} {
		if _, err := os.Stat(filepath.Join(dir, f)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("重置后应删除 %s: err=%v", f, err)
		}
	}
}

func TestPendingCleanupInterruptAndIndependentCategories(t *testing.T) {
	lockMgr, _, _, dir, _ := newTestPair(t, true, true)
	failHistoryRemove := true
	lib := New(Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
		RemoveFile: func(path string) error {
			if failHistoryRemove && strings.HasSuffix(path, HistoryFileName) {
				return errors.New("permission denied")
			}
			return os.Remove(path)
		},
	})
	if _, _, _, err := lib.RecordVisit("https://h.example.com", "H"); err != nil {
		t.Fatal(err)
	}
	if _, err := lib.AddBookmark("https://b.example.com", "B"); err != nil {
		t.Fatal(err)
	}

	// 仅关闭历史且删除失败：历史进入待清理隔离状态，禁止重新开启；收藏夹完全不受影响！
	if err := lib.ApplyToggleChange(false, true); err == nil {
		t.Fatal("expected history cleanup failure")
	}
	ph, pb := lib.PendingCleanup()
	if !ph || pb {
		t.Fatalf("pending = (%v, %v), want (true, false)", ph, pb)
	}
	if err := lib.ApplyToggleChange(true, true); !errors.Is(err, ErrPendingCleanup) {
		t.Fatalf("re-enable during pending cleanup = %v, want ErrPendingCleanup", err)
	}
	bEntries, err := lib.BookmarkEntries()
	if err != nil || len(bEntries) != 1 {
		t.Fatalf("收藏夹不应受历史清理失败影响：%+v err=%v", bEntries, err)
	}

	// 模拟进程中断重启：重新构造 Manager 仍检测到 pendingHistory，禁止读取旧历史或直接开启。
	libRestart := New(Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   true, // 即使配置意外为 true，待清理标记也必须强制隔离！
		BookmarksEnabled: true,
	})
	_ = libRestart.Reload()
	if ph2, _ := libRestart.PendingCleanup(); !ph2 || libRestart.HistoryEnabled() {
		t.Fatalf("重启后应维持待清理隔离状态：pending=%v enabled=%v", ph2, libRestart.HistoryEnabled())
	}
	// 重试清理成功 -> 再开启历史时为空列表，而收藏夹仍保留！
	if err := libRestart.RetryPendingCleanup(); err != nil {
		t.Fatalf("retry cleanup failed: %v", err)
	}
	if err := libRestart.ApplyToggleChange(true, true); err != nil {
		t.Fatalf("re-enable after cleanup failed: %v", err)
	}
	hAfter, err := libRestart.HistoryEntries()
	if err != nil || len(hAfter) != 0 {
		t.Fatalf("清理完成后再开启历史应为空：%+v err=%v", hAfter, err)
	}
	bAfter, err := libRestart.BookmarkEntries()
	if err != nil || len(bAfter) != 1 || bAfter[0].URL != "https://b.example.com/" {
		t.Fatalf("收藏夹应保持原样：%+v err=%v", bAfter, err)
	}
}

func TestHistory500LimitDedupTitleAndBookmarkIndependence(t *testing.T) {
	_, lib, _, _, _ := newTestPair(t, true, true)

	// 收藏最早访问的网址，确认 501 条淘汰历史时保留收藏。
	firstURL := "https://site-000.example.com/"
	if _, err := lib.AddBookmark(firstURL, "My Custom Name"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxHistoryEntries; i++ {
		u := fmt.Sprintf("https://site-%03d.example.com", i)
		if _, _, _, err := lib.RecordVisit(u, fmt.Sprintf("Title %d", i)); err != nil {
			t.Fatalf("record %d failed: %v", i, err)
		}
	}
	// 重访第 10 条（含大小写、默认端口和锚点）应移到首位，总数仍 500。
	vid, canon, recorded, err := lib.RecordVisit("HTTPS://SITE-010.example.com:443#section", "Initial 10")
	if err != nil || !recorded {
		t.Fatalf("revisit failed: %v", err)
	}
	entries, err := lib.HistoryEntries()
	if err != nil || len(entries) != MaxHistoryEntries || entries[0].URL != "https://site-010.example.com/" {
		t.Fatalf("revisit ordering failed: len=%d first=%+v", len(entries), entries[0])
	}
	// 延迟标题更新仅修改匹配的同一次访问，不新增访问。
	if err := lib.UpdateVisitTitle(vid, canon, "Updated Title 10"); err != nil {
		t.Fatal(err)
	}
	entries, _ = lib.HistoryEntries()
	if entries[0].Title != "Updated Title 10" || len(entries) != MaxHistoryEntries {
		t.Fatalf("delayed title update failed: len=%d first=%+v", len(entries), entries[0])
	}

	// 访问第 501 个不同网址：仅淘汰最旧的历史 site-000，同网址的收藏保留且名称未改。
	if _, _, _, err := lib.RecordVisit("https://site-501.example.com", "Site 501"); err != nil {
		t.Fatal(err)
	}
	entries, _ = lib.HistoryEntries()
	if len(entries) != MaxHistoryEntries {
		t.Fatalf("len = %d, want %d", len(entries), MaxHistoryEntries)
	}
	for _, e := range entries {
		if e.URL == firstURL {
			t.Fatal("最旧的历史记录应被淘汰")
		}
	}
	bm, ok := lib.BookmarkForURL(firstURL)
	if !ok || bm.Title != "My Custom Name" {
		t.Fatalf("501 条淘汰不应影响收藏：ok=%v bm=%+v", ok, bm)
	}

	// 单条删除与全部清空历史：收藏不变，历史开关仍开启。
	if err := lib.DeleteHistory("https://site-501.example.com/"); err != nil {
		t.Fatal(err)
	}
	// 已删除条目的延迟标题更新不得复活该记录。
	if err := lib.UpdateVisitTitle(vid, "https://site-501.example.com/", "Ghost"); err != nil {
		t.Fatal(err)
	}
	if err := lib.ClearHistory(); err != nil {
		t.Fatal(err)
	}
	entries, _ = lib.HistoryEntries()
	if len(entries) != 0 || !lib.HistoryEnabled() {
		t.Fatalf("clear history failed: len=%d enabled=%v", len(entries), lib.HistoryEnabled())
	}
	if !lib.IsBookmarked(firstURL) {
		t.Fatal("清空历史不得影响收藏")
	}

	// 关闭历史后仍可独立收藏、改名、取消收藏，且改名后不被重访或标题更新覆盖。
	if err := lib.ApplyToggleChange(false, true); err != nil {
		t.Fatal(err)
	}
	added, err := lib.AddBookmark("https://only-bookmark.example.com/page", "")
	if err != nil || added.Title != "https://only-bookmark.example.com/page" {
		t.Fatalf("无标题收藏应回落网址：%+v err=%v", added, err)
	}
	if err := lib.RenameBookmark(added.URL, "常用文档"); err != nil {
		t.Fatal(err)
	}
	// 再次对同一网址调用 AddBookmark 应保留自定义名称和原收藏时间顺序。
	again, err := lib.AddBookmark("HTTPS://ONLY-BOOKMARK.example.com:443/page#h", "Web Page Title")
	if err != nil || again.Title != "常用文档" || again.CreatedAt != added.CreatedAt {
		t.Fatalf("重复收藏不应改写名称或时间：%+v", again)
	}
	bms, _ := lib.BookmarkEntries()
	if len(bms) != 2 || bms[0].URL != added.URL || bms[1].URL != firstURL {
		t.Fatalf("收藏应按收藏时间倒序：%+v", bms)
	}
	if err := lib.RemoveBookmark(added.URL); err != nil {
		t.Fatal(err)
	}
	if lib.IsBookmarked(added.URL) {
		t.Fatal("取消收藏后应立即移除")
	}
}

func TestCleanupMarkerFailuresAndVisitByURLEviction(t *testing.T) {
	t.Run("待清理标记落盘失败不改写内存状态", func(t *testing.T) {
		lockMgr, _, _, dir, _ := newTestPair(t, true, true)
		failCleanupWrite := false
		lib := New(Options{
			DataDir:          dir,
			Crypto:           lockMgr,
			HistoryEnabled:   true,
			BookmarksEnabled: true,
			WriteTempFile: func(path string, data []byte) error {
				if failCleanupWrite && strings.Contains(path, CleanupStateFileName) {
					return errors.New("disk full")
				}
				return writePrivateFile(path, data)
			},
		})
		if _, _, _, err := lib.RecordVisit("https://keep.example.com/", "Keep"); err != nil {
			t.Fatal(err)
		}
		failCleanupWrite = true
		if err := lib.BeginCleanup(true, false); err == nil {
			t.Fatal("待清理标记落盘失败应报错")
		}
		if ph, _ := lib.PendingCleanup(); ph || !lib.HistoryEnabled() {
			t.Fatalf("落盘失败不应修改内存状态：pending=%v enabled=%v", ph, lib.HistoryEnabled())
		}
	})

	t.Run("移除待清理标记失败时保持 pending 禁止提前重开", func(t *testing.T) {
		lockMgr, _, _, dir, _ := newTestPair(t, true, true)
		failCleanupRemove := true
		lib := New(Options{
			DataDir:          dir,
			Crypto:           lockMgr,
			HistoryEnabled:   true,
			BookmarksEnabled: true,
			RemoveFile: func(path string) error {
				if failCleanupRemove && strings.HasSuffix(path, CleanupStateFileName) {
					return errors.New("cleanup marker locked")
				}
				return os.Remove(path)
			},
		})
		if _, _, _, err := lib.RecordVisit("https://del.example.com/", "Del"); err != nil {
			t.Fatal(err)
		}
		if err := lib.ClearCategories(true, false); err == nil {
			t.Fatal("移除待清理标记失败应报错")
		}
		// 磁盘标记未成功移除前，内存中 pendingHistory 必须仍为 true 并阻止重开！
		if ph, _ := lib.PendingCleanup(); !ph {
			t.Fatal("移除磁盘标记失败时不得清除内存 pending 标志")
		}
		if err := lib.EnableCategories(true, false); !errors.Is(err, ErrPendingCleanup) {
			t.Fatalf("磁盘标记未清除前应禁止重开：%v", err)
		}
		// 解除故障重试成功后方可重新开启为空。
		failCleanupRemove = false
		if err := lib.RetryPendingCleanup(); err != nil {
			t.Fatalf("重试移除标记失败：%v", err)
		}
		if ph, _ := lib.PendingCleanup(); ph {
			t.Fatal("重试成功后应清除 pending")
		}
		if err := lib.EnableCategories(true, false); err != nil {
			t.Fatalf("重试成功后重开失败：%v", err)
		}
		if h, _ := lib.HistoryEntries(); len(h) != 0 {
			t.Fatalf("重开后应为空：%v", h)
		}
	})

	t.Run("超过 500 条淘汰历史时同步清理 visitByURL", func(t *testing.T) {
		_, lib, _, _, _ := newTestPair(t, true, false)
		for i := 0; i < MaxHistoryEntries+5; i++ {
			if _, _, _, err := lib.RecordVisit(fmt.Sprintf("https://evict-%03d.example.com/", i), "T"); err != nil {
				t.Fatal(err)
			}
		}
		lib.mu.Lock()
		visitCount := len(lib.visitByURL)
		lib.mu.Unlock()
		if visitCount > MaxHistoryEntries {
			t.Fatalf("visitByURL 未同步清理淘汰项：len=%d, want <= %d", visitCount, MaxHistoryEntries)
		}
	})
}
