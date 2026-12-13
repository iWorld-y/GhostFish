package browser

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// authDialog 显示站点保护空间，并用遮挡输入接收密码。
func (a *Browser) authDialog(p *authPrompt) {
	p.ensureSignals()
	ui.ScrollView().Key(p).Style(s.Grow(1)).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill),
			s.Padding(20),
			s.Gap(12),
			s.Background(s.Palette.Background),
		).Children(func() {
			ui.Text("网站需要身份验证").Style(s.FontSize(18), s.FontWeight(s.Bold))
			ui.Text("主机：" + authHostLabel(p))
			if p.need.Realm != "" {
				realm := []rune(p.need.Realm)
				if len(realm) > 100 {
					realm = append(realm[:100], '…')
				}
				ui.Text("认证范围：" + string(realm))
			}
			ui.TextInput(p.usernameSignal()).
				Placeholder("用户名").
				OnChange(func() {
					p.username = p.usernameSignal().Peek()
				}).
				Key("username").
				Label("用户名").
				Disabled(p.busySignal())
			ui.TextInput(p.passwordSignal()).
				Placeholder("密码").
				Password(true).
				OnSubmit(func() { a.submitAuth(p) }).
				OnChange(func() {
					p.password = p.passwordSignal().Peek()
				}).
				Key("password").
				Label("密码").
				Disabled(p.busySignal())
			ui.Show(func() bool { return p.errorSignal().Get() != "" }, func() {
				ui.Text(p.errorSignal()).Style(s.TextColor(s.Palette.Danger))
			}, func() {
				ui.Show(p.busySignal(), func() {
					ui.Text("正在验证…").Style(s.TextColor(s.Palette.TextMuted))
				})
			})
			ui.Row().Style(s.Width(s.Fill), s.Justify(s.End), s.Gap(8)).Children(func() {
				ui.Button("取消").OnClick(func() { a.cancelTabAuth(p.tab) })
				ui.PrimaryButton("登录").Disabled(p.busySignal()).OnClick(func() { a.submitAuth(p) })
			})
		})
	})
}
