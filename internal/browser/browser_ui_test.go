package browser

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ghostfish/internal/auth"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestNewTabAddressBarFocusAndBlur(t *testing.T) {
	a := &Browser{focusAddress: true}
	tab := a.tabs.add(nil)
	tab.url = "https://example.com/start"
	tab.input = tab.url
	tester := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			a.addressBar(tab)
			ui.Button("其他控件")
		})
	}, 640, 120)
	if !tester.Focused("地址栏") {
		t.Fatal("new blank tab should focus the address field")
	}
	tester.Type("draft")
	if !tab.editing {
		t.Fatal("typing should mark the input as being edited")
	}
	if err := tester.Click("其他控件"); err != nil {
		t.Fatal(err)
	}
	if !tab.editing || tab.input != "https://example.com/startdraft" {
		t.Fatalf("blur should preserve a new tab's draft: %+v", tab)
	}
}

func TestBrowserHeaderReservesWindowControls(t *testing.T) {
	a := &Browser{}
	for _, title := range []string{"Tab 1", "Tab 2", "Tab 3"} {
		tab := a.tabs.add(nil)
		tab.title = title
	}
	tester := ui.NewTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			a.tabBar()
			a.addressBar(a.tabs.active)
		})
	}, 360, 120)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
	first, ok := tester.Find("Tab 1")
	if !ok || first.X < 78 {
		t.Fatalf("first tab overlaps window controls: %+v, found %v", first, ok)
	}
	plus, ok := tester.Find("新建标签页")
	if !ok || plus.W <= 0 || plus.X+plus.W > 360 {
		t.Fatalf("new tab button should remain visible: %+v, found %v", plus, ok)
	}
	address, ok := tester.Find("地址栏")
	if !ok || address.Y < 36 {
		t.Fatalf("address bar should be below tabs: %+v, found %v", address, ok)
	}
}

func TestNewTabButtonFollowsTabs(t *testing.T) {
	var a Browser
	tab := a.tabs.add(nil)
	tab.title = "标签页"
	tester := ui.NewTester(func() { a.tabBar() }, 960, 40)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
	closeButton, ok := tester.Find("关闭标签页")
	if !ok {
		t.Fatal("close button should be visible")
	}
	plus, ok := tester.Find("新建标签页")
	if !ok || plus.X < closeButton.X+closeButton.W || plus.X-(closeButton.X+closeButton.W) > 8 {
		t.Fatalf("new tab button should immediately follow the last tab: close=%+v plus=%+v", closeButton, plus)
	}
	if plus.X+plus.W > 960-32 {
		t.Fatalf("remaining title bar should be available for dragging: %+v", plus)
	}
}

func TestTabBarKeepsNewTabButtonWhenTabsOverflow(t *testing.T) {
	var a Browser
	for i := 0; i < 12; i++ {
		tab := a.tabs.add(nil)
		tab.title = fmt.Sprintf("Tab %02d", i)
	}
	tester := ui.NewTester(func() { a.tabBar() }, 360, 40)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
	plus, ok := tester.Find("新建标签页")
	if !ok || plus.W <= 0 || plus.X < 78 || plus.X+plus.W > 360-32 {
		t.Fatalf("new tab button and drag area should remain visible: %+v, found %v", plus, ok)
	}
	tester.Scroll(ui.Point{X: 120, Y: 18}, 1500, 0)
	last, ok := tester.Find("Tab 11")
	if !ok || last.X < 78 || last.X+last.W > plus.X {
		t.Fatalf("last tab should be reachable by scrolling: last=%+v, found=%v, plus=%+v", last, ok, plus)
	}
}

func TestNewActiveTabIsRevealedWhenTabsOverflow(t *testing.T) {
	var a Browser
	for i := 0; i < 12; i++ {
		tab := a.tabs.add(nil)
		tab.title = fmt.Sprintf("Tab %02d", i)
	}
	tester := ui.NewTester(func() { a.tabBar() }, 360, 40)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
	a.requestRevealActiveTab()
	tester.Frame()
	plus, _ := tester.Find("新建标签页")
	last, ok := tester.Find("Tab 11")
	if !ok || last.X < 78 || last.X+last.W > plus.X {
		t.Fatalf("new active tab should be visible: last=%+v, found=%v, plus=%+v", last, ok, plus)
	}
}

