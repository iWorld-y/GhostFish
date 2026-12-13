package browser

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"ghostfish/internal/applock"
	"ghostfish/internal/auth"
	"ghostfish/internal/library"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type libMemSecrets struct {
	items map[string][]byte
}

func (s *libMemSecrets) Get(k string) ([]byte, error) {
	v, ok := s.items[k]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *libMemSecrets) Set(k string, v []byte) error {
	s.items[k] = append([]byte(nil), v...)
	return nil
}

func (s *libMemSecrets) Delete(k string) error {
	delete(s.items, k)
	return nil
}

func newBrowserWithLibrary(t *testing.T, histOn, bookOn bool) (*Browser, *applock.Manager, *library.Manager) {
	t.Helper()
	dir := t.TempDir()
	now := time.Date(2026, 12, 12, 13, 0, 0, 0, time.UTC)
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   &libMemSecrets{items: map[string][]byte{}},
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		Now:       func() time.Time { return now },
	})
	lockMgr.CheckStartup()
	lib := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   histOn,
		BookmarksEnabled: bookOn,
		Now:              func() time.Time { now = now.Add(time.Second); return now },
	})
	lockMgr.AddObserver(lib.Observer())
	b := &Browser{media: &fakeMediaController{}}
	b.SetLibrary(lib)
	return b, lockMgr, lib
}

func TestNavigationRecordingRedirectInSiteAuthFailStaleAndTitle(t *testing.T) {
	b, _, lib := newBrowserWithLibrary(t, true, true)
	tab := b.tabs.add(nil)

	// 1. 启动/重定向导航：中间地址不记录，最终地址完成后记录一条。
	tab.startPageLoad("http://short.example.com/go", true)
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "http://short.example.com/go"})
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://final.example.com/article"})
	b.handleDidNavigate(tab, nil, "https://final.example.com/article")
	b.handleDidFinishLoad(tab, nil, "https://final.example.com/article")
	entries, err := lib.HistoryEntries()
	if err != nil || len(entries) != 1 || entries[0].URL != "https://final.example.com/article" {
		t.Fatalf("redirect recording failed: %+v err=%v", entries, err)
	}

	// 2. 延迟标题更新：只更新该记录标题，不新增访问。
	b.handleTitleUpdated(tab, nil, "Final Article Title")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 1 || entries[0].Title != "Final Article Title" {
		t.Fatalf("delayed title update failed: %+v", entries)
	}

	// 3. 同文档锚点变化 / 轮询：不新增访问。
	tab.observeURL("https://final.example.com/article#section-2")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 1 {
		t.Fatalf("same-document hash change should not add visit: %+v", entries)
	}

	// 4. 后续站内跳转（openedPage 已经为 true，不依赖 commitPageLoad 返回值）：应正常记录！
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://final.example.com/next", UserInitiated: true})
	b.handleDidNavigate(tab, nil, "https://final.example.com/next")
	b.handleDidFinishLoad(tab, nil, "https://final.example.com/next")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 2 || entries[0].URL != "https://final.example.com/next" {
		t.Fatalf("in-site navigation recording failed: %+v", entries)
	}

	// 5. 加载失败不记录。
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://broken.example.com/"})
	b.handleDidNavigate(tab, nil, "https://broken.example.com/")
	b.handleDidFailLoad(tab, nil, "网络超时")
	b.handleDidFinishLoad(tab, nil, "https://broken.example.com/")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 2 {
		t.Fatalf("failed navigation should not record: %+v", entries)
	}

	// 6. 认证拒绝/等待中间页不记录，认证成功重试后记录最终页。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tab.authPrompt = &authPrompt{
		tab: tab, generation: tab.generation, url: "https://auth.example.com/app",
		need: auth.Need{Scheme: "https", Host: "auth.example.com", Port: 443},
		ctx:  ctx, cancel: cancel, awaitingDenial: true,
	}
	b.handleDidNavigate(tab, nil, "https://auth.example.com/app")
	b.handleDidFinishLoad(tab, nil, "https://auth.example.com/app")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 2 {
		t.Fatalf("auth denial intermediate should not record: %+v", entries)
	}
	// 认证重试成功：authPrepared.attempts > 0，finishAuthLoad 清除 authPrompt 后记录。
	tab.authPrepared = &preparedAuth{credential: &mygo.AuthResponse{Username: "u", Password: "p"}, attempts: 1}
	b.handleDidNavigate(tab, nil, "https://auth.example.com/app")
	b.handleDidFinishLoad(tab, nil, "https://auth.example.com/app")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 3 || entries[0].URL != "https://auth.example.com/app" {
		t.Fatalf("successful auth retry should record final page: %+v", entries)
	}

	// 7. 旧视图回调被忽略（view != tab.view）。
	staleView := &mygo.WebView{}
	b.handleDidNavigate(tab, staleView, "https://stale.example.com/")
	b.handleDidFinishLoad(tab, staleView, "https://stale.example.com/")
	entries, _ = lib.HistoryEntries()
	if len(entries) != 3 {
		t.Fatalf("stale view callback should be ignored: %+v", entries)
	}
}

