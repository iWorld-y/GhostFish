package browser

import (
	"errors"
	"fmt"
	"os"

	"ghostfish/internal/applock"
	"ghostfish/internal/library"

	"github.com/egoist/mygo/ui"
)

// libraryPanelState 保存 macOS 共用历史与收藏列表面板的界面状态。
type libraryPanelState struct {
	open                bool
	modalOpen           bool
	activeTab           string // "bookmarks" 或 "history"
	errorText           string
	confirmClearHistory bool
	renamingURL         string
	renameDraft         string
	renameFocus         bool
}

func (a *Browser) libraryHasAnyEnabled() bool {
	if a.library == nil || a.locked.Load() {
		return false
	}
	return a.library.HistoryEnabled() || a.library.BookmarksEnabled()
}

func (a *Browser) toggleLibraryPanel() {
	if a.libraryPanel.open {
		a.closeLibraryPanel()
		return
	}
	a.openLibraryPanel()
}

func (a *Browser) openLibraryPanel() {
	if !a.libraryHasAnyEnabled() {
		return
	}
	a.libraryPanel.open = true
	a.libraryPanel.modalOpen = true
	a.libraryPanel.errorText = ""
	a.libraryPanel.confirmClearHistory = false
	a.libraryPanel.renamingURL = ""
	a.libraryPanel.renameDraft = ""
	a.syncLibraryActiveTab()
	if a.win != nil {
		a.win.Invalidate()
	}
}

func (a *Browser) closeLibraryPanel() {
	a.libraryPanel.open = false
	a.libraryPanel.modalOpen = false
	a.libraryPanel.errorText = ""
	a.libraryPanel.confirmClearHistory = false
	a.libraryPanel.renamingURL = ""
	a.libraryPanel.renameDraft = ""
	if a.win != nil {
		a.win.Invalidate()
	}
}

func (a *Browser) syncLibraryActiveTab() {
	if a.library == nil {
		return
	}
	bookOn := a.library.BookmarksEnabled()
	histOn := a.library.HistoryEnabled()
	switch a.libraryPanel.activeTab {
	case "bookmarks":
		if !bookOn && histOn {
			a.libraryPanel.activeTab = "history"
		}
	case "history":
		if !histOn && bookOn {
			a.libraryPanel.activeTab = "bookmarks"
		}
	default:
		if bookOn {
			a.libraryPanel.activeTab = "bookmarks"
		} else if histOn {
			a.libraryPanel.activeTab = "history"
		}
	}
}

func (a *Browser) currentTabURL() string {
	tab := a.tabs.active
	if tab == nil {
		return ""
	}
	if tab.url != "" {
		return tab.url
	}
	if tab.openedPage && tab.view != nil {
		return tab.view.Page().URL()
	}
	return ""
}

// currentTabBookmarked 报告当前标签是否处于已打开有效网页且已被收藏的状态。
func (a *Browser) currentTabBookmarked() bool {
	if a.library == nil || a.locked.Load() || !a.library.BookmarksEnabled() {
		return false
	}
	tab := a.tabs.active
	if tab == nil || !tab.openedPage || tab.authPrompt != nil || tab.authLoading || tab.errorText != "" {
		return false
	}
	return a.library.IsBookmarked(a.currentTabURL())
}

// toggleCurrentTabBookmark 点击星标时收藏或取消收藏当前网页，不可收藏时提示原因。
func (a *Browser) toggleCurrentTabBookmark() {
	if a.library == nil || a.locked.Load() || !a.library.BookmarksEnabled() {
		return
	}
	tab := a.tabs.active
	if tab == nil || !tab.openedPage {
		a.starNotice = "当前标签尚未打开网页，无法收藏"
		a.invalidateWindow()
		return
	}
	if tab.authPrompt != nil || tab.authLoading {
		a.starNotice = "网页正在身份验证中，暂不可收藏"
		a.invalidateWindow()
		return
	}
	if tab.errorText != "" {
		a.starNotice = "网页加载失败，暂不可收藏"
		a.invalidateWindow()
		return
	}
	rawURL := a.currentTabURL()
	canon, reason, ok := a.library.CanBookmark(rawURL)
	if !ok {
		a.starNotice = reason
		a.invalidateWindow()
		return
	}
	lib := a.library
	lockGen := a.lockGeneration.Load()
	bookEpoch, enabled := lib.BookmarksEpoch()
	if !enabled {
		return
	}
	if lib.IsBookmarked(canon) {
		a.runLibBg(func() {
			err := lib.RemoveBookmarkWithEpoch(bookEpoch, canon)
			a.dispatchLibMain(func() {
				curEpoch, _ := lib.BookmarksEpoch()
				if a.locked.Load() || a.lockGeneration.Load() != lockGen || curEpoch != bookEpoch ||
					errors.Is(err, library.ErrStaleEpoch) || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
					return
				}
				if err != nil {
					a.starNotice = fmt.Sprintf("取消收藏失败：%v", err)
				} else {
					a.starNotice = ""
				}
				a.invalidateWindow()
			})
		})
		return
	}
	title := tab.effectivePageTitle()
	a.runLibBg(func() {
		_, err := lib.AddBookmarkWithEpoch(bookEpoch, rawURL, title)
		a.dispatchLibMain(func() {
			curEpoch, _ := lib.BookmarksEpoch()
			if a.locked.Load() || a.lockGeneration.Load() != lockGen || curEpoch != bookEpoch ||
				errors.Is(err, library.ErrStaleEpoch) || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
				return
			}
			if err != nil {
				a.starNotice = fmt.Sprintf("收藏失败：%v", err)
			} else {
				a.starNotice = ""
			}
			a.invalidateWindow()
		})
	})
}