func TestOnlySelectedTabShowsCloseButton(t *testing.T) {
	var a Browser
	first := a.tabs.add(nil)
	first.title = "Tab 1"
	second := a.tabs.add(nil)
	second.title = "Tab 2"
	third := a.tabs.add(nil)
	third.title = "Tab 3"
	a.tabs.selectTab(second)
	tester := ui.NewTester(func() { a.tabBar() }, 800, 40)
	tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
	assertCloseInside := func(tabTitle, nextTitle string) {
		t.Helper()
		tab, okTab := tester.Find(tabTitle)
		next, okNext := tester.Find(nextTitle)
		closeButton, okClose := tester.Find("关闭标签页")
		if !okTab || !okNext || !okClose || closeButton.X < tab.X+tab.W || closeButton.X+closeButton.W > next.X {
			t.Fatalf("close button should be within selected %s: tab=%+v close=%+v next=%+v", tabTitle, tab, closeButton, next)
		}
		count := 0
		for _, text := range tester.Texts() {
			if text == "×" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("want one close button for selected tab, got %d", count)
		}
	}
	assertCloseInside("Tab 2", "Tab 3")
	a.tabs.selectTab(first)
	tester.Frame()
	assertCloseInside("Tab 1", "Tab 2")
}

func TestSelectedTabConnectsToContentAtBaseline(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprintf("dark=%v", dark), func(t *testing.T) {
			var a Browser
			for _, title := range []string{"Tab 1", "Tab 2", "Tab 3"} {
				tab := a.tabs.add(nil)
				tab.title = title
			}
			a.tabs.selectTab(a.tabs.items[1])
			tester := ui.NewTester(func() {
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background)).Children(func() { a.tabBar() })
			}, 800, 60)
			tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
			tester.SetDark(dark)
			inactive, _ := tester.Find("Tab 1")
			active, _ := tester.Find("Tab 2")
			img := tester.Image()
			xInactive := int(inactive.X + inactive.W/2)
			xActive := int(active.X + active.W/2)
			if img.RGBAAt(xInactive, 35) == img.RGBAAt(xInactive, 37) {
				t.Fatal("inactive tabs should have a bottom baseline")
			}
			if img.RGBAAt(xActive, 35) != img.RGBAAt(xActive, 37) {
				t.Fatal("selected tab should connect to the content below the baseline")
			}
		})
	}
}

func TestAddressBarAppearsOnlyForNewTabs(t *testing.T) {
	var a Browser
	newTab := a.tabs.add(nil)
	tester := ui.NewTester(a.View, 800, 600)
	if _, ok := tester.Find("地址栏"); !ok {
		t.Fatal("new tab should show an address bar")
	}
	newTab.startPageLoad("https://example.com", false)
	newTab.finishPageLoad("https://example.com")
	tester.Frame()
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("opened tab should hide its address bar")
	}
	a.tabs.add(nil)
	tester.Frame()
	if _, ok := tester.Find("地址栏"); !ok {
		t.Fatal("another new tab should show its address bar")
	}
	a.tabs.selectTab(newTab)
	tester.Frame()
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("switching back to an opened tab should keep the bar hidden")
	}
}

func TestSelectedTabTitleHasVisibleContrast(t *testing.T) {
	for _, dark := range []bool{false, true} {
		t.Run(fmt.Sprintf("dark=%v", dark), func(t *testing.T) {
			var a Browser
			for _, title := range []string{"Tab 1", "Selected", "Tab 3"} {
				tab := a.tabs.add(nil)
				tab.title = title
			}
			a.tabs.selectTab(a.tabs.items[1])
			tester := ui.NewTester(func() {
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background)).Children(func() { a.tabBar() })
			}, 800, 60)
			tester.SetTitleBar(ui.TitleBar{Height: 36, Left: 78})
			tester.SetDark(dark)
			title, ok := tester.Find("Selected")
			if !ok {
				t.Fatal("selected title is missing")
			}
			img := tester.Image()
			background := img.RGBAAt(int(title.X+title.W/2), 37)
			var contrast int
			for y := int(title.Y) + 3; y < int(title.Y+title.H)-3; y++ {
				for x := int(title.X) + 3; x < int(title.X+title.W)-3; x++ {
					if img.RGBAAt(x, y) != background {
						contrast++
					}
				}
			}
			if contrast == 0 {
				t.Fatal("selected title is invisible against its background")
			}
		})
	}
}