func TestCrossTabBookmarkSyncAndUnbookmarkableReasons(t *testing.T) {
	b, _, lib := newBrowserWithLibrary(t, false, true)

	// 空白标签点击星标 -> 不允许并说明原因。
	blankTab := b.tabs.add(nil)
	b.toggleCurrentTabBookmark()
	if b.starNotice == "" || lib.IsBookmarked("") {
		t.Fatalf("blank tab should report reason: notice=%q", b.starNotice)
	}

	// 两个标签打开规范化后相同的网址。
	tab1 := blankTab
	tab1.openedPage = true
	tab1.url = "https://example.com/docs#top"
	tab1.title = "Docs"

	tab2 := b.tabs.add(nil)
	tab2.openedPage = true
	tab2.url = "HTTPS://EXAMPLE.COM:443/docs#bottom"
	tab2.title = "Docs Mirror"

	// 在标签 2 收藏 -> 切到标签 1 同步点亮星标，且未创建历史。
	b.toggleCurrentTabBookmark()
	if !b.currentTabBookmarked() {
		t.Fatal("tab2 should be bookmarked")
	}
	b.tabs.selectTab(tab1)
	if !b.currentTabBookmarked() {
		t.Fatal("tab1 should sync bookmarked state for same canonical URL")
	}
	if h, _ := lib.HistoryEntries(); len(h) != 0 {
		t.Fatal("关闭历史时收藏不应创建历史")
	}

	// 在标签 1 再次点击星标取消收藏 -> 标签 2 同步取消。
	b.toggleCurrentTabBookmark()
	if b.currentTabBookmarked() {
		t.Fatal("tab1 should be unbookmarked")
	}
	b.tabs.selectTab(tab2)
	if b.currentTabBookmarked() {
		t.Fatal("tab2 should sync unbookmarked state")
	}

	// 敏感链接禁止收藏并说明原因。
	tab2.url = "https://example.com/cb?access_token=secret123"
	b.toggleCurrentTabBookmark()
	if b.starNotice == "" || lib.IsBookmarked(tab2.url) {
		t.Fatalf("sensitive URL should be rejected with notice: %q", b.starNotice)
	}
}

func TestMacTabBarLibraryToggleCombinationsNarrowWindowAndLockHidesPanel(t *testing.T) {
	b, lockMgr, lib := newBrowserWithLibrary(t, false, false)
	macTabs(b, "Tab 1", "Tab 2", "Tab 3", "Tab 4", "Tab 5", "Tab 6")

	// 1. 两项都关闭：隐藏星标与列表入口。
	tester := macBarTester(b, 320)
	if _, ok := tester.Find("收藏"); ok {
		t.Fatal("两项关闭时不应显示收藏按钮")
	}
	if _, ok := tester.Find("历史与收藏"); ok {
		t.Fatal("两项关闭时不应显示列表入口")
	}

	// 2. 仅开历史：显示列表入口，不显示星标；面板仅展示历史。
	_ = lib.ApplyToggleChange(true, false)
	tester = macBarTester(b, 360)
	if _, ok := tester.Find("收藏"); ok {
		t.Fatal("仅开历史时不应显示星标")
	}
	if _, ok := tester.Find("历史与收藏"); !ok {
		t.Fatal("开启历史后应显示列表入口")
	}
	b.openLibraryPanel()
	panelTester := ui.NewTester(b.libraryPanelView, 640, 480)
	if !panelTester.HasText("历史记录") || panelTester.HasText("暂无收藏") {
		t.Fatalf("仅开历史时面板应只显示历史：%v", panelTester.Texts())
	}
	b.closeLibraryPanel()

	// 3. 同时开启两项 + 窄窗口（320px）+ 多个标签：按钮和拖动区域仍全部可用。
	_ = lib.ApplyToggleChange(true, true)
	tester = macBarTester(b, 320)
	plus, okPlus := tester.Find("新建标签页")
	star, okStar := tester.Find("收藏")
	libBtn, okLib := tester.Find("历史与收藏")
	gear, okGear := tester.Find("设置")
	if !okPlus || !okStar || !okLib || !okGear {
		t.Fatalf("窄窗口缺少入口：plus=%v star=%v lib=%v gear=%v", okPlus, okStar, okLib, okGear)
	}
	if gap := star.X - (plus.X + plus.W); gap < 32 {
		t.Fatalf("窄窗口拖动区域被挤占：gap=%v", gap)
	}
	if gear.X+gear.W > 320 || libBtn.X < star.X+star.W || gear.X < libBtn.X+libBtn.W {
		t.Fatalf("右侧按钮重叠或越界：star=%+v lib=%+v gear=%+v", star, libBtn, gear)
	}

	// 4. 面板打开期间触发锁定 -> 立即隐藏；解锁后不自动展开旧列表。
	if err := lockMgr.Enable("pw-panel"); err != nil {
		t.Fatal(err)
	}
	b.openLibraryPanel()
	if !b.libraryPanel.open {
		t.Fatal("panel should be open")
	}
	lockMgr.Lock()
	b.LockSession()
	if b.libraryPanel.open {
		t.Fatal("锁定时必须立即关闭列表面板")
	}
	if _, err := lockMgr.Unlock("pw-panel"); err != nil {
		t.Fatal(err)
	}
	b.UnlockSession()
	if b.libraryPanel.open {
		t.Fatal("解锁后不应自动展开旧列表")
	}
}

