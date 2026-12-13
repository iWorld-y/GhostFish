// Package settings 管理设置草稿、快捷键录入和设置界面。
package settings

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	cfg "ghostfish/internal/config"
)

// ErrClearConfirmationRequired 表示关闭历史或收藏前需要用户明确确认清空。
var ErrClearConfirmationRequired = errors.New("需要确认清空后保存")

// Tab 表示设置模态窗口当前选中的标签页。
type Tab int

const (
	TabGeneral Tab = iota
	TabPrivacy
)

// AppLockOperation 描述设置保存时对应用锁执行的动作。
type AppLockOperation int

const (
	AppLockNoChange AppLockOperation = iota
	AppLockEnable
	AppLockChangePassword
	AppLockDisable
)

// AppLockChange 传递设置界面校验后的应用锁操作，仅在内存中短暂使用。
type AppLockChange struct {
	Operation   AppLockOperation
	OldPassword string
	NewPassword string
}

// Host 提供设置界面需要的桌面操作；窗口状态由桌面组件持有。
type Host interface {
	CurrentSettings() cfg.Settings
	SetSettingsOpen(bool)
	SuspendShortcuts() [4]bool
	ResumeShortcuts([4]bool)
	ShortcutAvailable(int) bool
	RestoreError() string
	ApplySettings(cfg.Settings) error
}

// AppLockHost 是支持应用锁密码校验与密钥切换的宿主扩展接口。
type AppLockHost interface {
	ApplySettingsWithLock(cfg.Settings, AppLockChange) error
}

// AsyncAppLockHost 支持在后台线程执行 Argon2id 和钥匙串读写，并通过主线程回调通知界面。
type AsyncAppLockHost interface {
	ApplySettingsAsync(cfg.Settings, AppLockChange, func(error))
	InvalidateWindow()
}

// LibraryStatusHost 提供历史与收藏的待清理状态和手动重试入口。
type LibraryStatusHost interface {
	PendingLibraryCleanup() (historyPending, bookmarksPending bool)
	RetryLibraryCleanup() error
}

// Controller 持有可丢弃的编辑草稿；Draft、Min、Max 是界面输入，保存成功后才生效。
type Controller struct {
	host                     Host
	Draft                    cfg.Settings
	Min, Max                 string
	AppLockOldPassword       string
	AppLockNewPassword       string
	AppLockConfirmPassword   string
	originalAppLockEnabled   bool
	originalHistoryEnabled   bool
	originalBookmarksEnabled bool
	changingPassword         bool
	confirmingClear          bool
	clearConfirmed           bool
	saving                   bool
	saveSeq                  uint64
	open, modalOpen, focus   bool
	activeTab                Tab
	errorText                string
	recording                int
	recordingFocus           bool
	suspendedKeys            [4]bool
}

// New 连接桌面操作，不打开设置界面。
func New(host Host) *Controller { return &Controller{host: host, recording: -1} }

// Open 从生效配置重新建立草稿。
func (a *Controller) Open() {
	a.Draft = a.host.CurrentSettings()
	a.Draft.QuickLockShortcut = a.Draft.EffectiveQuickLockShortcut()
	a.originalAppLockEnabled = a.Draft.AppLockEnabled
	a.originalHistoryEnabled = a.Draft.HistoryEnabled
	a.originalBookmarksEnabled = a.Draft.BookmarksEnabled
	a.ClearSensitive()
	a.confirmingClear = false
	a.clearConfirmed = false
	a.saving = false
	a.saveSeq++
	a.Min, a.Max = strconv.Itoa(a.Draft.MinOpacity), strconv.Itoa(a.Draft.MaxOpacity)
	a.activeTab = TabGeneral
	a.errorText = ""
	a.focus = true
	a.recording = -1
	a.open, a.modalOpen = true, true
	a.host.SetSettingsOpen(true)
}

// ActiveTab 返回当前选中的设置标签页。
func (a *Controller) ActiveTab() Tab { return a.activeTab }

// SelectTab 切换设置标签页；若正在录入快捷键则先结束录入并恢复原注册，保留两页草稿且不触发保存或清空。
func (a *Controller) SelectTab(tab Tab) {
	if a.saving || tab == a.activeTab {
		return
	}
	if a.recording >= 0 {
		a.EndRecording()
	}
	a.activeTab = tab
}

