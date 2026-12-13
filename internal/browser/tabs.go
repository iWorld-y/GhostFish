package browser

import (
	"context"
	"net/url"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// browserTab 保存一个页面及地址栏的运行期状态。
type browserTab struct {
	id                uint64
	view              *mygo.WebView
	title             string
	url               string
	input             string
	errorText         string
	editing           bool
	focused           bool
	pending           bool
	generation        uint64
	cancelNavigation  context.CancelFunc
	openedPage        bool
	loadingPage       bool
	startupLoading    bool
	loadingInput      string
	openingFirstPage  bool
	navCandidateURL   string
	navCandidateGen   uint64
	navCandidateValid bool
	navHistoryEpoch   uint64
	navPageTitle      string
	navTitleTracking  bool
	lastVisitID       uint64
	lastVisitURL      string
	authURL           string
	authSourceURL     string
	authLoading       bool
	authMainFrame     bool
	authPrepared      *preparedAuth
	authPrompt        *authPrompt

	signalsInit     bool
	titleSig        *ui.Signal[string]
	urlSig          *ui.Signal[string]
	inputSig        *ui.Signal[string]
	errorSig        *ui.Signal[string]
	showsAddressSig *ui.Signal[bool]
	bookmarkableSig *ui.Signal[bool]
	viewSig         *ui.Signal[*mygo.WebView]
	authPromptSig   *ui.Signal[*authPrompt]
}

func (t *browserTab) ensureSignals() {
	if t.signalsInit {
		return
	}
	t.signalsInit = true
	t.titleSig = ui.NewSignal(t.title)
	t.urlSig = ui.NewSignal(t.url)
	t.inputSig = ui.NewSignal(t.input)
	t.errorSig = ui.NewSignal(t.errorText)
	t.showsAddressSig = ui.NewSignal(t.showsAddress())
	t.bookmarkableSig = ui.NewSignal(t.bookmarkable())
	t.viewSig = ui.NewSignal(t.view)
	t.authPromptSig = ui.NewSignal(t.readyAuthPrompt())
}

// bookmarkable 报告标签页当前是否处于已打开网页、无认证阻塞且无错误的可收藏状态。
func (t *browserTab) bookmarkable() bool {
	return t.openedPage && t.authPrompt == nil && !t.authLoading && t.errorText == ""
}

func (t *browserTab) readyAuthPrompt() *authPrompt {
	if t.authPrompt != nil && t.authPrompt.ready {
		return t.authPrompt
	}
	return nil
}

func (t *browserTab) titleSignal() *ui.Signal[string] {
	t.ensureSignals()
	return t.titleSig
}

func (t *browserTab) urlSignal() *ui.Signal[string] {
	t.ensureSignals()
	return t.urlSig
}

func (t *browserTab) inputSignal() *ui.Signal[string] {
	t.ensureSignals()
	return t.inputSig
}

func (t *browserTab) errorSignal() *ui.Signal[string] {
	t.ensureSignals()
	return t.errorSig
}

func (t *browserTab) showsAddressSignal() *ui.Signal[bool] {
	t.ensureSignals()
	return t.showsAddressSig
}

func (t *browserTab) bookmarkableSignal() *ui.Signal[bool] {
	t.ensureSignals()
	return t.bookmarkableSig
}

func (t *browserTab) viewSignal() *ui.Signal[*mygo.WebView] {
	t.ensureSignals()
	return t.viewSig
}

func (t *browserTab) authPromptSignal() *ui.Signal[*authPrompt] {
	t.ensureSignals()
	return t.authPromptSig
}

func (t *browserTab) setTitle(title string) {
	t.title = title
	if t.signalsInit {
		t.titleSig.Set(title)
	}
}

func (t *browserTab) setInput(input string) {
	t.input = input
	if t.signalsInit {
		t.inputSig.Set(input)
	}
}

func (t *browserTab) setErrorText(errText string) {
	t.errorText = errText
	if t.signalsInit {
		t.errorSig.Set(errText)
	}
	t.syncBookmarkable()
}

func (t *browserTab) setView(view *mygo.WebView) {
	t.view = view
	if t.signalsInit {
		t.viewSig.Set(view)
	}
}

func (t *browserTab) syncShowsAddress() {
	if t.signalsInit {
		t.showsAddressSig.Set(t.showsAddress())
	}
}

func (t *browserTab) syncBookmarkable() {
	if t.signalsInit {
		t.bookmarkableSig.Set(t.bookmarkable())
	}
}

func (t *browserTab) syncAuthPrompt() {
	if t.signalsInit {
		t.authPromptSig.Set(t.readyAuthPrompt())
	}
	t.syncBookmarkable()
}

func (t *browserTab) syncURLSignal() {
	if t.signalsInit {
		t.urlSig.Set(t.url)
	}
}

// isReusableBlank 判断当前标签是否为空白、无草稿且无待处理导航，可供列表打开条目直接复用。
func (t *browserTab) isReusableBlank() bool {
	return !t.openedPage && !t.loadingPage && !t.pending && !t.startupLoading &&
		strings.TrimSpace(t.input) == "" && t.authPrompt == nil
}

// showsAddress 只为尚未打开网页的新标签显示地址栏。
func (t *browserTab) showsAddress() bool {
	return !t.openedPage && !t.startupLoading
}

// startPageLoad 记录网页加载和首次加载失败后可恢复的网址。
func (t *browserTab) startPageLoad(raw string, startup bool) {
	t.loadingPage = true
	t.loadingInput = raw
	t.openingFirstPage = !t.openedPage
	t.startupLoading = startup && t.openingFirstPage
	if t.openingFirstPage {
		t.setInput(raw)
		t.editing = true
		t.setErrorText("")
	}
	t.syncShowsAddress()
}

// commitPageLoad 在主文档提交时结束新标签的地址输入状态。
func (t *browserTab) commitPageLoad(raw string) bool {
	parsed, err := url.Parse(raw)
	if !t.loadingPage || err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return false
	}
	changed := t.showsAddress()
	t.startupLoading = false
	t.openedPage = true
	t.editing = false
	t.focused = false
	t.setErrorText("")
	t.updateURL(raw)
	t.syncShowsAddress()
	t.syncBookmarkable()
	return changed
}

