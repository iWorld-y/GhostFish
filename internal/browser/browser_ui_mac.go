package browser

import (
	"fmt"
	"os"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var addTabIcon = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"/></svg>`))
var settingsIcon = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round"><circle cx="12" cy="12" r="3"/><path d="M12 2.75v2.1m0 14.3v2.1M2.75 12h2.1m14.3 0h2.1M5.46 5.46l1.49 1.49m10.1 10.1 1.49 1.49m0-13.08-1.49 1.49M6.95 17.05l-1.49 1.49"/><circle cx="12" cy="12" r="7.15"/></svg>`))
var starOutlineIcon = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3.5l2.6 5.3 5.9.85-4.25 4.15 1 5.85L12 16.9l-5.25 2.75 1-5.85L3.5 9.65l5.9-.85L12 3.5z"/></svg>`))
var starFilledIcon = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" fill="currentColor" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M12 3.5l2.6 5.3 5.9.85-4.25 4.15 1 5.85L12 16.9l-5.25 2.75 1-5.85L3.5 9.65l5.9-.85L12 3.5z"/></svg>`))
var libraryIcon = ui.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M4.5 6.5h15M4.5 12h15M4.5 17.5h10"/></svg>`))

// macTabBar 根据设计稿绘制完整高度的标签、按启用状态显示的历史与收藏入口以及右侧设置入口。
func (a *Browser) macTabBar() {
	a.ensureSignals()
	bar := ui.Current().TitleBar()
	height := func() float32 { return max(bar.Get().Height, 36) }

	ui.Row().Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - 1, W: r.W, H: 1}, s.Palette.Border, 0)
	}).Style(
		s.Height(height),
		s.Padding(func() s.Edges {
			b := bar.Get()
			return s.Pad(0, b.Right+8, 0, b.Left+8)
		}),
		s.Align(s.Center),
	).Children(func() {
		ui.ScrollView().Style(
			s.Direction(s.Horizontal),
			s.Overflow(s.ScrollX),
			s.Shrink(1),
			s.MinWidth(0),
			s.Height(height),
			s.Align(s.Center),
		).Children(func() {
			ui.For(a.tabs.itemsSignal(), func(item *browserTab) uint64 { return item.id }, func(item *browserTab) {
				item.ensureSignals()
				isActive := func() bool { return a.tabs.activeSignal().Get() == item }

				// 当前标签用直角背景和两侧竖线，其他标签只用竖线分隔；悬停覆盖整个标签区域。
				row := ui.Row().Key(item.id).Style(
					s.Height(height),
					s.Align(s.Center),
					s.Dynamic(func() s.Attr {
						active := a.tabs.activeSignal().Get()
						if item == active {
							return s.Of(
								s.Background(s.Palette.Background),
								s.BorderWidth(0, 1, 0, 1),
								s.BorderColor(s.Palette.Border),
							)
						}
						items := a.tabs.itemsSignal().Get()
						for i, it := range items {
							if it == item {
								if i+1 >= len(items) || items[i+1] != active {
									return s.Of(
										s.BorderWidth(0, 1, 0, 0),
										s.BorderColor(s.Palette.Border),
									)
								}
								break
							}
						}
						return s.Attr{}
					}),
					s.Hover(s.Background(s.Palette.SurfaceHover)),
				)
				ui.Watch(func() uint64 {
					seq := a.revealActiveSeqSignal().Get()
					if a.tabs.activeSignal().Get() != item {
						return 0
					}
					return seq
				}, func(seq, prev uint64) {
					if seq != 0 && seq != prev {
						a.revealActiveTab = false
						row.ScrollIntoView(ui.ScrollIntoViewOptions{})
					}
				})
				row.Children(func() {
					// 背景显式设为透明并覆盖 Selected 默认强调色，使外层 row 的直角背景和悬停反馈覆盖整个标签。
					ui.ButtonBase().Role(ui.RoleTab).Selected(isActive).Label(item.titleSignal()).Tooltip(item.titleSignal()).
						OnClick(func() { a.selectTab(item) }).
						Style(
							s.Padding(0, 12),
							s.Height(func() float32 { return height() - 6 }),
							s.MaxWidth(160),
							s.Background(s.Transparent),
							s.Checked(s.Background(s.Transparent)),
						).
						Children(func() {
							ui.Text(item.titleSignal()).Style(s.SingleLine(true), s.TextColor(s.Palette.Text))
						})
					ui.Show(isActive, func() {
						ui.ButtonBase().Label("关闭标签页").OnClick(func() { a.closeTab(item) }).
							Style(
								s.Width(28),
								s.Height(func() float32 { return height() - 6 }),
								s.Align(s.Center),
								s.Justify(s.Center),
							).
							Children(func() { ui.Text("×").Style(s.FontSize(18)) })
					})
				})
			})
		})
		ui.ButtonBase().Label("新建标签页").OnClick(func() {
			if _, err := a.createTab(); err != nil {
				fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", err)
			}
		}).Style(
			s.Width(32),
			s.Height(height),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
		).Children(func() { ui.Icon(addTabIcon).Style(s.Width(18), s.Height(18)) })

		ui.Box().DragWindow().Style(s.Grow(1), s.MinWidth(32), s.Height(height))

		ui.Show(func() bool { return !a.lockedSignal().Get() && a.bookmarksEnabledSignal().Get() }, func() {
			bookmarked := ui.NewMemo(func() bool {
				_ = a.libraryVersionSignal().Get()
				if a.lockedSignal().Get() || !a.bookmarksEnabledSignal().Get() {
					return false
				}
				tab := a.tabs.activeSignal().Get()
				if tab == nil {
					return false
				}
				tab.ensureSignals()
				if !tab.bookmarkableSignal().Get() {
					return false
				}
				rawURL := tab.urlSignal().Get()
				if rawURL == "" {
					rawURL = a.currentTabURL()
				}
				return a.library != nil && a.library.IsBookmarked(rawURL)
			})
			ui.ButtonBase().Label("收藏").Tooltip(func() string {
				if bookmarked.Get() {
					return "已收藏，点击取消收藏"
				}
				return "收藏当前网页"
			}).OnClick(a.toggleCurrentTabBookmark).Style(
				s.Width(32),
				s.Height(height),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
			).Children(func() {
				ui.Icon(func() *ui.SVG {
					if bookmarked.Get() {
						return starFilledIcon
					}
					return starOutlineIcon
				}).Style(
					s.Width(18),
					s.Height(18),
					s.Dynamic(func() s.Attr {
						if bookmarked.Get() {
							return s.TextColor(s.Palette.Accent)
						}
						return s.Attr{}
					}),
				)
			})
		})

		ui.Show(func() bool {
			return !a.lockedSignal().Get() && (a.historyEnabledSignal().Get() || a.bookmarksEnabledSignal().Get())
		}, func() {
			ui.ButtonBase().Label("历史与收藏").Tooltip("历史记录与收藏夹").OnClick(a.toggleLibraryPanel).Style(
				s.Width(32),
				s.Height(height),
				s.Align(s.Center),
				s.Justify(s.Center),
				s.Hover(s.Background(s.Palette.SurfaceHover)),
			).Children(func() { ui.Icon(libraryIcon).Style(s.Width(18), s.Height(18)) })
		})

		ui.ButtonBase().Label("设置").Tooltip("设置").OnClick(a.openSettings).Style(
			s.Width(36),
			s.Height(height),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Hover(s.Background(s.Palette.SurfaceHover)),
		).Children(func() { ui.Icon(settingsIcon).Style(s.Width(18), s.Height(18)) })
	})
}
