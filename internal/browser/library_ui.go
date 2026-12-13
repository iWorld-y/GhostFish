package browser

import (
	"errors"
	"fmt"
	"os"

	"ghostfish/internal/applock"
	"ghostfish/internal/library"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// libraryPanelState 保存 macOS 共用历史与收藏列表面板的界面状态。
type libraryPanelState struct {
	open                bool
	activeTab           string // "bookmarks" 或 "history"
	errorText           string
	confirmClearHistory bool
	renamingURL         string
	renameDraft         string

	signalsInit            bool
	openSig                *ui.Signal[bool]
	activeTabSig           *ui.Signal[string]
	errorSig               *ui.Signal[string]
	confirmClearHistorySig *ui.Signal[bool]
	renamingURLSig         *ui.Signal[string]
	renameDraftSig         *ui.Signal[string]
}

func (p *libraryPanelState) ensureSignals() {
	if p.signalsInit {
		return
	}
	p.signalsInit = true
	p.openSig = ui.NewSignal(p.open)
	p.activeTabSig = ui.NewSignal(p.activeTab)
	p.errorSig = ui.NewSignal(p.errorText)
	p.confirmClearHistorySig = ui.NewSignal(p.confirmClearHistory)
	p.renamingURLSig = ui.NewSignal(p.renamingURL)
	p.renameDraftSig = ui.NewSignal(p.renameDraft)
}

func (p *libraryPanelState) openSignal() *ui.Signal[bool] {
	p.ensureSignals()
	return p.openSig
}

func (p *libraryPanelState) activeTabSignal() *ui.Signal[string] {
	p.ensureSignals()
	return p.activeTabSig
}

func (p *libraryPanelState) errorSignal() *ui.Signal[string] {
	p.ensureSignals()
	return p.errorSig
}

func (p *libraryPanelState) confirmClearHistorySignal() *ui.Signal[bool] {
	p.ensureSignals()
	return p.confirmClearHistorySig
}

func (p *libraryPanelState) renamingURLSignal() *ui.Signal[string] {
	p.ensureSignals()
	return p.renamingURLSig
}

func (p *libraryPanelState) renameDraftSignal() *ui.Signal[string] {
	p.ensureSignals()
	return p.renameDraftSig
}

func (p *libraryPanelState) syncSignals() {
	if !p.signalsInit {
		return
	}
	p.openSig.Set(p.open)
	p.activeTabSig.Set(p.activeTab)
	p.errorSig.Set(p.errorText)
	p.confirmClearHistorySig.Set(p.confirmClearHistory)
	p.renamingURLSig.Set(p.renamingURL)
	p.renameDraftSig.Set(p.renameDraft)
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
	a.libraryPanel.errorText = ""
	a.libraryPanel.confirmClearHistory = false
	a.libraryPanel.renamingURL = ""
	a.libraryPanel.renameDraft = ""
	a.syncLibraryActiveTab()
	a.libraryPanel.syncSignals()
	a.RefreshLibrary()
}

func (a *Browser) closeLibraryPanel() {
	a.libraryPanel.open = false
	a.libraryPanel.errorText = ""
	a.libraryPanel.confirmClearHistory = false
	a.libraryPanel.renamingURL = ""
	a.libraryPanel.renameDraft = ""
	a.libraryPanel.syncSignals()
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
	a.libraryPanel.syncSignals()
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
	if tab == nil || !tab.bookmarkable() {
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
		a.setStarNotice("当前标签尚未打开网页，无法收藏")
		return
	}
	if tab.authPrompt != nil || tab.authLoading {
		a.setStarNotice("网页正在身份验证中，暂不可收藏")
		return
	}
	if tab.errorText != "" {
		a.setStarNotice("网页加载失败，暂不可收藏")
		return
	}
	rawURL := a.currentTabURL()
	canon, reason, ok := a.library.CanBookmark(rawURL)
	if !ok {
		a.setStarNotice(reason)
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
					a.setStarNotice(fmt.Sprintf("取消收藏失败：%v", err))
				} else {
					a.setStarNotice("")
				}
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
				a.setStarNotice(fmt.Sprintf("收藏失败：%v", err))
			} else {
				a.setStarNotice("")
			}
		})
	})
}