func TestOpenLibraryEntryReusesBlankPreservesDraftAndCreatesTab(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	b, _, _ := newBrowserWithLibrary(t, true, true)
	loadedCh := make(chan string, 8)
	b.authHooks = &authHooks{
		dispatch: func(fn func()) { fn() },
		load: func(_ *browserTab, rawURL string) error {
			loadedCh <- rawURL
			return nil
		},
	}
	waitLoad := func(want string) {
		t.Helper()
		select {
		case got := <-loadedCh:
			if got != want {
				t.Fatalf("loaded = %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("等待加载 %q 超时", want)
		}
	}

	// 1. 当前标签空白且无草稿 -> 复用当前标签。
	t1 := b.tabs.add(nil)
	u1 := srv.URL + "/first"
	b.openLibraryEntry(u1)
	waitLoad(u1)
	if len(b.tabs.items) != 1 || b.tabs.active != t1 {
		t.Fatalf("空白无草稿应复用当前标签：tabs=%d", len(b.tabs.items))
	}

	// 2. 当前标签空白但已有地址栏草稿 -> 保留草稿并新建标签。
	t2 := b.tabs.add(nil)
	t2.input = "my-draft-query"
	u2 := srv.URL + "/second"
	b.openLibraryEntry(u2)
	waitLoad(u2)
	if len(b.tabs.items) != 3 || b.tabs.active == t2 || t2.input != "my-draft-query" {
		t.Fatalf("有草稿的空白标签应保留草稿并新建标签：tabs=%d draft=%q", len(b.tabs.items), t2.input)
	}

	// 3. 当前标签已打开网页 -> 新建标签并选中。
	b.tabs.active.openedPage = true
	b.tabs.active.loadingPage = false
	prevActive := b.tabs.active
	u3 := srv.URL + "/third"
	b.openLibraryEntry(u3)
	waitLoad(u3)
	if len(b.tabs.items) != 4 || b.tabs.active == prevActive {
		t.Fatalf("非空页面应新建并选中标签：tabs=%d", len(b.tabs.items))
	}

	// 4. 关闭列表且未打开记录 -> 原标签与草稿不变。
	draftTab := b.tabs.add(nil)
	draftTab.input = "untouched"
	b.openLibraryPanel()
	b.closeLibraryPanel()
	if b.tabs.active != draftTab || draftTab.input != "untouched" {
		t.Fatal("关闭列表不应改变当前标签或地址栏草稿")
	}

	// 5. 打开无效或加载失败的记录 -> 在新标签保留地址与错误提示供重试。
	b.openLibraryEntry("ftp://unsupported.example.com/file")
	if b.tabs.active == draftTab || b.tabs.active.errorText == "" || b.tabs.active.input != "ftp://unsupported.example.com/file" {
		t.Fatalf("打开不支持协议的记录应保留地址并报错：input=%q err=%q", b.tabs.active.input, b.tabs.active.errorText)
	}
}

func TestNavigationCrossToggleEpochFailLockNoticeAndUntitledPage(t *testing.T) {
	t.Run("跨开关代次导航不得补录或复活旧访问", func(t *testing.T) {
		b, _, lib := newBrowserWithLibrary(t, false, false)
		tab := b.tabs.add(nil)

		// 历史关闭期间提交导航 -> 中途开启历史 -> 完成加载不得补录！
		b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://before-enable.example.com/"})
		b.handleDidNavigate(tab, nil, "https://before-enable.example.com/")
		if err := lib.EnableCategories(true, false); err != nil {
			t.Fatal(err)
		}
		b.handleDidFinishLoad(tab, nil, "https://before-enable.example.com/")
		if h, _ := lib.HistoryEntries(); len(h) != 0 {
			t.Fatalf("历史关闭期间提交的页面不得在开启后补录：%+v", h)
		}

		// 历史开启期间提交 -> 中途关闭清空再重新开启 -> 完成加载不得写入新历史！
		b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://across-clear.example.com/"})
		b.handleDidNavigate(tab, nil, "https://across-clear.example.com/")
		if err := lib.ClearCategories(true, false); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(true, false); err != nil {
			t.Fatal(err)
		}
		b.handleDidFinishLoad(tab, nil, "https://across-clear.example.com/")
		if h, _ := lib.HistoryEntries(); len(h) != 0 {
			t.Fatalf("跨越关闭再开启的旧导航不得写入新历史：%+v", h)
		}
	})

	t.Run("无标题新页面不得沿用上一页标题", func(t *testing.T) {
		b, _, lib := newBrowserWithLibrary(t, true, false)
		tab := b.tabs.add(nil)

		// 页面 A 有标题。
		b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://a.example.com/"})
		b.handleDidNavigate(tab, nil, "https://a.example.com/")
		b.handleTitleUpdated(tab, nil, "Page A Secret Title")
		b.handleDidFinishLoad(tab, nil, "https://a.example.com/")

		// 页面 B 无标题（不触发 handleTitleUpdated）。
		b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://b.example.com/raw"})
		b.handleDidNavigate(tab, nil, "https://b.example.com/raw")
		b.handleDidFinishLoad(tab, nil, "https://b.example.com/raw")

		entries, err := lib.HistoryEntries()
		if err != nil || len(entries) != 2 {
			t.Fatalf("entries = %+v err=%v", entries, err)
		}
		if entries[0].Title == "Page A Secret Title" || entries[0].Title != "https://b.example.com/raw" {
			t.Fatalf("无标题新页面不应沿用上一页标题：%+v", entries[0])
		}
	})

	t.Run("锁定期间忽略 handleDidFailLoad 且 Browser.View 不绘制标签", func(t *testing.T) {
		b, _, _ := newBrowserWithLibrary(t, true, true)
		tab := b.tabs.add(nil)
		tab.title = "Confidential Tab Title"
		tab.startPageLoad("https://secret.example.com/", false)

		b.LockSession()
		b.handleDidFailLoad(tab, nil, "网络错误")
		if tab.errorText != "" {
			t.Fatalf("锁定期间 handleDidFailLoad 不应改动界面错误：%+v", tab.errorText)
		}
		tester := ui.NewTester(b.View, 640, 400)
		if tester.HasText("Confidential Tab Title") || tester.HasText("地址栏") {
			t.Fatalf("锁定时 Browser.View 不得渲染标签或地址栏：%v", tester.Texts())
		}
	})

	t.Run("记录保存失败时给出不含敏感网址和标题的可见提示", func(t *testing.T) {
		dir := t.TempDir()
		lockMgr := applock.New(applock.Options{
			DataDir:   dir,
			Secrets:   &libMemSecrets{items: map[string][]byte{}},
			KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		})
		lockMgr.CheckStartup()
		lib := library.New(library.Options{
			DataDir:        dir,
			Crypto:         lockMgr,
			HistoryEnabled: true,
			RenameFile: func(string, string) error {
				return errors.New("disk read-only")
			},
		})
		b := &Browser{media: &fakeMediaController{}}
		b.SetLibrary(lib)
		tab := b.tabs.add(nil)

		b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://private.example.com/hidden-path"})
		b.handleDidNavigate(tab, nil, "https://private.example.com/hidden-path")
		b.handleTitleUpdated(tab, nil, "Private Doc")
		b.handleDidFinishLoad(tab, nil, "https://private.example.com/hidden-path")

		if b.starNotice == "" {
			t.Fatal("历史保存失败时应给出可见提示")
		}
		if strings.Contains(b.starNotice, "hidden-path") || strings.Contains(b.starNotice, "Private Doc") {
			t.Fatalf("失败提示不得泄露网址或标题：%q", b.starNotice)
		}
	})
}

func TestAsyncBrowserLibraryWritesDoNotBlockUIThread(t *testing.T) {
	dir := t.TempDir()
	keychainStarted := make(chan struct{}, 2)
	keychainRelease := make(chan struct{})
	blockingStore := &blockingLibSecrets{
		items:   map[string][]byte{},
		started: keychainStarted,
		release: keychainRelease,
	}
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   blockingStore,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
	})
	lockMgr.CheckStartup()
	blockingStore.arm()
	lib := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
	})

	mainCh := make(chan func(), 16)
	b := &Browser{media: &fakeMediaController{}}
	b.SetLibrary(lib)
	b.SetLibraryRunner(
		func(fn func()) { go fn() },
		func(fn func()) { mainCh <- fn },
	)

	tab := b.tabs.add(nil)
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: "https://async-ui.example.com/page"})
	b.handleDidNavigate(tab, nil, "https://async-ui.example.com/page")

	// handleDidFinishLoad 必须在钥匙串阻塞期间立即返回，不得阻塞 UI 主线程！
	doneUI := make(chan struct{})
	go func() {
		b.handleDidFinishLoad(tab, nil, "https://async-ui.example.com/page")
		close(doneUI)
	}()
	select {
	case <-doneUI:
	case <-time.After(2 * time.Second):
		t.Fatal("首次记录写入阻塞了 UI 主线程")
	}

	// 确认后台 goroutine 已进入钥匙串 Get，随后放行钥匙串并执行主线程回调。
	select {
	case <-keychainStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("后台记录写入未启动")
	}
	// 标题在后台写入期间到达 -> 主线程回调后应自动补发标题更新。
	b.handleTitleUpdated(tab, nil, "Async Page Title")
	close(keychainRelease)

	// 消费主线程回调并等待历史记录落盘。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case fn := <-mainCh:
			fn()
		default:
		}
		entries, _ := lib.HistoryEntries()
		if len(entries) == 1 && entries[0].Title == "Async Page Title" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	entries, _ := lib.HistoryEntries()
	t.Fatalf("异步首次记录及延迟标题未完成：%+v", entries)
}