// finishPageLoad 在页面载入完成后结束失败恢复阶段。
func (t *browserTab) finishPageLoad(raw string) bool {
	if !t.loadingPage {
		return false
	}
	changed := t.commitPageLoad(raw)
	if t.openedPage {
		t.loadingPage = false
		t.openingFirstPage = false
	}
	t.syncShowsAddress()
	return changed
}

// cancelPageLoad 停止记录被新输入取代的网页加载。
func (t *browserTab) cancelPageLoad() bool {
	if !t.loadingPage {
		return false
	}
	t.loadingPage = false
	t.startupLoading = false
	t.syncShowsAddress()
	return true
}

// failPageLoad 只处理当前网页视图的失败，并在首次失败时恢复输入。
func (t *browserTab) failPageLoad(source *mygo.WebView, message string) bool {
	if source != t.view || !t.loadingPage {
		return false
	}
	t.loadingPage = false
	t.startupLoading = false
	if !t.openingFirstPage {
		t.syncShowsAddress()
		return false
	}
	t.openedPage = false
	t.openingFirstPage = false
	t.setInput(t.loadingInput)
	t.editing = true
	t.setErrorText(message)
	t.syncShowsAddress()
	t.syncBookmarkable()
	return true
}

// effectivePageTitle 返回当前文档的真实标题；若导航后尚未收到新页面标题，返回空串避免沿用上一页标题。
func (t *browserTab) effectivePageTitle() string {
	if t.navTitleTracking {
		return t.navPageTitle
	}
	return t.title
}

// beginNavigation 使同一标签页中更早的异步导航结果和待记录候选失效。
func (t *browserTab) beginNavigation() uint64 {
	if t.cancelNavigation != nil {
		t.cancelNavigation()
		t.cancelNavigation = nil
	}
	t.navCandidateValid = false
	t.navCandidateURL = ""
	t.navHistoryEpoch = 0
	t.navPageTitle = ""
	t.navTitleTracking = false
	t.lastVisitID = 0
	t.lastVisitURL = ""
	t.generation++
	return t.generation
}