// IsOpen 返回设置界面当前是否处于打开状态。
func (a *Controller) IsOpen() bool { return a.open }

// Saving 返回当前是否正在后台执行密钥派生或保存。
func (a *Controller) Saving() bool { return a.saving }

// ConfirmingClear 返回当前是否正在等待用户确认清空历史或收藏。
func (a *Controller) ConfirmingClear() bool { return a.confirmingClear }

// ClearTargets 返回本次保存将被永久清空的类别名称。
func (a *Controller) ClearTargets() []string {
	var targets []string
	if a.originalHistoryEnabled && !a.Draft.HistoryEnabled {
		targets = append(targets, "历史记录")
	}
	if a.originalBookmarksEnabled && !a.Draft.BookmarksEnabled {
		targets = append(targets, "收藏夹")
	}
	return targets
}

// CancelClearConfirmation 放弃清空确认，留在设置草稿中且不删除任何数据。
func (a *Controller) CancelClearConfirmation() {
	if a.saving {
		return
	}
	a.confirmingClear = false
	a.clearConfirmed = false
	a.errorText = ""
}

// ConfirmClearAndSave 在用户明确确认清空所列类别后同步完成保存（主要供测试使用）。
func (a *Controller) ConfirmClearAndSave() error {
	a.clearConfirmed = true
	err := a.Save()
	if err != nil {
		a.clearConfirmed = false
		if !errors.Is(err, ErrClearConfirmationRequired) {
			a.confirmingClear = false
		}
	}
	return err
}

// StartConfirmClearAndSave 在用户明确确认清空后以异步方式提交保存，避免阻塞 UI 主线程。
func (a *Controller) StartConfirmClearAndSave() {
	if a.saving {
		return
	}
	a.clearConfirmed = true
	a.StartSave()
}

// RetryPendingCleanup 重试之前失败或中断的历史/收藏清理任务。
func (a *Controller) RetryPendingCleanup() error {
	if a.saving {
		return nil
	}
	lh, ok := a.host.(LibraryStatusHost)
	if !ok {
		return nil
	}
	if err := lh.RetryLibraryCleanup(); err != nil {
		a.errorText = err.Error()
		return err
	}
	cur := a.host.CurrentSettings()
	a.originalHistoryEnabled = cur.HistoryEnabled
	a.originalBookmarksEnabled = cur.BookmarksEnabled
	a.errorText = ""
	return nil
}

func (a *Controller) pendingCleanup() (bool, bool) {
	if lh, ok := a.host.(LibraryStatusHost); ok {
		return lh.PendingLibraryCleanup()
	}
	return false, false
}

// ClearSensitive 立即清除界面中暂存的敏感密码输入。
func (a *Controller) ClearSensitive() {
	a.AppLockOldPassword = ""
	a.AppLockNewPassword = ""
	a.AppLockConfirmPassword = ""
	a.changingPassword = false
}

// StartChangePassword 展开修改独立密码输入区域。
func (a *Controller) StartChangePassword() {
	if a.saving {
		return
	}
	a.ClearSensitive()
	a.changingPassword = true
	a.errorText = ""
}

// CancelChangePassword 收起修改密码区域并清空已输入密码。
func (a *Controller) CancelChangePassword() {
	if a.saving {
		return
	}
	a.ClearSensitive()
	a.errorText = ""
}

// ChangingPassword 返回当前是否处于修改应用锁密码子表单。
func (a *Controller) ChangingPassword() bool { return a.changingPassword }

// BeginRecording 释放原快捷键并开始录入指定动作。
func (a *Controller) BeginRecording(index int) {
	if a.saving {
		return
	}
	if a.recording >= 0 {
		a.EndRecording()
	}
	a.errorText = ""
	a.recording, a.recordingFocus = index, true
	a.suspendedKeys = a.host.SuspendShortcuts()
}

// EndRecording 结束录入并恢复原快捷键。
func (a *Controller) EndRecording() {
	if a.recording < 0 {
		return
	}
	a.recording = -1
	a.host.ResumeShortcuts(a.suspendedKeys)
}