// reportLibrarySaveError 在历史保存或更新失败时展示不含敏感网址和标题的可见提示。
func (a *Browser) reportLibrarySaveError(safeMessage string) {
	if a.locked.Load() {
		return
	}
	a.starNotice = safeMessage
	if a.libraryPanel.open {
		a.libraryPanel.errorText = safeMessage
	}
	fmt.Fprintf(os.Stderr, "ghostfish: %s\n", safeMessage)
	a.invalidateWindow()
}

// openLibraryEntry 复用空白且无草稿的当前标签，否则新建并选中标签，走现有网址校验与认证流程打开。
func (a *Browser) openLibraryEntry(rawURL string) {
	a.closeLibraryPanel()
	if a.locked.Load() {
		return
	}
	parsed, err := parseURL(rawURL)
	var target *browserTab
	if a.tabs.active != nil && a.tabs.active.isReusableBlank() {
		target = a.tabs.active
	} else {
		if a.win != nil {
			created, createErr := a.createTab()
			if createErr != nil {
				fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", createErr)
				return
			}
			target = created
		} else {
			target = a.tabs.add(nil)
		}
	}
	if err != nil {
		target.input = rawURL
		target.editing = true
		target.errorText = err.Error()
		a.focusAddress = true
		a.invalidateWindow()
		return
	}
	target.input = parsed
	target.editing = true
	target.errorText = ""
	a.startNavigation(target, parsed, false)
	a.invalidateWindow()
}

func (a *Browser) invalidateWindow() {
	if a.win != nil {
		a.win.Invalidate()
	}
}

func (a *Browser) starNoticeBar(c *ui.Context) {
	if a.starNotice == "" || a.locked.Load() {
		return
	}
	theme := c.Theme()
	ui.Row(c).FillWidth().Padding(4, 10).Gap(8).AlignItems(ui.Center).Background(theme.Surface).
		Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - 1, W: r.W, H: 1}, theme.Border, 0)
		}).Children(func() {
		ui.Text(c, a.starNotice).FontSize(12).Wrap().Grow(1).TextColor(theme.Danger)
		ui.Button(c, "知道了").OnClick(func() {
			a.starNotice = ""
			a.invalidateWindow()
		})
	})
}

func (a *Browser) libraryPanelView(c *ui.Context) {
	if !a.libraryPanel.open {
		return
	}
	if !a.libraryHasAnyEnabled() {
		a.closeLibraryPanel()
		return
	}
	a.syncLibraryActiveTab()
	width, height := c.Size()
	a.libraryPanel.modalOpen = true
	bookOn := a.library.BookmarksEnabled()
	histOn := a.library.HistoryEnabled()

	ui.Modal(c, &a.libraryPanel.modalOpen, func() {
		ui.Column(c).Width(min(460, max(200, width-64))).MaxHeight(max(160, height-64)).Gap(12).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				title := "历史与收藏"
				if bookOn && !histOn {
					title = "收藏夹"
				} else if histOn && !bookOn {
					title = "历史记录"
				}
				ui.Text(c, title).FontSize(18).Bold().Grow(1)
				ui.Button(c, "×").Label("关闭列表").OnClick(a.closeLibraryPanel)
			})
			if bookOn && histOn {
				ui.Row(c).FillWidth().Gap(8).Children(func() {
					if a.libraryPanel.activeTab == "bookmarks" {
						ui.PrimaryButton(c, "收藏夹").OnClick(func() {
							a.libraryPanel.activeTab = "bookmarks"
							a.libraryPanel.confirmClearHistory = false
						})
						ui.Button(c, "历史记录").OnClick(func() {
							a.libraryPanel.activeTab = "history"
							a.libraryPanel.renamingURL = ""
						})
					} else {
						ui.Button(c, "收藏夹").OnClick(func() {
							a.libraryPanel.activeTab = "bookmarks"
							a.libraryPanel.confirmClearHistory = false
						})
						ui.PrimaryButton(c, "历史记录").OnClick(func() {
							a.libraryPanel.activeTab = "history"
							a.libraryPanel.renamingURL = ""
						})
					}
				})
			}
			ui.Divider(c)
			if a.libraryPanel.errorText != "" {
				ui.Text(c, a.libraryPanel.errorText).FontSize(12).Wrap().TextColor(c.Theme().Danger)
			}
			ui.Scroll(c).Shrink(1).Children(func() {
				if a.libraryPanel.activeTab == "bookmarks" && bookOn {
					a.renderBookmarksTab(c)
				} else if histOn {
					a.renderHistoryTab(c)
				}
			})
		})
	})
	if !a.libraryPanel.modalOpen && a.libraryPanel.open {
		a.closeLibraryPanel()
	}
}