// reportLibrarySaveError 在历史保存或更新失败时展示不含敏感网址和标题的可见提示。
func (a *Browser) reportLibrarySaveError(safeMessage string) {
	if a.locked.Load() {
		return
	}
	a.setStarNotice(safeMessage)
	if a.libraryPanel.open {
		a.libraryPanel.errorText = safeMessage
		a.libraryPanel.syncSignals()
	}
	fmt.Fprintf(os.Stderr, "ghostfish: %s\n", safeMessage)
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
		target.setInput(rawURL)
		target.editing = true
		target.setErrorText(err.Error())
		a.requestFocusAddress()
		return
	}
	target.setInput(parsed)
	target.editing = true
	target.setErrorText("")
	a.startNavigation(target, parsed, false)
}

func (a *Browser) starNoticeBar() {
	a.ensureSignals()
	ui.Show(func() bool {
		return !a.lockedSignal().Get() && a.starNoticeSignal().Get() != ""
	}, func() {
		ui.Row().Draw(func(p *ui.Painter, r ui.Rect) {
			p.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - 1, W: r.W, H: 1}, s.Palette.Border, 0)
		}).Style(
			s.Width(s.Fill),
			s.Padding(4, 10),
			s.Gap(8),
			s.Align(s.Center),
			s.Background(s.Palette.Surface),
		).Children(func() {
			ui.Text(a.starNoticeSignal()).Style(s.FontSize(12), s.Grow(1), s.TextColor(s.Palette.Danger))
			ui.Button("知道了").OnClick(func() {
				a.setStarNotice("")
			})
		})
	})
}

func (a *Browser) libraryPanelView() {
	a.ensureSignals()
	c := ui.Current()
	size := c.Size()

	// Escape 或点击背板关闭 Dialog 时同步收尾面板状态。
	ui.Watch(a.libraryPanel.openSignal().Get, func(open, prev bool) {
		if !open && prev && a.libraryPanel.open {
			a.closeLibraryPanel()
		}
	})

	ui.Dialog(a.libraryPanel.openSignal(), func(panel ui.Element) {
		panel.Style(s.MinWidth(0))
		ui.Column().Style(
			s.Width(func() float32 { return min(460, max(200, size.Get().Width-64)) }),
			s.MaxHeight(func() float32 { return max(160, size.Get().Height-64) }),
			s.Gap(12),
		).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Text(func() string {
					bookOn := a.bookmarksEnabledSignal().Get()
					histOn := a.historyEnabledSignal().Get()
					if bookOn && !histOn {
						return "收藏夹"
					}
					if histOn && !bookOn {
						return "历史记录"
					}
					return "历史与收藏"
				}).Style(s.FontSize(18), s.FontWeight(s.Bold), s.Grow(1))
				ui.Button("×").Label("关闭列表").OnClick(a.closeLibraryPanel)
			})
			ui.Show(func() bool {
				return a.bookmarksEnabledSignal().Get() && a.historyEnabledSignal().Get()
			}, func() {
				ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
					ui.Show(func() bool { return a.libraryPanel.activeTabSignal().Get() == "bookmarks" }, func() {
						ui.PrimaryButton("收藏夹").OnClick(func() {
							a.libraryPanel.activeTab = "bookmarks"
							a.libraryPanel.confirmClearHistory = false
							a.libraryPanel.syncSignals()
						})
						ui.Button("历史记录").OnClick(func() {
							a.libraryPanel.activeTab = "history"
							a.libraryPanel.renamingURL = ""
							a.libraryPanel.syncSignals()
						})
					}, func() {
						ui.Button("收藏夹").OnClick(func() {
							a.libraryPanel.activeTab = "bookmarks"
							a.libraryPanel.confirmClearHistory = false
							a.libraryPanel.syncSignals()
						})
						ui.PrimaryButton("历史记录").OnClick(func() {
							a.libraryPanel.activeTab = "history"
							a.libraryPanel.renamingURL = ""
							a.libraryPanel.syncSignals()
						})
					})
				})
			})
			ui.Divider()
			ui.Show(func() bool { return a.libraryPanel.errorSignal().Get() != "" }, func() {
				ui.Text(a.libraryPanel.errorSignal()).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
			})
			ui.ScrollView().Style(s.Shrink(1)).Children(func() {
				ui.DynamicOn(func() string {
					bookOn := a.bookmarksEnabledSignal().Get()
					histOn := a.historyEnabledSignal().Get()
					active := a.libraryPanel.activeTabSignal().Get()
					if active == "bookmarks" && bookOn {
						return "bookmarks"
					}
					if histOn {
						return "history"
					}
					if bookOn {
						return "bookmarks"
					}
					return ""
				}, func(tab string) {
					switch tab {
					case "bookmarks":
						a.renderBookmarksTab()
					case "history":
						a.renderHistoryTab()
					}
				})
			})
		})
	})
}