// Close 丢弃草稿、清空敏感输入，并恢复窗口操作状态。
func (a *Controller) Close() {
	if a.recording >= 0 {
		a.EndRecording()
	}
	a.ClearSensitive()
	a.confirmingClear = false
	a.clearConfirmed = false
	a.saving = false
	a.saveSeq++
	a.open, a.modalOpen = false, false
	a.host.SetSettingsOpen(false)
}

func (a *Controller) prepareSave() (cfg.Settings, AppLockChange, error) {
	if a.recording >= 0 {
		if a.recording == cfg.ShortcutQuickLock {
			a.activeTab = TabPrivacy
		} else {
			a.activeTab = TabGeneral
		}
		return cfg.Settings{}, AppLockChange{}, fmt.Errorf("请先完成或取消快捷键录入")
	}
	low, lowErr := strconv.Atoi(strings.TrimSpace(a.Min))
	high, highErr := strconv.Atoi(strings.TrimSpace(a.Max))
	if lowErr != nil || highErr != nil {
		a.activeTab = TabGeneral
		return cfg.Settings{}, AppLockChange{}, fmt.Errorf("请输入 0%% 至 100%% 的整数，且下限不能大于上限")
	}
	draft := a.Draft
	draft.MinOpacity, draft.MaxOpacity = low, high
	draft.QuickLockShortcut = draft.EffectiveQuickLockShortcut()

	// 先完成全部字段与应用锁密码校验，再进入清空确认，避免其他字段无效时误导或删除数据。
	lockChange, err := a.buildAppLockChange(draft)
	if err != nil {
		a.activeTab = TabPrivacy
		return cfg.Settings{}, AppLockChange{}, err
	}
	if err := cfg.ValidateSettings(draft); err != nil {
		if tab, ok := tabForError(err); ok {
			a.activeTab = tab
		}
		return cfg.Settings{}, AppLockChange{}, err
	}
	pendingHist, pendingBook := a.pendingCleanup()
	if draft.HistoryEnabled && pendingHist {
		a.activeTab = TabPrivacy
		return cfg.Settings{}, AppLockChange{}, fmt.Errorf("历史记录上次清空尚未完成，请先重试清理后再开启")
	}
	if draft.BookmarksEnabled && pendingBook {
		a.activeTab = TabPrivacy
		return cfg.Settings{}, AppLockChange{}, fmt.Errorf("收藏夹上次清空尚未完成，请先重试清理后再开启")
	}

	// 若用户取消勾选了原本开启的历史或收藏，必须先明确确认清空范围。
	if len(a.ClearTargets()) > 0 && !a.clearConfirmed {
		a.confirmingClear = true
		return cfg.Settings{}, AppLockChange{}, ErrClearConfirmationRequired
	}
	return draft, lockChange, nil
}

// StartSave 由界面按钮触发：校验通过后在后台执行 Argon2id 和钥匙串读写，回调在主线程更新界面。
func (a *Controller) StartSave() {
	if a.saving {
		return
	}
	draft, lockChange, err := a.prepareSave()
	if err != nil {
		a.clearConfirmed = false
		if errors.Is(err, ErrClearConfirmationRequired) {
			a.errorText = ""
		} else {
			a.confirmingClear = false
			a.errorText = err.Error()
		}
		return
	}
	if asyncHost, ok := a.host.(AsyncAppLockHost); ok {
		a.saving = true
		a.errorText = ""
		a.saveSeq++
		seq := a.saveSeq
		asyncHost.InvalidateWindow()
		asyncHost.ApplySettingsAsync(draft, lockChange, func(applyErr error) {
			// 如果保存途中窗口被关闭或应用锁已触发锁定，丢弃过期的界面回调。
			if !a.open || a.saveSeq != seq {
				return
			}
			a.saving = false
			a.finishSaveResult(applyErr)
			asyncHost.InvalidateWindow()
		})
		return
	}
	a.finishSaveResult(a.applySync(draft, lockChange))
}

// Save 校验草稿并同步交给桌面组件应用，失败时保留编辑内容。
func (a *Controller) Save() error {
	if a.saving {
		return fmt.Errorf("正在保存设置，请稍候")
	}
	draft, lockChange, err := a.prepareSave()
	if err != nil {
		return err
	}
	applyErr := a.applySync(draft, lockChange)
	a.finishSaveResult(applyErr)
	return applyErr
}