func (a *Browser) renderBookmarksTab(c *ui.Context) {
	entries, err := a.library.BookmarkEntries()
	if err != nil {
		ui.Text(c, "读取收藏夹失败："+err.Error()).Wrap().TextColor(c.Theme().Danger)
		return
	}
	if len(entries) == 0 {
		ui.Text(c, "暂无收藏。点击标签栏右侧星标可收藏当前网页。").Wrap().TextColor(c.Theme().TextMuted)
		return
	}
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		for _, entry := range entries {
			entry := entry
			ui.Column(c.Key(entry.URL)).FillWidth().Gap(4).Children(func() {
				if a.libraryPanel.renamingURL == entry.URL {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						input := ui.TextInput(c.Key("rename"), &a.libraryPanel.renameDraft).Label("收藏名称").Grow(1).MinWidth(0).
							OnSubmit(func() { a.commitBookmarkRename(entry.URL) })
						if a.libraryPanel.renameFocus {
							input.Focus()
							a.libraryPanel.renameFocus = false
						}
						ui.PrimaryButton(c, "保存名称").OnClick(func() { a.commitBookmarkRename(entry.URL) })
						ui.Button(c, "取消").OnClick(func() {
							a.libraryPanel.renamingURL = ""
							a.libraryPanel.renameDraft = ""
							a.libraryPanel.errorText = ""
						})
					})
				} else {
					ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
						ui.ButtonBase(c).Grow(1).MinWidth(0).Label(entry.Title).Tooltip(entry.URL).
							OnClick(func() { a.openLibraryEntry(entry.URL) }).Children(func() {
							ui.Column(c).FillWidth().Gap(2).Children(func() {
								ui.Text(c, entry.Title).SingleLine()
								ui.Text(c, entry.URL).FontSize(12).SingleLine().TextColor(c.Theme().TextMuted)
							})
						})
						ui.Button(c, "改名").Label("改名 " + entry.Title).OnClick(func() {
							a.libraryPanel.renamingURL = entry.URL
							a.libraryPanel.renameDraft = entry.Title
							a.libraryPanel.renameFocus = true
							a.libraryPanel.errorText = ""
						})
						ui.Button(c, "取消收藏").Label("取消收藏 " + entry.Title).OnClick(func() {
							a.removeBookmarkFromPanel(entry.URL)
						})
					})
				}
				ui.Divider(c)
			})
		}
	})
}

func (a *Browser) removeBookmarkFromPanel(target string) {
	if a.library == nil || a.locked.Load() {
		return
	}
	lib := a.library
	lockGen := a.lockGeneration.Load()
	bookEpoch, enabled := lib.BookmarksEpoch()
	if !enabled {
		return
	}
	a.runLibBg(func() {
		err := lib.RemoveBookmarkWithEpoch(bookEpoch, target)
		a.dispatchLibMain(func() {
			curEpoch, _ := lib.BookmarksEpoch()
			if a.locked.Load() || a.lockGeneration.Load() != lockGen || curEpoch != bookEpoch ||
				errors.Is(err, library.ErrStaleEpoch) || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
				return
			}
			if err != nil {
				a.libraryPanel.errorText = err.Error()
			} else {
				a.libraryPanel.errorText = ""
			}
			a.invalidateWindow()
		})
	})
}