func TestAuthFormAppearsInsideSelectedTab(t *testing.T) {
	var a Browser
	first := a.tabs.add(nil)
	first.title = "First"
	second := a.tabs.add(nil)
	second.title = "Second"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &authPrompt{tab: first, ctx: ctx, cancel: cancel, ready: true, username: "first", password: "secret", errorText: "请重试"}
	first.authPrompt = p
	a.tabs.selectTab(first)
	tester := ui.NewTester(a.View, 320, 400)
	for _, label := range []string{"First", "Second", "用户名", "密码", "取消", "登录"} {
		if _, ok := tester.Find(label); !ok {
			t.Errorf("认证标签页缺少 %q", label)
		}
	}
	a.tabs.selectTab(second)
	tester.Frame()
	if _, ok := tester.Find("用户名"); ok {
		t.Fatal("其他标签页不应显示认证表单")
	}
	a.tabs.selectTab(first)
	tester.Frame()
	if _, ok := tester.Find("用户名"); !ok || p.username != "first" || p.password != "secret" || p.errorText != "请重试" {
		t.Fatal("切回标签页应保留认证表单及输入")
	}
}

func TestAuthFormInputAndScrollingAreIsolated(t *testing.T) {
	var a Browser
	first := a.tabs.add(nil)
	second := a.tabs.add(nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first.authPrompt = &authPrompt{tab: first, ctx: ctx, cancel: cancel, ready: true}
	second.authPrompt = &authPrompt{tab: second, ctx: ctx, cancel: cancel, ready: true}
	a.tabs.selectTab(first)
	tester := ui.NewTester(a.View, 320, 200)
	if err := tester.Click("用户名"); err != nil {
		t.Fatal(err)
	}
	tester.Type("first")
	a.showAuth(second.authPrompt)
	tester.Frame()
	if !tester.Focused("用户名") || a.tabs.active != first {
		t.Fatal("后台认证不应切换标签或抢占焦点")
	}
	a.tabs.selectTab(second)
	tester.Frame()
	if err := tester.Click("用户名"); err != nil {
		t.Fatal(err)
	}
	tester.Type("second")
	a.tabs.selectTab(first)
	tester.Frame()
	if first.authPrompt.username != "first" || second.authPrompt.username != "second" {
		t.Fatalf("输入不应跨标签共享：%q %q", first.authPrompt.username, second.authPrompt.username)
	}
	tester.Scroll(ui.Point{X: 160, Y: 160}, 0, 1000)
	if err := tester.Click("取消"); err != nil {
		t.Fatalf("窄窗口滚动后应可取消：%v", err)
	}
	if first.authPrompt != nil {
		t.Fatal("取消未清除认证")
	}
}

func assertBrowserSignalGraphClean(t *testing.T, tester *ui.Tester) {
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

func TestBrowserContinuousTabLifecycleFocusAndViewOwnership(t *testing.T) {
	a := &Browser{
		focusAddress: true,
		media:        &fakeMediaController{},
	}

	// 1. 同一视图从未就绪（nil）过渡到就绪并显示空白标签地址栏。
	readySig := ui.NewSignal[*Browser](nil)
	tester := ui.NewTester(func() {
		ui.Dynamic(func() {
			if b := readySig.Get(); b != nil {
				b.View()
			}
		})
	}, 800, 500)
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("未就绪时不应显示地址栏")
	}

	tab1 := a.tabs.add(nil)
	readySig.Set(a)
	tester.Frame()
	if !tester.Focused("地址栏") || !tester.HasText("新标签页") {
		t.Fatalf("就绪后应显示空白标签地址栏并聚焦：focused=%v texts=%v", tester.Focused("地址栏"), tester.Texts())
	}

	// 2. 输入草稿期间收到标题更新：标题更新但不能抢走输入焦点或清空草稿。
	tester.Type("example.com/start")
	a.handleTitleUpdated(tab1, nil, "加载中标题")
	tester.Frame()
	if !tester.HasText("加载中标题") || !tester.Focused("地址栏") || tab1.input != "example.com/start" {
		t.Fatalf("标题更新不得抢走焦点或丢草稿：focused=%v input=%q texts=%v", tester.Focused("地址栏"), tab1.input, tester.Texts())
	}

	// 3. 首次加载失败 -> 恢复网址与错误提示并重新聚焦；修改后重试成功 -> 地址栏隐藏。
	tab1.startPageLoad("https://example.com/fail", false)
	a.handleDidFailLoad(tab1, nil, "载入网址失败：timeout")
	tester.Frame()
	if !tester.HasText("载入网址失败：timeout") || !tester.Focused("地址栏") || tab1.input != "https://example.com/fail" {
		t.Fatalf("首次加载失败应恢复输入与错误并聚焦：focused=%v input=%q texts=%v", tester.Focused("地址栏"), tab1.input, tester.Texts())
	}
	tab1.startPageLoad("https://example.com/ok", false)
	a.handleDidNavigate(tab1, nil, "https://example.com/ok")
	a.handleDidFinishLoad(tab1, nil, "https://example.com/ok")
	a.handleTitleUpdated(tab1, nil, "Page One")
	tester.Frame()
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("加载成功后地址栏应隐藏")
	}
	if !tester.HasText("Page One") || tester.HasText("载入网址失败：timeout") {
		t.Fatalf("加载成功后应显示新标题并清除错误：%v", tester.Texts())
	}

	// 4. 新建标签2并连续切换、输入隔离、关闭标签。
	tab2 := a.tabs.add(nil)
	a.requestFocusAddress()
	tester.Frame()
	if !tester.Focused("地址栏") {
		t.Fatal("新空白标签应聚焦地址栏")
	}
	tester.Type("tab2-draft")
	a.selectTab(tab1)
	tester.Frame()
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("切回已打开网页的标签1不应显示地址栏")
	}
	a.selectTab(tab2)
	tester.Frame()
	if _, ok := tester.Find("地址栏"); !ok || tab2.input != "tab2-draft" {
		t.Fatalf("切回标签2应保留地址栏和输入草稿：input=%q", tab2.input)
	}

	// 5. 过期网页实例回调过滤：非当前 tab.view 的迟到标题/失败回调全部无效。
	staleView := &mygo.WebView{}
	a.handleTitleUpdated(tab1, staleView, "旧视图脏标题")
	a.handleDidFailLoad(tab1, staleView, "旧视图脏错误")
	tester.Frame()
	if tester.HasText("旧视图脏标题") || tester.HasText("旧视图脏错误") {
		t.Fatalf("非当前视图回调应被忽略：%v", tester.Texts())
	}

	// 6. 关闭当前标签2，自动切回标签1并移除标签2。
	a.closeTab(tab2)
	tester.Frame()
	if a.tabs.active != tab1 || len(a.tabs.items) != 1 {
		t.Fatalf("关闭标签2后应切回标签1：active=%v count=%d", a.tabs.active, len(a.tabs.items))
	}
	if _, ok := tester.Find("地址栏"); ok {
		t.Fatal("切回已打开网页的标签1后地址栏应保持隐藏")
	}
	assertBrowserSignalGraphClean(t, tester)

	// 7. 替换网页实例信号与归属验证：setView 同步更新 viewSignal，旧实例回调全部忽略、新实例回调生效。
	t.Run("replace view signal ownership", func(t *testing.T) {
		b := &Browser{media: &fakeMediaController{}}
		v1 := &mygo.WebView{}
		v2 := &mygo.WebView{}
		tab := b.tabs.add(v1)
		var observed []*mygo.WebView
		watchTester := ui.NewTester(func() {
			ui.Watch(tab.viewSignal().Get, func(v, _ *mygo.WebView) {
				observed = append(observed, v)
			})
		}, 100, 100)
		tab.setView(v2)
		watchTester.Frame()
		if len(observed) != 2 || observed[0] != v1 || observed[1] != v2 {
			t.Fatalf("替换网页实例后 viewSignal 应通知新实例：observed=%v", observed)
		}
		b.handleTitleUpdated(tab, v1, "旧实例标题")
		if tab.title == "旧实例标题" {
			t.Fatal("旧网页实例的标题回调不应生效")
		}
		b.handleTitleUpdated(tab, v2, "新实例标题")
		if tab.title != "新实例标题" || tab.titleSignal().Peek() != "新实例标题" {
			t.Fatalf("新网页实例的标题回调应生效：title=%q sig=%q", tab.title, tab.titleSignal().Peek())
		}
		assertBrowserSignalGraphClean(t, watchTester)
	})
}

