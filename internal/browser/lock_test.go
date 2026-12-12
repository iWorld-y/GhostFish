package browser

import (
	"context"
	"sync/atomic"
	"testing"

	"ghostfish/internal/auth"

	"github.com/egoist/mygo"
)

type fakeMediaController struct {
	pauseCalls  int
	resumeCalls int
}

func (f *fakeMediaController) PauseAll(*mygo.Window)  { f.pauseCalls++ }
func (f *fakeMediaController) ResumeAll(*mygo.Window) { f.resumeCalls++ }

func TestBrowserLockCancelsPendingAuthNavigationAndMedia(t *testing.T) {
	media := &fakeMediaController{}
	var loaded atomic.Int32
	var shownPrompts atomic.Int32
	var savedCreds atomic.Int32

	releaseVerify := make(chan struct{})
	inVerify := make(chan struct{})

	b := &Browser{
		media: media,
		authHooks: &authHooks{
			dispatch: func(fn func()) { fn() },
			load: func(_ *browserTab, _ string) error {
				loaded.Add(1)
				return nil
			},
			show: func(*authPrompt) {
				shownPrompts.Add(1)
			},
			verify: func(ctx context.Context, _ string, _ *mygo.AuthResponse) (bool, int, error) {
				select {
				case inVerify <- struct{}{}:
				default:
				}
				<-releaseVerify
				return true, 200, nil
			},
			save: func(auth.Need, *mygo.AuthResponse) error {
				savedCreds.Add(1)
				return nil
			},
		},
	}

	tab := b.tabs.add(nil)
	tab.authURL = "https://protected.example.com/secret"
	tab.authSourceURL = tab.authURL
	tab.authLoading = true
	tab.authMainFrame = true

	// 模拟已打开的网站认证表单，含用户输入的密码和后台验证。
	ctx, cancel := context.WithCancel(context.Background())
	prompt := &authPrompt{
		tab:        tab,
		view:       nil,
		generation: tab.generation,
		url:        tab.authURL,
		need:       auth.Need{Scheme: "https", Host: "protected.example.com", Port: 443, Realm: "Members"},
		ctx:        ctx,
		cancel:     cancel,
		username:   "alice",
		password:   "top-secret",
		ready:      true,
	}
	tab.authPrompt = prompt
	b.submitAuth(prompt)
	<-inVerify

	// 触发锁定：应立即暂停媒体、取消认证并清空密码输入。
	b.LockSession()
	if media.pauseCalls != 1 {
		t.Fatalf("pauseCalls = %d, want 1", media.pauseCalls)
	}
	if tab.authPrompt != nil {
		t.Fatal("锁定时应清除认证弹窗")
	}
	if prompt.username != "" || prompt.password != "" {
		t.Fatal("锁定时应清空认证表单中的敏感输入")
	}
	if prompt.ctx.Err() == nil {
		t.Fatal("锁定时应取消后台认证上下文")
	}

	// 释放过期验证回调，验证锁定后和解锁后都不会触发加载、弹窗或凭据保存。
	close(releaseVerify)
	b.UnlockSession()
	if media.resumeCalls != 1 {
		t.Fatalf("resumeCalls = %d, want 1", media.resumeCalls)
	}
	if loaded.Load() != 0 || shownPrompts.Load() != 0 || savedCreds.Load() != 0 {
		t.Fatalf("过期回调不应产生效果：loaded=%d shown=%d saved=%d", loaded.Load(), shownPrompts.Load(), savedCreds.Load())
	}

	// 锁定期间尝试发起导航应被直接忽略。
	b.LockSession()
	b.startNavigation(tab, "https://example.com/blocked", false)
	if loaded.Load() != 0 {
		t.Fatalf("锁定期间不应发起导航：loaded=%d", loaded.Load())
	}
}

func TestBrowserResetToBlankClearsAllTabs(t *testing.T) {
	b := &Browser{media: &fakeMediaController{}}
	t1 := b.tabs.add(nil)
	t1.title = "Page 1"
	t2 := b.tabs.add(nil)
	t2.title = "Page 2"
	if err := b.ResetToBlank(); err != nil {
		t.Fatal(err)
	}
	if len(b.tabs.items) != 0 || b.tabs.active != nil {
		t.Fatalf("无窗口测试下 ResetToBlank 应清空旧标签：items=%d active=%v", len(b.tabs.items), b.tabs.active)
	}
}