type blockingLibSecrets struct {
	mu      sync.Mutex
	items   map[string][]byte
	started chan struct{}
	release chan struct{}
	armed   bool
	once    bool
}

func (s *blockingLibSecrets) arm() {
	s.mu.Lock()
	s.armed = true
	s.mu.Unlock()
}

func (s *blockingLibSecrets) Get(k string) ([]byte, error) {
	s.mu.Lock()
	shouldBlock := s.armed && !s.once
	if shouldBlock {
		s.once = true
	}
	s.mu.Unlock()
	if shouldBlock {
		select {
		case s.started <- struct{}{}:
		default:
		}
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

func (s *blockingLibSecrets) Set(k string, v []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[k] = append([]byte(nil), v...)
	return nil
}

func (s *blockingLibSecrets) Delete(k string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, k)
	return nil
}

func TestQueuedLibraryActionsRejectStaleEpochsAndCrossLock(t *testing.T) {
	newQueuedBrowser := func(t *testing.T) (*Browser, *applock.Manager, *library.Manager, *[]func(), *[]func()) {
		t.Helper()
		b, lm, lib := newBrowserWithLibrary(t, true, true)
		var bgQ, mainQ []func()
		b.SetLibraryRunner(
			func(fn func()) { bgQ = append(bgQ, fn) },
			func(fn func()) { mainQ = append(mainQ, fn) },
		)
		return b, lm, lib, &bgQ, &mainQ
	}
	drain := func(bgQ, mainQ *[]func()) {
		for len(*bgQ) > 0 || len(*mainQ) > 0 {
			for len(*bgQ) > 0 {
				fn := (*bgQ)[0]
				*bgQ = (*bgQ)[1:]
				fn()
			}
			for len(*mainQ) > 0 {
				fn := (*mainQ)[0]
				*mainQ = (*mainQ)[1:]
				fn()
			}
		}
	}

	t.Run("旧收藏新增在关闭清空再开启后绝不复活且不干扰新界面", func(t *testing.T) {
		b, _, lib, bgQ, mainQ := newQueuedBrowser(t)
		tab := b.tabs.add(nil)
		tab.openedPage = true
		tab.url = "https://stale-add.example.com/"
		tab.navTitleTracking = true
		tab.navPageTitle = "Stale A"

		// 点击星标收藏 A，暂存闭包暂不执行。
		b.toggleCurrentTabBookmark()
		if len(*bgQ) != 1 {
			t.Fatalf("expected 1 queued bg task, got %d", len(*bgQ))
		}

		// 关闭并清空收藏，再重新开启（应为空），并在新界面设置一条新提示。
		if err := lib.ClearCategories(false, true); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(false, true); err != nil {
			t.Fatal(err)
		}
		b.starNotice = "keep-new-notice"

		// 执行陈旧的收藏闭包：必须被 bookmarksEpoch 拒绝，不得写回 A，也不得清空新提示。
		drain(bgQ, mainQ)
		entries, err := lib.BookmarkEntries()
		if err != nil || len(entries) != 0 {
			t.Fatalf("关闭清空再开启后旧收藏不得复活：entries=%+v err=%v", entries, err)
		}
		if b.starNotice != "keep-new-notice" {
			t.Fatalf("过期收藏回调不得覆盖新界面提示：got=%q", b.starNotice)
		}
	})

	t.Run("旧收藏删除与改名在关闭清空再开启后不伤及新数据且不干扰新界面", func(t *testing.T) {
		b, _, lib, bgQ, mainQ := newQueuedBrowser(t)
		added, err := lib.AddBookmark("https://reuse.example.com/", "Old A")
		if err != nil {
			t.Fatal(err)
		}

		// 排队旧面板取消收藏与旧改名。
		b.libraryPanel.renamingURL = added.URL
		b.libraryPanel.renameDraft = "Stale Rename"
		b.commitBookmarkRename(added.URL)
		b.removeBookmarkFromPanel(added.URL)
		if len(*bgQ) != 2 {
			t.Fatalf("expected 2 queued bg tasks, got %d", len(*bgQ))
		}

		// 关闭清空收藏 -> 重新开启 -> 新增同名网址的新收藏，并在面板保留新状态。
		if err := lib.ClearCategories(false, true); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(false, true); err != nil {
			t.Fatal(err)
		}
		if _, err := lib.AddBookmark("https://reuse.example.com/", "Fresh A"); err != nil {
			t.Fatal(err)
		}
		b.libraryPanel.renamingURL = "https://other.example.com/"
		b.libraryPanel.renameDraft = "Draft"
		b.libraryPanel.errorText = "keep-panel-err"

		drain(bgQ, mainQ)
		entries, err := lib.BookmarkEntries()
		if err != nil || len(entries) != 1 || entries[0].Title != "Fresh A" {
			t.Fatalf("旧改名/删除不得伤及重开后的新收藏：entries=%+v err=%v", entries, err)
		}
		if b.libraryPanel.renamingURL != "https://other.example.com/" || b.libraryPanel.errorText != "keep-panel-err" {
			t.Fatalf("过期面板回调不得干扰新界面状态：renaming=%q err=%q", b.libraryPanel.renamingURL, b.libraryPanel.errorText)
		}
	})

	t.Run("旧历史删除与清空在关闭清空再开启后不伤及新数据", func(t *testing.T) {
		b, _, lib, bgQ, mainQ := newQueuedBrowser(t)
		_, canon1, _, err := lib.RecordVisit("https://h1.example.com/", "Old H1")
		if err != nil {
			t.Fatal(err)
		}

		// 排队旧历史单条删除和全部清空。
		b.deleteHistoryFromPanel(canon1)
		b.clearHistoryFromPanel()
		if len(*bgQ) != 2 {
			t.Fatalf("expected 2 queued bg tasks, got %d", len(*bgQ))
		}

		// 关闭清空历史 -> 重新开启 -> 记录全新历史，并保持确认清空弹窗态。
		if err := lib.ClearCategories(true, false); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(true, false); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := lib.RecordVisit("https://h1.example.com/", "Fresh H1"); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := lib.RecordVisit("https://h2.example.com/", "Fresh H2"); err != nil {
			t.Fatal(err)
		}
		b.libraryPanel.confirmClearHistory = true
		b.libraryPanel.errorText = "keep-history-err"

		drain(bgQ, mainQ)
		entries, err := lib.HistoryEntries()
		if err != nil || len(entries) != 2 {
			t.Fatalf("旧历史删除/清空不得伤及重开后的新历史：entries=%+v err=%v", entries, err)
		}
		if !b.libraryPanel.confirmClearHistory || b.libraryPanel.errorText != "keep-history-err" {
			t.Fatalf("过期历史回调不得干扰新面板状态：confirm=%v err=%q", b.libraryPanel.confirmClearHistory, b.libraryPanel.errorText)
		}
	})

	t.Run("跨锁定再解锁后旧收藏新增与旧历史删除均被拒绝", func(t *testing.T) {
		b, lm, lib, bgQ, mainQ := newQueuedBrowser(t)
		if err := lm.Enable("Lock-Pass-1"); err != nil {
			t.Fatal(err)
		}
		_, canonH, _, err := lib.RecordVisit("https://keep-history.example.com/", "Keep H")
		if err != nil {
			t.Fatal(err)
		}
		tab := b.tabs.add(nil)
		tab.openedPage = true
		tab.url = "https://stale-lock-bm.example.com/"
		tab.navTitleTracking = true
		tab.navPageTitle = "Stale Lock BM"

		// 锁定前排队收藏新增与历史删除。
		b.toggleCurrentTabBookmark()
		b.deleteHistoryFromPanel(canonH)
		if len(*bgQ) != 2 {
			t.Fatalf("expected 2 queued bg tasks, got %d", len(*bgQ))
		}

		// 锁定 -> 解锁进入新会话。
		lm.Lock()
		b.LockSession()
		if _, err := lm.Unlock("Lock-Pass-1"); err != nil {
			t.Fatal(err)
		}
		b.UnlockSession()

		// 执行锁定前排队的旧任务：均须被拒绝。
		drain(bgQ, mainQ)
		if bm, err := lib.BookmarkEntries(); err != nil || len(bm) != 0 {
			t.Fatalf("跨锁定解锁的旧收藏任务不得写入：bm=%+v err=%v", bm, err)
		}
		if hist, err := lib.HistoryEntries(); err != nil || len(hist) != 1 || hist[0].URL != canonH {
			t.Fatalf("跨锁定解锁的旧历史删除不得伤及数据：hist=%+v err=%v", hist, err)
		}
	})

	t.Run("关闭清空另一类不影响当前已排队类别正常执行", func(t *testing.T) {
		b, _, lib, bgQ, mainQ := newQueuedBrowser(t)
		_, canonH, _, err := lib.RecordVisit("https://del-me.example.com/", "Del Me")
		if err != nil {
			t.Fatal(err)
		}
		tab := b.tabs.add(nil)
		tab.openedPage = true
		tab.url = "https://indep-bm.example.com/"
		tab.navTitleTracking = true
		tab.navPageTitle = "Indep BM"

		// 1. 排队收藏新增 -> 仅关闭清空并重开历史 -> 收藏新增应正常成功。
		b.toggleCurrentTabBookmark()
		if err := lib.ClearCategories(true, false); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(true, false); err != nil {
			t.Fatal(err)
		}
		drain(bgQ, mainQ)
		if bm, err := lib.BookmarkEntries(); err != nil || len(bm) != 1 || bm[0].Title != "Indep BM" {
			t.Fatalf("历史启停不应干扰已排队的收藏操作：bm=%+v err=%v", bm, err)
		}

		// 2. 写入新历史并排队删除 -> 仅关闭清空并重开收藏 -> 历史删除应正常成功。
		_, canonH, _, err = lib.RecordVisit("https://del-me.example.com/", "Del Me")
		if err != nil {
			t.Fatal(err)
		}
		b.deleteHistoryFromPanel(canonH)
		if err := lib.ClearCategories(false, true); err != nil {
			t.Fatal(err)
		}
		if err := lib.EnableCategories(false, true); err != nil {
			t.Fatal(err)
		}
		drain(bgQ, mainQ)
		if hist, err := lib.HistoryEntries(); err != nil || len(hist) != 0 {
			t.Fatalf("收藏启停不应干扰已排队的历史删除：hist=%+v err=%v", hist, err)
		}
	})
}

// TestLibraryContinuousUIAsyncReloadRenameTogglesAndLockClear 在同一个已挂载视图上验证：
// 1. 隔离目录中已有密文旧记录在后台加载完成后更新界面；
// 2. 收藏改名原地更新列表标题；
// 3. 历史与收藏开关独立控制星标与列表入口；
// 4. 锁定后明文立即从界面和信号消失，迟到回调无法恢复列表。
func TestLibraryContinuousUIAsyncReloadRenameTogglesAndLockClear(t *testing.T) {
	dir := t.TempDir()
	secrets := &libMemSecrets{items: map[string][]byte{}}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	nextTime := func() time.Time { now = now.Add(time.Second); return now }

	// 预先写入加密历史和收藏旧记录。
	seedLock := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   secrets,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		Now:       nextTime,
	})
	seedLock.CheckStartup()
	seedLib := library.New(library.Options{
		DataDir:          dir,
		Crypto:           seedLock,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
		Now:              nextTime,
	})
	seedLock.AddObserver(seedLib.Observer())
	if _, _, _, err := seedLib.RecordVisit("https://old-history.example.com/a", "Old Secret History"); err != nil {
		t.Fatal(err)
	}
	if _, err := seedLib.AddBookmark("https://old-bookmark.example.com/b", "Old Secret Bookmark"); err != nil {
		t.Fatal(err)
	}

	// 启动新实例，尚未后台 Reload。
	lockMgr := applock.New(applock.Options{
		DataDir:   dir,
		Secrets:   secrets,
		KDFParams: applock.KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1},
		Now:       nextTime,
	})
	lockMgr.CheckStartup()
	lib := library.New(library.Options{
		DataDir:          dir,
		Crypto:           lockMgr,
		HistoryEnabled:   true,
		BookmarksEnabled: true,
		Now:              nextTime,
	})
	lockMgr.AddObserver(lib.Observer())

	var bgQueue, mainQueue []func()
	b := &Browser{media: &fakeMediaController{}}
	b.SetLibraryRunner(
		func(fn func()) { bgQueue = append(bgQueue, fn) },
		func(fn func()) { mainQueue = append(mainQueue, fn) },
	)
	b.SetLibrary(lib)
	tab := b.tabs.add(nil)
	tab.openedPage = true
	tab.url = "https://old-bookmark.example.com/b"
	tab.setTitle("Bookmark Page")

	drain := func() {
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
	}

	// 使用跨平台无头测试视图显式挂载 Mac 标签栏、提示条与列表面板，确保 Linux/Windows 也能完整执行。
	tester := ui.NewTester(func() {
		b.ensureSignals()
		ui.Show(b.lockedSignal(), func() {
			ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background))
		}, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(s.Palette.Background),
				s.Align(s.Stretch),
			).Children(func() {
				b.macTabBar()
				b.starNoticeBar()
			})
			b.libraryPanelView()
		})
	}, 720, 540)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})

	// 1. 后台加载旧记录后经 notifyChange -> dispatchLibMain 刷新，同一已挂载面板自动展示旧收藏和旧历史。
	b.openLibraryPanel()
	tester.Frame()
	if !tester.HasText("暂无收藏") {
		t.Fatalf("加载完成前应为空态：%v", tester.Texts())
	}
	sess, he, be := lib.Snapshot()
	updated, err := lib.ReloadForSnapshot(sess, he, be)
	if err != nil || !updated {
		t.Fatalf("ReloadForSnapshot failed: updated=%v err=%v", updated, err)
	}
	drain()
	tester.Frame()
	if !tester.HasText("Old Secret Bookmark") {
		t.Fatalf("后台加载后旧收藏应在同一视图可读：%v", tester.Texts())
	}

	// 2. 收藏改名：同一列表行原地显示新名称。
	if err := tester.Click("改名 Old Secret Bookmark"); err != nil {
		t.Fatal(err)
	}
	b.libraryPanel.renameDraft = "Renamed Bookmark"
	b.libraryPanel.syncSignals()
	tester.Frame()
	if err := tester.Click("保存名称"); err != nil {
		t.Fatal(err)
	}
	drain()
	tester.Frame()
	if !tester.HasText("Renamed Bookmark") || tester.HasText("Old Secret Bookmark") {
		t.Fatalf("改名后同一列表行应原地更新名称：%v", tester.Texts())
	}

	// 切到历史标签页确认旧历史可读。
	if err := tester.Click("历史记录"); err != nil {
		t.Fatal(err)
	}
	if !tester.HasText("Old Secret History") {
		t.Fatalf("旧历史记录应在同一视图可读：%v", tester.Texts())
	}

	// 3. 锁定后明文立刻消失，且入队但迟到的回调无法恢复列表或明文。
	if err := lockMgr.Enable("pw-lib-ui"); err != nil {
		t.Fatal(err)
	}
	staleMain := func() { b.RefreshLibrary() }
	lockMgr.Lock()
	b.LockSession()
	tester.Frame()
	for _, txt := range tester.Texts() {
		if strings.Contains(txt, "Old Secret History") || strings.Contains(txt, "Renamed Bookmark") || strings.Contains(txt, "old-history.example.com") {
			t.Fatalf("锁定后界面仍残留明文记录：%q", txt)
		}
	}
	if len(b.historyEntriesSignal().Peek()) != 0 || len(b.bookmarkEntriesSignal().Peek()) != 0 {
		t.Fatal("锁定后内存列表信号必须清空")
	}
	// 迟到主线程回调不得恢复任何明文。
	staleMain()
	tester.Frame()
	if len(b.historyEntriesSignal().Peek()) != 0 || len(b.bookmarkEntriesSignal().Peek()) != 0 || b.libraryPanel.open {
		t.Fatal("迟到回调不得在锁定期间恢复列表或明文")
	}

	// 解锁后面板不自动展开，但重新切换两类独立开关时星标与列表入口分别受控。
	if _, err := lockMgr.Unlock("pw-lib-ui"); err != nil {
		t.Fatal(err)
	}
	b.UnlockSession()
	tester.Frame()
	if b.libraryPanel.open {
		t.Fatal("解锁后不应自动展开旧面板")
	}
	if err := lib.ApplyToggleChange(true, false); err != nil {
		t.Fatal(err)
	}
	drain()
	tester.Frame()
	if _, ok := tester.Find("收藏"); ok {
		t.Fatal("关闭收藏后同一视图应隐藏星标")
	}
	if _, ok := tester.Find("历史与收藏"); !ok {
		t.Fatal("仅保留历史时同一视图应仍显示列表入口")
	}

	assertBrowserSignalGraphClean(t, tester)
}