func (a *Controller) applySync(draft cfg.Settings, lockChange AppLockChange) error {
	if lockHost, ok := a.host.(AppLockHost); ok {
		return lockHost.ApplySettingsWithLock(draft, lockChange)
	}
	if lockChange.Operation != AppLockNoChange {
		return fmt.Errorf("当前环境不支持修改应用锁")
	}
	return a.host.ApplySettings(draft)
}

func (a *Controller) finishSaveResult(err error) {
	if err != nil {
		a.confirmingClear = false
		a.clearConfirmed = false
		a.errorText = err.Error()
		// 同步当前生效开关状态：若部分类别已进入待清理或已完成关闭，界面状态必须与实际保持一致。
		cur := a.host.CurrentSettings()
		a.originalAppLockEnabled = cur.AppLockEnabled
		a.originalHistoryEnabled = cur.HistoryEnabled
		a.originalBookmarksEnabled = cur.BookmarksEnabled
		ph, pb := a.pendingCleanup()
		if ph {
			a.Draft.HistoryEnabled = false
		}
		if pb {
			a.Draft.BookmarksEnabled = false
		}
		if ph || pb {
			a.activeTab = TabPrivacy
		} else if tab, ok := tabForError(err); ok {
			a.activeTab = tab
		}
		return
	}
	a.Close()
}

func tabForError(err error) (Tab, bool) {
	if err == nil {
		return TabGeneral, false
	}
	msg := err.Error()
	for _, kw := range []string{
		cfg.QuickLockShortcutLabel,
		"应用锁",
		"独立密码",
		"原密码",
		"新密码",
		"密码",
		"钥匙串",
		"历史记录",
		"收藏夹",
		"清理",
	} {
		if strings.Contains(msg, kw) {
			return TabPrivacy, true
		}
	}
	for _, label := range cfg.ShortcutLabels {
		if strings.Contains(msg, label) {
			return TabGeneral, true
		}
	}
	for _, kw := range []string{"0% 至 100%", "不透明度", "窗口拖动"} {
		if strings.Contains(msg, kw) {
			return TabGeneral, true
		}
	}
	return TabGeneral, false
}

func (a *Controller) buildAppLockChange(draft cfg.Settings) (AppLockChange, error) {
	switch {
	case !a.originalAppLockEnabled && draft.AppLockEnabled:
		if a.AppLockNewPassword == "" {
			return AppLockChange{}, fmt.Errorf("开启应用锁前请输入非空独立密码")
		}
		if a.AppLockNewPassword != a.AppLockConfirmPassword {
			return AppLockChange{}, fmt.Errorf("两次输入的独立密码不一致")
		}
		return AppLockChange{
			Operation:   AppLockEnable,
			NewPassword: a.AppLockNewPassword,
		}, nil
	case a.originalAppLockEnabled && !draft.AppLockEnabled:
		if a.AppLockOldPassword == "" {
			return AppLockChange{}, fmt.Errorf("关闭应用锁前请输入原密码")
		}
		return AppLockChange{
			Operation:   AppLockDisable,
			OldPassword: a.AppLockOldPassword,
		}, nil
	case a.originalAppLockEnabled && draft.AppLockEnabled && a.changingPassword:
		if a.AppLockOldPassword == "" {
			return AppLockChange{}, fmt.Errorf("修改密码前请输入原密码")
		}
		if a.AppLockNewPassword == "" {
			return AppLockChange{}, fmt.Errorf("请输入非空新密码")
		}
		if a.AppLockNewPassword != a.AppLockConfirmPassword {
			return AppLockChange{}, fmt.Errorf("两次输入的新密码不一致")
		}
		return AppLockChange{
			Operation:   AppLockChangePassword,
			OldPassword: a.AppLockOldPassword,
			NewPassword: a.AppLockNewPassword,
		}, nil
	default:
		return AppLockChange{}, nil
	}
}

// Recording 返回正在录入的动作，-1 表示没有录入。
func (a *Controller) Recording() int { return a.recording }

// Error 返回最近一次界面操作错误。
func (a *Controller) Error() string { return a.errorText }