func (a *Browser) renderBookmarksTab() {
	ui.Show(func() bool { return a.bookmarkErrSignal().Get() != "" }, func() {
		ui.Text(func() string { return "读取收藏夹失败：" + a.bookmarkErrSignal().Get() }).Style(s.TextColor(s.Palette.Danger))
	}, func() {
		ui.Show(func() bool { return len(a.bookmarkEntriesSignal().Get()) == 0 }, func() {
			ui.Text("暂无收藏。点击标签栏右侧星标可收藏当前网页。").Style(s.TextColor(s.Palette.TextMuted))
		}, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.For(a.bookmarkEntriesSignal(), func(entry library.BookmarkEntry) string { return entry.URL }, func(entry library.BookmarkEntry) {
					entryURL := entry.URL
					currentTitle := ui.NewMemo(func() string {
						for _, item := range a.bookmarkEntriesSignal().Get() {
							if item.URL == entryURL {
								return item.Title
							}
						}
						return entry.Title
					})
					ui.Column().Key(entryURL).Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Show(func() bool { return a.libraryPanel.renamingURLSignal().Get() == entryURL }, func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
								ui.TextInput(a.libraryPanel.renameDraftSignal()).
									OnSubmit(func() { a.commitBookmarkRename(entryURL) }).
									OnChange(func() {
										a.libraryPanel.renameDraft = a.libraryPanel.renameDraftSignal().Peek()
									}).
									Key("rename").
									Label("收藏名称").
									AutoFocus().
									Style(s.Grow(1), s.MinWidth(0))
								ui.PrimaryButton("保存名称").OnClick(func() { a.commitBookmarkRename(entryURL) })
								ui.Button("取消").OnClick(func() {
									a.libraryPanel.renamingURL = ""
									a.libraryPanel.renameDraft = ""
									a.libraryPanel.errorText = ""
									a.libraryPanel.syncSignals()
								})
							})
						}, func() {
							ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
								ui.ButtonBase().Label(currentTitle).Tooltip(entryURL).
									OnClick(func() { a.openLibraryEntry(entryURL) }).
									Style(s.Grow(1), s.MinWidth(0)).
									Children(func() {
										ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
											ui.Text(currentTitle).Style(s.SingleLine(true))
											ui.Text(entryURL).Style(s.FontSize(12), s.SingleLine(true), s.TextColor(s.Palette.TextMuted))
										})
									})
								ui.Button("改名").Label(func() string { return "改名 " + currentTitle.Get() }).OnClick(func() {
									a.libraryPanel.renamingURL = entryURL
									a.libraryPanel.renameDraft = currentTitle.Peek()
									a.libraryPanel.errorText = ""
									a.libraryPanel.syncSignals()
								})
								ui.Button("取消收藏").Label(func() string { return "取消收藏 " + currentTitle.Get() }).OnClick(func() {
									a.removeBookmarkFromPanel(entryURL)
								})
							})
						})
						ui.Divider()
					})
				})
			})
		})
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
			a.libraryPanel.syncSignals()
		})
	})
}