func (a *Browser) commitBookmarkRename(canonical string) {
	if a.library == nil || a.locked.Load() {
		return
	}
	lib := a.library
	draft := a.libraryPanel.renameDraft
	lockGen := a.lockGeneration.Load()
	bookEpoch, enabled := lib.BookmarksEpoch()
	if !enabled {
		return
	}
	a.runLibBg(func() {
		err := lib.RenameBookmarkWithEpoch(bookEpoch, canonical, draft)
		a.dispatchLibMain(func() {
			curEpoch, _ := lib.BookmarksEpoch()
			if a.locked.Load() || a.lockGeneration.Load() != lockGen || curEpoch != bookEpoch ||
				errors.Is(err, library.ErrStaleEpoch) || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
				return
			}
			if err != nil {
				a.libraryPanel.errorText = err.Error()
				a.invalidateWindow()
				return
			}
			a.libraryPanel.renamingURL = ""
			a.libraryPanel.renameDraft = ""
			a.libraryPanel.errorText = ""
			a.invalidateWindow()
		})
	})
}

func (a *Browser) renderHistoryTab(c *ui.Context) {
	entries, err := a.library.HistoryEntries()
	if err != nil {
		ui.Text(c, "读取历史记录失败："+err.Error()).Wrap().TextColor(c.Theme().Danger)
		return
	}
	ui.Column(c).FillWidth().Gap(8).Children(func() {
		if len(entries) > 0 {
			if a.libraryPanel.confirmClearHistory {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "确认清空全部历史记录？收藏夹不受影响。").FontSize(12).Wrap().Grow(1).TextColor(c.Theme().Danger)
					ui.Button(c, "取消").OnClick(func() { a.libraryPanel.confirmClearHistory = false })
					ui.PrimaryButton(c, "确认清空").OnClick(func() {
						a.clearHistoryFromPanel()
					})
				})
			} else {
				ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
					ui.Button(c, "清空全部历史").OnClick(func() { a.libraryPanel.confirmClearHistory = true })
				})
			}
			ui.Divider(c)
		}
		if len(entries) == 0 {
			ui.Text(c, "暂无历史记录。").TextColor(c.Theme().TextMuted)
			return
		}
		for _, entry := range entries {
			entry := entry
			ui.Column(c.Key(entry.URL)).FillWidth().Gap(4).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					ui.ButtonBase(c).Grow(1).MinWidth(0).Label(entry.Title).Tooltip(entry.URL).
						OnClick(func() { a.openLibraryEntry(entry.URL) }).Children(func() {
						ui.Column(c).FillWidth().Gap(2).Children(func() {
							ui.Text(c, entry.Title).SingleLine()
							ui.Text(c, entry.URL).FontSize(12).SingleLine().TextColor(c.Theme().TextMuted)
						})
					})
					ui.Button(c, "删除").Label("删除 " + entry.Title).OnClick(func() {
						a.deleteHistoryFromPanel(entry.URL)
					})
				})
				ui.Divider(c)
			})
		}
	})
}

func (a *Browser) clearHistoryFromPanel() {
	if a.library == nil || a.locked.Load() || !a.library.HistoryEnabled() {
		return
	}
	lib := a.library
	lockGen := a.lockGeneration.Load()
	histEpoch, _ := lib.HistoryEpoch()
	a.runLibBg(func() {
		err := lib.ClearHistoryWithEpoch(histEpoch)
		a.dispatchLibMain(func() {
			curEpoch, _ := lib.HistoryEpoch()
			if a.locked.Load() || a.lockGeneration.Load() != lockGen || curEpoch != histEpoch ||
				errors.Is(err, library.ErrStaleEpoch) || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
				return
			}
			if err != nil {
				a.libraryPanel.errorText = err.Error()
			} else {
				a.libraryPanel.errorText = ""
				a.libraryPanel.confirmClearHistory = false
			}
			a.invalidateWindow()
		})
	})
}

func (a *Browser) deleteHistoryFromPanel(target string) {
	if a.library == nil || a.locked.Load() {
		return
	}
	lib := a.library
	lockGen := a.lockGeneration.Load()
	histEpoch, enabled := lib.HistoryEpoch()
	if !enabled {
		return
	}
	a.runLibBg(func() {
		err := lib.DeleteHistoryWithEpoch(histEpoch, target)
		a.dispatchLibMain(func() {
			curEpoch, _ := lib.HistoryEpoch()
			if a.locked.Load() || a.lockGeneration.Load() != lockGen || curEpoch != histEpoch ||
				errors.Is(err, library.ErrStaleEpoch) || errors.Is(err, applock.ErrLocked) || errors.Is(err, applock.ErrStaleSession) {
				return
			}
			if err != nil {
				a.libraryPanel.errorText = err.Error()
			} else {
				a.libraryPanel.errorText = ""
			}
			a.invalidateWindow()
		})
	})
}
