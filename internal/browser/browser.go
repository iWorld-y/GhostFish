package browser

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"ghostfish/internal/applock"
	"ghostfish/internal/library"

	"github.com/egoist/mygo"
)

const addressPollInterval = 500 * time.Millisecond

// createTab 创建独立网页视图并选中新的空白标签页。
func (a *Browser) createTab() (*browserTab, error) {
	view, err := a.win.NewWebView(mygo.WebViewOptions{})
	if err != nil {
		return nil, err
	}
	return a.addTab(view), nil
}

// addTab 接入网页视图并将其选为当前标签。
func (a *Browser) addTab(view *mygo.WebView) *browserTab {
	previous := a.tabs.active
	tab := a.tabs.add(view)
	a.watchTabView(tab, view)
	a.installAuthHandler(tab, view, "")
	a.focusAddress = true
	a.revealActiveTab = true
	a.win.Invalidate()
	a.syncAuthTab(previous)
	return tab
}

// watchTabView 只处理当前网页视图的导航、失败和标题事件。
func (a *Browser) watchTabView(tab *browserTab, view *mygo.WebView) {
	view.Page().OnWillNavigate(func(event *mygo.NavigateEvent) {
		a.handleWillNavigate(tab, view, event)
	})
	view.Page().OnDidNavigate(func(rawURL string) {
		a.handleDidNavigate(tab, view, rawURL)
	})
	view.Page().OnDidFinishLoad(func() {
		a.handleDidFinishLoad(tab, view, view.Page().URL())
	})
	view.Page().OnDidFailLoad(func(err *mygo.LoadError) {
		a.handleDidFailLoad(tab, view, fmt.Sprintf("载入网址失败：%s", err.Description))
	})
	view.Page().OnPageTitleUpdated(func(event *mygo.TitleEvent) {
		a.handleTitleUpdated(tab, view, event.Title)
	})
}

func (a *Browser) handleWillNavigate(tab *browserTab, view *mygo.WebView, event *mygo.NavigateEvent) {
	if a.locked.Load() || tab.view != view {
		return
	}
	prepared := tab.authPrepared
	a.cancelTabAuth(tab)
	tab.pageWillNavigate(event.UserInitiated)
	// 新导航开始后清空上一页的文档标题追踪，避免无标题新页面沿用旧标题。
	tab.navPageTitle = ""
	tab.navTitleTracking = true
	if !event.UserInitiated {
		a.saveVerifiedAuth(tab, prepared)
	}
	tab.authURL = event.URL
	tab.authLoading = true
	// 旧版 WebKitGTK 的导航事件可能来自子框架，不能据此确认主文档。
	tab.authMainFrame = runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if view != nil {
		a.installAuthHandler(tab, view, event.URL)
	}
}

func (a *Browser) handleDidNavigate(tab *browserTab, view *mygo.WebView, rawURL string) {
	if a.locked.Load() || tab.view != view || !a.tabs.accepts(tab, tab.generation) {
		return
	}
	prevURL := tab.url
	tab.authLoading = false
	tab.authMainFrame = false
	changed := tab.commitPageLoad(rawURL)
	if changed && a.tabs.active == tab {
		a.focusAddress = false
	}
	// 主文档切换到不同地址时重置新页面标题状态，防止未收到标题事件时沿用上一页标题。
	if rawURL != prevURL && rawURL != "" && rawURL != "about:blank" {
		tab.navPageTitle = ""
		tab.navTitleTracking = true
	}
	// 仅在历史记录已开启且非认证拒绝中间态时暂存候选，并绑定历史开关代次，
	// 防止开关启停跨越同一次加载导致补录或旧访问重现。
	tab.navCandidateValid = false
	tab.navCandidateURL = ""
	tab.navHistoryEpoch = 0
	if a.library != nil && (tab.authPrompt == nil || !tab.authPrompt.awaitingDenial) {
		if epoch, enabled := a.library.HistoryEpoch(); enabled {
			tab.navCandidateURL = rawURL
			tab.navCandidateGen = tab.generation
			tab.navHistoryEpoch = epoch
			tab.navCandidateValid = true
		}
	}
	if tab.observeURL(rawURL) || changed {
		if a.win != nil {
			a.win.Invalidate()
		}
	}
}