// updateURL 同步实际网址，同时保留尚未提交的输入。
func (t *browserTab) updateURL(raw string) bool {
	if raw == "about:blank" {
		raw = ""
	}
	changed := t.url != raw
	previousInput := t.input
	t.url = raw
	if !t.editing && !t.pending && !t.loadingPage {
		t.setInput(raw)
	}
	if changed {
		t.syncURLSignal()
	}
	return changed || t.input != previousInput
}

// setFocused 更新地址栏焦点；新标签失焦时保留输入和错误。
func (t *browserTab) setFocused(focused bool) bool {
	blurred := t.focused && !focused
	if blurred && t.openedPage {
		t.editing = false
		t.setErrorText("")
		if !t.pending {
			t.setInput(t.url)
		}
	}
	t.focused = focused
	return blurred
}

// pageWillNavigate 使页面发起的新导航取代等待中的地址栏请求。
func (t *browserTab) pageWillNavigate(userInitiated bool) {
	t.beginNavigation()
	t.pending = false
	if t.openedPage {
		t.loadingPage = false
		t.openingFirstPage = false
	}
	if userInitiated {
		t.setFocused(false)
	}
}

// observeURL 同步网页变化，并取消被同文档导航取代的请求。
func (t *browserTab) observeURL(raw string) bool {
	if raw == "about:blank" {
		raw = ""
	}
	if t.pending && raw != t.url {
		t.beginNavigation()
		t.pending = false
	}
	return t.updateURL(raw)
}

// tabSet 管理标签顺序和当前标签；方法均由主线程调用。
type tabSet struct {
	items  []*browserTab
	active *browserTab
	nextID uint64

	itemsSig  *ui.Signal[[]*browserTab]
	activeSig *ui.Signal[*browserTab]
}

func (s *tabSet) ensureSignals() {
	if s.itemsSig == nil {
		s.itemsSig = ui.NewSignalFunc(slices.Clone(s.items), nil)
	}
	if s.activeSig == nil {
		s.activeSig = ui.NewSignal(s.active)
	}
}

func (s *tabSet) itemsSignal() *ui.Signal[[]*browserTab] {
	s.ensureSignals()
	return s.itemsSig
}

func (s *tabSet) activeSignal() *ui.Signal[*browserTab] {
	s.ensureSignals()
	return s.activeSig
}

func (s *tabSet) syncItems() {
	if s.itemsSig != nil {
		s.itemsSig.Set(slices.Clone(s.items))
	}
}

func (s *tabSet) syncActive() {
	if s.activeSig != nil {
		s.activeSig.Set(s.active)
	}
}

// add 添加一个标签并将其设为当前标签。
func (s *tabSet) add(view *mygo.WebView) *browserTab {
	s.nextID++
	tab := &browserTab{id: s.nextID, view: view, title: "新标签页"}
	s.items = append(s.items, tab)
	s.active = tab
	s.syncItems()
	s.syncActive()
	return tab
}

// selectTab 选中已有标签，并返回该标签是否存在。
func (s *tabSet) selectTab(tab *browserTab) bool {
	for _, item := range s.items {
		if item == tab {
			s.active = tab
			s.syncActive()
			return true
		}
	}
	return false
}

// remove 删除已有标签，返回是否删除及是否删除了最后一个标签。
func (s *tabSet) remove(tab *browserTab) (bool, bool) {
	for i, item := range s.items {
		if item != tab {
			continue
		}
		tab.beginNavigation()
		s.items = append(s.items[:i], s.items[i+1:]...)
		if len(s.items) == 0 {
			s.active = nil
			s.syncItems()
			s.syncActive()
			return true, true
		}
		if s.active == tab {
			if i >= len(s.items) {
				i = len(s.items) - 1
			}
			s.active = s.items[i]
		}
		s.syncItems()
		s.syncActive()
		return true, false
	}
	return false, false
}

// reset 清空全部标签页并同步信号。
func (s *tabSet) reset() {
	s.items = nil
	s.active = nil
	s.syncItems()
	s.syncActive()
}

// accepts 判断异步结果是否仍属于一个存在的标签页及其当前导航。
func (s *tabSet) accepts(tab *browserTab, generation uint64) bool {
	for _, item := range s.items {
		if item == tab {
			return tab.generation == generation
		}
	}
	return false
}