// TestBookmarkStarTracksBookmarkableStateOnSameURLReloadAndAuth 验证在历史关闭、仅开收藏时，
// 同一视图内的星标严格跟随实际可收藏状态：同 URL 重载前后、认证未就绪与认证结束时
// 显示状态和点击行为始终一致，且不依赖强制刷新全部列表。
func TestBookmarkStarTracksBookmarkableStateOnSameURLReloadAndAuth(t *testing.T) {
	b, _, lib := newBrowserWithLibrary(t, false, true)
	b.authHooks = &authHooks{
		resolve:  func(context.Context, *auth.Need) *mygo.AuthResponse { return nil },
		dispatch: func(fn func()) { fn() },
	}
	pageURL := "https://fav.example.com/page"
	if _, err := lib.AddBookmark(pageURL, "Fav Page"); err != nil {
		t.Fatal(err)
	}

	tab := b.tabs.add(nil)
	tab.openedPage = true
	tab.url = pageURL
	tab.title = "Fav Page"

	tester := ui.NewTester(func() {
		b.ensureSignals()
		ui.Column().Style(
			s.Width(s.Fill),
			s.Height(s.Fill),
			s.Background(s.Palette.Background),
			s.Align(s.Stretch),
		).Children(func() {
			b.macTabBar()
			b.starNoticeBar()
		})
	}, 640, 120)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})

	starHasAccent := func() bool {
		t.Helper()
		rect, ok := tester.Find("收藏")
		if !ok {
			t.Fatal("未找到收藏星标按钮")
		}
		accent := rgba(ui.LightTheme().Accent)
		img := tester.Image()
		for y := int(rect.Y); y < int(rect.Y+rect.H); y++ {
			for x := int(rect.X); x < int(rect.X+rect.W); x++ {
				if img.RGBAAt(x, y) == accent {
					return true
				}
			}
		}
		return false
	}

	// 1. 初始已收藏网页：星标点亮（Accent 色）。
	if !starHasAccent() {
		t.Fatal("已收藏页面初始应显示实心点亮星标")
	}

	// 2. 同 URL 开始导航（authLoading = true）：星标立刻变为未点亮空星，点击不删除原收藏并提示原因。
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: pageURL})
	tester.Frame()
	if starHasAccent() {
		t.Fatal("认证加载中星标不应继续显示已收藏点亮态")
	}
	if err := tester.Click("收藏"); err != nil {
		t.Fatal(err)
	}
	if !lib.IsBookmarked(pageURL) || !tester.HasText("网页正在身份验证中，暂不可收藏") {
		t.Fatalf("导航认证中点击星标应提示原因且保留原收藏：bookmarked=%v texts=%v", lib.IsBookmarked(pageURL), tester.Texts())
	}
	if err := tester.Click("知道了"); err != nil {
		t.Fatal(err)
	}

	// 3. 收到未 ready 的认证质询（authPrompt != nil, ready == false），随后 authLoading 结束但认证仍在进行：
	// 星标应继续保持空星，点击仍提示认证中且不删除原收藏。
	b.authHooks.dispatch = func(func()) {} // 阻断 showAuth，保持 authPrompt.ready == false
	_ = b.handleAuthChallenge(tab, nil, mygo.AuthRequest{Host: "fav.example.com", Port: 443, Scheme: "basic", Realm: "members"})
	if tab.authPrompt == nil || tab.authPrompt.ready {
		t.Fatalf("预期创建未就绪的 authPrompt：prompt=%+v", tab.authPrompt)
	}
	b.handleDidNavigate(tab, nil, pageURL)
	b.handleDidFinishLoad(tab, nil, pageURL)
	tester.Frame()
	if starHasAccent() {
		t.Fatal("存在未就绪 authPrompt 时星标不应点亮")
	}
	if err := tester.Click("收藏"); err != nil {
		t.Fatal(err)
	}
	if !lib.IsBookmarked(pageURL) || !tester.HasText("网页正在身份验证中，暂不可收藏") {
		t.Fatalf("未就绪认证中点击星标不应删除收藏：bookmarked=%v texts=%v", lib.IsBookmarked(pageURL), tester.Texts())
	}
	if err := tester.Click("知道了"); err != nil {
		t.Fatal(err)
	}

	// 4. 认证取消后 URL 未变且历史关闭（无任何 library 刷新通知）：星标应立即恢复点亮！
	beforeVersion := b.libraryVersionSignal().Peek()
	b.cancelTabAuth(tab)
	tester.Frame()
	if b.libraryVersionSignal().Peek() != beforeVersion {
		t.Fatal("取消认证不应强制刷新全部列表")
	}
	if !starHasAccent() {
		t.Fatal("认证结束后同 URL 应立即恢复实心点亮星标")
	}

	// 5. 同 URL 普通重载（无认证质询、历史关闭、URL 未变）：导航中空星，完成后立即恢复点亮。
	b.handleWillNavigate(tab, nil, &mygo.NavigateEvent{URL: pageURL})
	tester.Frame()
	if starHasAccent() {
		t.Fatal("同 URL 重载开始时星标应变为未点亮")
	}
	b.handleDidNavigate(tab, nil, pageURL)
	b.handleDidFinishLoad(tab, nil, pageURL)
	tester.Frame()
	if b.libraryVersionSignal().Peek() != beforeVersion {
		t.Fatal("历史关闭且同 URL 重载不应触发全部列表刷新")
	}
	if !starHasAccent() {
		t.Fatal("同 URL 重载完成后星标应恢复实心点亮")
	}

	// 6. 此时点击星标应与点亮态一致，执行取消收藏并熄灭星标；再点一次重新收藏并点亮。
	if err := tester.Click("收藏"); err != nil {
		t.Fatal(err)
	}
	if lib.IsBookmarked(pageURL) || starHasAccent() {
		t.Fatalf("点亮态点击星标应取消收藏并熄灭：bookmarked=%v accent=%v", lib.IsBookmarked(pageURL), starHasAccent())
	}
	if err := tester.Click("收藏"); err != nil {
		t.Fatal(err)
	}
	if !lib.IsBookmarked(pageURL) || !starHasAccent() {
		t.Fatalf("熄灭态点击星标应重新收藏并点亮：bookmarked=%v accent=%v", lib.IsBookmarked(pageURL), starHasAccent())
	}

	assertBrowserSignalGraphClean(t, tester)
}