func (a *Browser) handleDidFinishLoad(tab *browserTab, view *mygo.WebView, finalURL string) {
	if a.locked.Load() || tab.view != view || !a.tabs.accepts(tab, tab.generation) {
		return
	}
	wasAuthIntermediate := tab.authPrompt != nil && tab.authPrompt.awaitingDenial
	if tab.finishPageLoad(finalURL) && a.win != nil {
		a.win.Invalidate()
	}
	a.finishAuthLoad(tab, view, false)

	// 仅在主文档完成加载、未锁定、未处于认证拒绝/等待态、且匹配导航代次与历史开关代次时记录最终网址。
	candidateValid := tab.navCandidateValid && tab.navCandidateGen == tab.generation && tab.navHistoryEpoch != 0
	candidateURL := tab.navCandidateURL
	candidateEpoch := tab.navHistoryEpoch
	tab.navCandidateValid = false
	tab.navCandidateURL = ""
	tab.navHistoryEpoch = 0
	if !candidateValid || wasAuthIntermediate || tab.authPrompt != nil {
		return
	}
	targetURL := finalURL
	if targetURL == "" || targetURL == "about:blank" {
		targetURL = candidateURL
	}
	if targetURL != "" && targetURL != "about:blank" {
		tab.updateURL(targetURL)
	}
	if a.library != nil {
		curEpoch, enabled := a.library.HistoryEpoch()
		if enabled && curEpoch == candidateEpoch {
			navGen := tab.generation
			lockGen := a.lockGeneration.Load()
			recordTitle := tab.effectivePageTitle()
			lib := a.library
			a.runLibBg(func() {
				vid, canon, recorded, recErr := lib.RecordVisitWithEpoch(candidateEpoch, targetURL, recordTitle)
				a.dispatchLibMain(func() {
					if a.locked.Load() || a.lockGeneration.Load() != lockGen {
						return
					}
					if recErr != nil {
						if !errors.Is(recErr, applock.ErrLocked) && !errors.Is(recErr, applock.ErrStaleSession) {
							a.reportLibrarySaveError("保存历史记录失败，请检查系统钥匙串或磁盘权限后重试")
						}
						return
					}
					if !recorded || tab.view != view || !a.tabs.accepts(tab, navGen) {
						return
					}
					tab.lastVisitID = vid
					tab.lastVisitURL = canon
					// 若后台写入期间页面标题刚到达，补发一次匹配本次访问的标题更新。
					if tab.navTitleTracking && tab.navPageTitle != "" && tab.navPageTitle != recordTitle {
						a.dispatchVisitTitleUpdate(lib, vid, canon, tab.navPageTitle, lockGen)
					}
				})
			})
		}
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

func (a *Browser) dispatchVisitTitleUpdate(lib *library.Manager, visitID uint64, canonical, rawTitle string, lockGen uint64) {
	a.runLibBg(func() {
		err := lib.UpdateVisitTitle(visitID, canonical, rawTitle)
		if err == nil || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
			return
		}
		a.dispatchLibMain(func() {
			if a.locked.Load() || a.lockGeneration.Load() != lockGen {
				return
			}
			a.reportLibrarySaveError("更新历史记录标题失败，请检查系统钥匙串或磁盘权限后重试")
		})
	})
}

func (a *Browser) handleDidFailLoad(tab *browserTab, view *mygo.WebView, message string) {
	if tab.view == view {
		tab.navCandidateValid = false
		tab.navCandidateURL = ""
		tab.navHistoryEpoch = 0
		tab.lastVisitID = 0
		tab.lastVisitURL = ""
	}
	if a.locked.Load() {
		return
	}
	if tab.failPageLoad(view, message) {
		if a.tabs.active == tab {
			a.focusAddress = true
		}
		if a.win != nil {
			a.win.Invalidate()
		}
	}
	a.finishAuthLoad(tab, view, true)
}

func (a *Browser) handleTitleUpdated(tab *browserTab, view *mygo.WebView, rawTitle string) {
	if a.locked.Load() || tab.view != view {
		return
	}
	clean := strings.TrimSpace(rawTitle)
	title := clean
	if title == "" {
		title = "新标签页"
	}
	tab.title = title
	tab.navPageTitle = clean
	tab.navTitleTracking = true
	if a.library != nil && tab.lastVisitID != 0 && tab.lastVisitURL != "" {
		a.dispatchVisitTitleUpdate(a.library, tab.lastVisitID, tab.lastVisitURL, rawTitle, a.lockGeneration.Load())
	}
	if a.win != nil {
		a.win.Invalidate()
	}
}

// replaceTabView 使未打开网页的旧加载回调与新请求隔离。
func (a *Browser) replaceTabView(tab *browserTab) error {
	view, err := a.win.NewWebView(mygo.WebViewOptions{})
	if err != nil {
		return err
	}
	old := tab.view
	tab.view = view
	a.watchTabView(tab, view)
	a.installAuthHandler(tab, view, "")
	old.Destroy()
	a.win.Invalidate()
	return nil
}

// selectTab 显示已有标签页，并同步其当前网址。
func (a *Browser) selectTab(tab *browserTab) {
	previous := a.tabs.active
	if a.tabs.active == tab || !a.tabs.selectTab(tab) {
		return
	}
	tab.setFocused(false)
	if tab.openedPage {
		tab.updateURL(tab.view.Page().URL())
	}
	a.focusAddress = tab.showsAddress()
	a.revealActiveTab = true
	a.win.Invalidate()
	a.syncAuthTab(previous)
}

// closeTab 释放网页视图；关闭最后一个标签页时关闭窗口。
func (a *Browser) closeTab(tab *browserTab) {
	previous := a.tabs.active
	a.cancelTabAuth(tab)
	wasActive := a.tabs.active == tab
	removed, last := a.tabs.remove(tab)
	if !removed {
		return
	}
	view := tab.view
	tab.view = nil
	view.Destroy()
	if last {
		a.win.Close()
		return
	}
	if wasActive {
		active := a.tabs.active
		active.setFocused(false)
		if active.openedPage {
			active.updateURL(active.view.Page().URL())
		}
		a.focusAddress = active.showsAddress()
		a.revealActiveTab = true
	}
	a.win.Invalidate()
	a.syncAuthTab(previous)
}

// submitAddress 校验地址，并在后台准备认证后加载当前标签页。
func (a *Browser) submitAddress(tab *browserTab) {
	a.cancelTabAuth(tab)
	tab.beginNavigation()
	tab.pending = false
	if tab.cancelPageLoad() && tab.view != nil {
		if !tab.openedPage || tab.openingFirstPage {
			if err := a.replaceTabView(tab); err != nil {
				tab.view.Page().Stop()
				tab.errorText = fmt.Sprintf("重试失败：%v", err)
				return
			}
		} else {
			tab.view.Page().Stop()
		}
	}
	if strings.TrimSpace(tab.input) == "" {
		tab.errorText = ""
		return
	}
	rawURL, err := parseURL(tab.input)
	if err != nil {
		tab.errorText = err.Error()
		return
	}
	tab.updateURL(tab.view.Page().URL())
	tab.input = rawURL
	tab.editing = true
	tab.errorText = ""
	a.startNavigation(tab, rawURL, false)
}

// startNavigation 在后台准备认证，始终在主线程检查标签、导航与锁定状态后才加载。
func (a *Browser) startNavigation(tab *browserTab, rawURL string, startup bool) {
	if a.locked.Load() {
		return
	}
	a.cancelTabAuth(tab)
	generation := tab.beginNavigation()
	lockGen := a.lockGeneration.Load()
	view := tab.view
	tab.authURL = rawURL
	tab.authSourceURL = rawURL
	tab.authLoading = true
	tab.pending = true
	tab.startPageLoad(rawURL, startup)
	ctx, cancel := context.WithCancel(context.Background())
	tab.cancelNavigation = cancel
	go func() {
		defer cancel()
		prepared := a.prepareAuth(ctx, rawURL)
		if ctx.Err() != nil {
			return
		}
		a.dispatchAuth(func() {
			if a.locked.Load() || a.lockGeneration.Load() != lockGen || ctx.Err() != nil || !a.tabs.accepts(tab, generation) || tab.view != view {
				return
			}
			tab.pending = false
			tab.cancelNavigation = nil
			tab.authPrepared = prepared
			a.installAuthHandler(tab, view, rawURL)
			tab.authMainFrame = true
			if err := a.loadAuthURL(tab, rawURL); err != nil {
				tab.authLoading = false
				tab.authMainFrame = false
				tab.failPageLoad(view, fmt.Sprintf("载入网址失败：%v", err))
			}
			if a.win != nil {
				a.win.Invalidate()
			}
		})
	}()
}

// startAddressPolling 补充平台未发出事件的同文档网址变化。
func (a *Browser) startAddressPolling() {
	a.stopAddressPolling()
	if a.locked.Load() {
		return
	}
	generation := a.pollGeneration
	a.scheduleAddressPoll(generation)
}

// scheduleAddressPoll 只在窗口可见且未锁定时同步当前标签页的网址。
func (a *Browser) scheduleAddressPoll(generation uint64) {
	a.pollTimer = time.AfterFunc(addressPollInterval, func() {
		mygo.RunOnMain(func() {
			if a.locked.Load() || generation != a.pollGeneration || !a.win.IsVisible() {
				return
			}
			if tab := a.tabs.active; tab != nil && tab.observeURL(tab.view.Page().URL()) {
				a.win.Invalidate()
			}
			a.scheduleAddressPoll(generation)
		})
	})
}

// stopAddressPolling 取消窗口隐藏或关闭后的地址读取。
func (a *Browser) stopAddressPolling() {
	a.pollGeneration++
	if a.pollTimer != nil {
		a.pollTimer.Stop()
		a.pollTimer = nil
	}
}