func TestAuthContinuousMultiTabBusyCancelLockAndStaleAsync(t *testing.T) {
	mainQueueCh := make(chan func(), 4)
	var loadCalls atomic.Int32
	a := &Browser{
		media: &fakeMediaController{},
		authHooks: &authHooks{
			dispatch: func(fn func()) { mainQueueCh <- fn },
			verify: func(ctx context.Context, _ string, _ *mygo.AuthResponse) (bool, int, error) {
				return true, 200, nil
			},
			load: func(_ *browserTab, _ string) error {
				loadCalls.Add(1)
				return nil
			},
		},
	}
	tab1 := a.tabs.add(nil)
	tab1.setTitle("AuthTab1")
	tab2 := a.tabs.add(nil)
	tab2.setTitle("AuthTab2")

	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	p1 := &authPrompt{tab: tab1, generation: tab1.generation, url: "https://a.example.test/", need: auth.Need{Host: "a.example.test", Realm: "RealmA"}, ctx: ctx1, cancel: cancel1, ready: true}
	tab1.authPrompt = p1

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	p2 := &authPrompt{tab: tab2, generation: tab2.generation, url: "https://b.example.test/", need: auth.Need{Host: "b.example.test", Realm: "RealmB"}, ctx: ctx2, cancel: cancel2, ready: true}
	tab2.authPrompt = p2

	a.tabs.selectTab(tab1)
	tester := ui.NewTester(a.View, 420, 360)

	// 在标签1输入用户名和密码，检查密码遮罩，点击登录进入 busy。
	if err := tester.Click("用户名"); err != nil {
		t.Fatal(err)
	}
	tester.Type("alice")
	if err := tester.Click("密码"); err != nil {
		t.Fatal(err)
	}
	tester.Type("secret-a")
	pwInfo, ok := tester.AccessNamed("密码")
	if !ok || !pwInfo.Password || strings.Contains(pwInfo.Value, "secret-a") {
		t.Fatalf("密码遮罩失效：%+v", pwInfo)
	}
	if err := tester.Click("登录"); err != nil {
		t.Fatal(err)
	}
	if !p1.busy || !tester.HasText("正在验证…") {
		t.Fatalf("提交后应显示忙碌状态：busy=%v texts=%v", p1.busy, tester.Texts())
	}

	// 确认后台校验已完成并投递了待执行的主线程回调（确保后续锁定后真正执行到迟到回调）。
	var staleCallback func()
	select {
	case staleCallback = <-mainQueueCh:
	case <-time.After(5 * time.Second):
		t.Fatal("等待认证验证投递主线程回调超时")
	}

	// 切到标签2：独立的认证表单，不受标签1 busy 状态影响。
	a.selectTab(tab2)
	tester.Frame()
	if !tester.HasText("主机：b.example.test") || tester.HasText("正在验证…") {
		t.Fatalf("标签2应显示独立且可编辑的认证表单：%v", tester.Texts())
	}
	if err := tester.Click("用户名"); err != nil {
		t.Fatal(err)
	}
	tester.Type("bob")
	if p1.username != "alice" || p2.username != "bob" {
		t.Fatalf("标签认证凭据串扰：p1=%q p2=%q", p1.username, p2.username)
	}

	// 触发锁定：立即隐藏表单、清空凭据，随后放行已收到的迟到主线程回调。
	a.LockSession()
	tester.Frame()
	if tester.HasText("网站需要身份验证") || p1.password != "" || p2.username != "" {
		t.Fatalf("锁定后应卸载认证表单并清空凭据：p1pw=%q p2user=%q texts=%v", p1.password, p2.username, tester.Texts())
	}
	staleCallback()
	tester.Frame()
	if loadCalls.Load() != 0 || tester.HasText("网站需要身份验证") || tab1.authPrompt != nil || tab2.authPrompt != nil {
		t.Fatalf("锁定后迟到回调不得触发加载或恢复表单：loads=%d texts=%v", loadCalls.Load(), tester.Texts())
	}

	// 解锁后也不得恢复旧认证表单或触发旧加载。
	a.UnlockSession()
	tester.Frame()
	if loadCalls.Load() != 0 || tester.HasText("网站需要身份验证") || tab1.authPrompt != nil || tab2.authPrompt != nil {
		t.Fatalf("解锁后不得恢复旧认证表单：loads=%d texts=%v", loadCalls.Load(), tester.Texts())
	}
	assertBrowserSignalGraphClean(t, tester)
}
