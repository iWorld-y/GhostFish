package browser

import (
	"fmt"
	"os"
	"runtime"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// View 绘制标签栏、地址栏和当前标签页的网页；锁定期间禁止渲染任何标签、表单或 WebView。
func (a *Browser) View() {
	a.ensureSignals()
	ui.Show(a.lockedSignal(), func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background))
	}, func() {
		ui.Show(func() bool { return a.tabs.activeSignal().Get() != nil }, func() {
			ui.Column().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.Background(s.Palette.Background),
				s.Align(s.Stretch),
			).Children(func() {
				a.tabBar()
				if runtime.GOOS == "darwin" {
					a.starNoticeBar()
				}
				ui.DynamicOn(a.tabs.activeSignal().Get, func(tab *browserTab) {
					if tab == nil {
						return
					}
					tab.ensureSignals()
					ui.Show(tab.showsAddressSignal(), func() {
						a.addressBar(tab)
					})
					ui.DynamicOn(tab.authPromptSignal().Get, func(p *authPrompt) {
						if p != nil {
							a.authDialog(p)
							return
						}
						ui.DynamicOn(tab.viewSignal().Get, func(v *mygo.WebView) {
							ui.WebView(v).Style(s.Grow(1))
						})
					})
				})
			})
			if runtime.GOOS == "darwin" {
				a.libraryPanelView()
			}
		})
	})
}

// tabBar 为平台窗口按钮留出空间，并绘制可滚动的标签页。
func (a *Browser) tabBar() {
	if runtime.GOOS == "darwin" {
		a.macTabBar()
		return
	}
	a.ensureSignals()
	bar := ui.Current().TitleBar()
	barHeight := func() float32 { return max(bar.Get().Height, 36) }

	ui.Row().Draw(func(p *ui.Painter, r ui.Rect) {
		p.Fill(ui.Rect{X: r.X, Y: r.Y + r.H - 1, W: r.W, H: 1}, s.Palette.Border, 0)
	}).Style(
		s.Height(barHeight),
		s.Padding(func() s.Edges {
			b := bar.Get()
			return s.Pad(0, b.Right+8, 0, b.Left+8)
		}),
		s.Gap(4),
		s.Align(s.End),
	).Children(func() {
		ui.ScrollView().Style(
			s.Direction(s.Horizontal),
			s.Overflow(s.ScrollX),
			s.Shrink(1),
			s.MinWidth(0),
			s.Height(barHeight),
			s.Align(s.End),
		).Children(func() {
			ui.For(a.tabs.itemsSignal(), func(item *browserTab) uint64 { return item.id }, func(item *browserTab) {
				item.ensureSignals()
				isActive := func() bool { return a.tabs.activeSignal().Get() == item }
				showDivider := func() bool {
					active := a.tabs.activeSignal().Get()
					if item == active {
						return false
					}
					items := a.tabs.itemsSignal().Get()
					for i, it := range items {
						if it == item {
							return i == 0 || items[i-1] != active
						}
					}
					return false
				}

				ui.Row().Style(s.Align(s.End), s.Gap(4)).Children(func() {
					ui.Show(showDivider, func() {
						ui.Box().Style(s.Width(1), s.Height(20), s.Margin(0, 0, 8, 0), s.Background(s.Palette.Border))
					})
					row := ui.Row().Key(item.id).Style(
						s.Height(func() float32 { return barHeight() - 4 }),
						s.Align(s.Center),
						s.Dynamic(func() s.Attr {
							if isActive() {
								return s.Of(
									s.Background(s.Palette.Background),
									s.BorderWidth(1, 1, 0, 1),
									s.BorderColor(s.Palette.Border),
									s.Radius(8, 8, 0, 0),
								)
							}
							return s.Attr{}
						}),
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
						ui.ButtonBase().Role(ui.RoleTab).Selected(isActive).Label(item.titleSignal()).Tooltip(item.titleSignal()).
							OnClick(func() { a.selectTab(item) }).
							Style(
								s.Padding(0, 12),
								s.Height(func() float32 { return barHeight() - 6 }),
								s.MaxWidth(160),
								s.Background(s.Palette.Background),
								s.Checked(s.Background(s.Palette.Background)),
							).
							Children(func() {
								ui.Text(item.titleSignal()).Style(s.SingleLine(true), s.TextColor(s.Palette.Text))
							})
						ui.Show(isActive, func() {
							ui.ButtonBase().Label("关闭标签页").OnClick(func() { a.closeTab(item) }).
								Style(s.Width(28), s.Height(func() float32 { return barHeight() - 6 })).
								Children(func() { ui.Text("×") })
						})
					})
				})
			})
		})
		ui.ButtonBase().Label("新建标签页").OnClick(func() {
			if _, err := a.createTab(); err != nil {
				fmt.Fprintf(os.Stderr, "ghostfish: 创建标签页失败：%v\n", err)
			}
		}).Style(s.Width(32), s.Height(func() float32 { return barHeight() - 4 })).Children(func() { ui.Text("+") })
		ui.Box().DragWindow().Style(s.Grow(1), s.MinWidth(32), s.Height(barHeight))
	})
}

// addressBar 绘制并管理当前标签页的地址输入。
func (a *Browser) addressBar(tab *browserTab) {
	a.ensureSignals()
	tab.ensureSignals()
	ui.Row().Style(s.Padding(4, 8), s.Gap(8), s.Align(s.Center)).Children(func() {
		input := ui.TextInput(tab.inputSignal()).
			Placeholder("输入网址").
			OnSubmit(func() { a.submitAddress(tab) }).
			OnChange(func() {
				tab.input = tab.inputSignal().Peek()
				tab.editing = true
				tab.setErrorText("")
			})
		el := input.Key(tab.id).Label("地址栏").
			OnFocus(func(focused bool) {
				tab.setFocused(focused)
			}).
			Style(s.Grow(1))
		if a.focusAddress {
			el.AutoFocus()
			a.focusAddress = false
			tab.focused = true
		}
		mounted := false
		ui.Watch(a.focusAddressSeqSignal().Get, func(seq, prev uint64) {
			if !mounted {
				mounted = true
				return
			}
			if seq != 0 && seq != prev && a.tabs.active == tab && tab.showsAddress() {
				a.focusAddress = false
				el.Focus()
			}
		})
	})
	ui.Show(func() bool { return tab.errorSignal().Get() != "" }, func() {
		ui.Text(tab.errorSignal()).Style(s.Padding(0, 8, 4))
	})
}