func (a *Browser) commitBookmarkRename(canonical string) {
	if a.library == nil || a.locked.Load() {
		return
	}
	lib := a.library
	draft := a.libraryPanel.renameDraft
	if a.libraryPanel.signalsInit {
		draft = a.libraryPanel.renameDraftSig.Peek()
		a.libraryPanel.renameDraft = draft
	}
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
				a.libraryPanel.syncSignals()
				return
			}
			a.libraryPanel.renamingURL = ""
			a.libraryPanel.renameDraft = ""
			a.libraryPanel.errorText = ""
			a.libraryPanel.syncSignals()
		})
	})
}

func (a *Browser) renderHistoryTab() {
	ui.Show(func() bool { return a.historyErrSignal().Get() != "" }, func() {
		ui.Text(func() string { return "读取历史记录失败：" + a.historyErrSignal().Get() }).Style(s.TextColor(s.Palette.Danger))
	}, func() {
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Show(func() bool { return len(a.historyEntriesSignal().Get()) > 0 }, func() {
				ui.Show(a.libraryPanel.confirmClearHistorySignal(), func() {
					ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8)).Children(func() {
						ui.Text("确认清空全部历史记录？收藏夹不受影响。").Style(s.FontSize(12), s.Grow(1), s.TextColor(s.Palette.Danger))
						ui.Button("取消").OnClick(func() {
							a.libraryPanel.confirmClearHistory = false
							a.libraryPanel.syncSignals()
						})
						ui.PrimaryButton("确认清空").OnClick(func() {
							a.clearHistoryFromPanel()
						})
					})
				}, func() {
					ui.Row().Style(s.Width(s.Fill), s.Justify(s.End)).Children(func() {
						ui.Button("清空全部历史").OnClick(func() {
							a.libraryPanel.confirmClearHistory = true
							a.libraryPanel.syncSignals()
						})
					})
				})
				ui.Divider()
			})
			ui.Show(func() bool { return len(a.historyEntriesSignal().Get()) == 0 }, func() {
				ui.Text("暂无历史记录。").Style(s.TextColor(s.Palette.TextMuted))
			}, func() {
				ui.For(a.historyEntriesSignal(), func(entry library.HistoryEntry) string { return entry.URL }, func(entry library.HistoryEntry) {
					entryURL := entry.URL
					currentTitle := ui.NewMemo(func() string {
						for _, item := range a.historyEntriesSignal().Get() {
							if item.URL == entryURL {
								return item.Title
							}
						}
						return entry.Title
					})
					ui.Column().Key(entryURL).Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
						ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
							ui.ButtonBase().Label(currentTitle).Tooltip(entryURL).
								OnClick(func() { a.openLibraryEntry(entryURL) }).
								Style(s.Grow(1), s.MinWidth(0)).
								Children(func() {
									ui.Column().Style(s.Width(s.Fill), s.Gap(2)).Children(func() {
										ui.Text(currentTitle).Style(s.SingleLine(true))
										ui.Text(entryURL).Style(s.FontSize(12), s.SingleLine(true), s.TextColor(s.Palette.TextMuted))
									})
								})
							ui.Button("删除").Label(func() string { return "删除 " + currentTitle.Get() }).OnClick(func() {
								a.deleteHistoryFromPanel(entryURL)
							})
						})
						ui.Divider()
					})
				})
			})
		})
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
			a.libraryPanel.syncSignals()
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
			a.libraryPanel.syncSignals()
		})
	})
}
