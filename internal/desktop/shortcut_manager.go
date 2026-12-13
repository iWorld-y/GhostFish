package desktop

import (
	"fmt"
	"strings"

	cfg "ghostfish/internal/config"
)

// shortcutManager 跟踪每个动作的注册结果，并在更新失败时恢复旧键位。
type shortcutManager struct {
	bindings            [4]cfg.ShortcutBinding
	registered          [4]bool
	stops               [4]func()
	actions             [4]func()
	quickLockBinding    cfg.ShortcutBinding
	quickLockEnabled    bool
	quickLockRegistered bool
	quickLockStop       func()
	quickLockAction     func()
	quickLockSuspended  bool
	register            func(int, cfg.ShortcutBinding, func()) (func(), error)
	suppressed          bool
}

func (m *shortcutManager) bind(i int, binding cfg.ShortcutBinding) error {
	stop, err := m.register(i, binding, func() {
		if !m.suppressed && m.actions[i] != nil {
			m.actions[i]()
		}
	})
	if err != nil {
		return err
	}
	m.stops[i], m.registered[i] = stop, true
	return nil
}

func (m *shortcutManager) unbind(i int) {
	if m.registered[i] {
		m.stops[i]()
		m.stops[i] = nil
		m.registered[i] = false
	}
}

func (m *shortcutManager) bindQuickLock(binding cfg.ShortcutBinding) error {
	stop, err := m.register(cfg.ShortcutQuickLock, binding, func() {
		if !m.suppressed && m.quickLockAction != nil {
			m.quickLockAction()
		}
	})
	if err != nil {
		return err
	}
	m.quickLockStop, m.quickLockRegistered = stop, true
	return nil
}

func (m *shortcutManager) unbindQuickLock() {
	if m.quickLockRegistered {
		m.quickLockStop()
		m.quickLockStop = nil
		m.quickLockRegistered = false
	}
}

// start 逐项注册四组窗口快捷键，返回无法注册的动作及原因。
func (m *shortcutManager) start(bindings [4]cfg.ShortcutBinding) []string {
	m.bindings = bindings
	var failures []string
	for i, binding := range bindings {
		if err := m.bind(i, binding); err != nil {
			failures = append(failures, fmt.Sprintf("%s（%s）：%v", cfg.ShortcutLabels[i], binding.Display(), err))
		}
	}
	return failures
}

// startAll 注册四组窗口快捷键，并仅在启用应用锁时注册快速锁定快捷键。
func (m *shortcutManager) startAll(bindings [4]cfg.ShortcutBinding, quickLockEnabled bool, quickLock cfg.ShortcutBinding) []string {
	failures := m.start(bindings)
	m.quickLockEnabled = quickLockEnabled
	m.quickLockBinding = quickLock
	if quickLockEnabled {
		if err := m.bindQuickLock(quickLock); err != nil {
			failures = append(failures, fmt.Sprintf("%s（%s）：%v", cfg.QuickLockShortcutLabel, quickLock.Display(), err))
		}
	}
	return failures
}

// unregisterQuickLock 关闭应用锁或重置后注销快速锁定键。
func (m *shortcutManager) unregisterQuickLock() {
	m.unbindQuickLock()
	m.quickLockEnabled = false
	m.quickLockSuspended = false
}

// ensureQuickLockRegistered 在钥匙串判定应用锁已启用但普通配置缺失时补齐快速锁定键注册。
func (m *shortcutManager) ensureQuickLockRegistered(binding cfg.ShortcutBinding) error {
	m.quickLockEnabled = true
	m.quickLockBinding = binding
	if m.quickLockRegistered || m.suppressed {
		return nil
	}
	return m.bindQuickLock(binding)
}

// suspend 录入期间暂时释放已有组合，避免系统拦截当前快捷键或触发快速锁定。
func (m *shortcutManager) suspend() [4]bool {
	previous := m.registered
	m.quickLockSuspended = m.quickLockRegistered
	m.suppressed = true
	for i := range previous {
		m.unbind(i)
	}
	m.unbindQuickLock()
	return previous
}

// resume 只恢复此前注册成功的组合，返回实际无法恢复的动作。
func (m *shortcutManager) resume(previous [4]bool) []string {
	var failures []string
	for i, wasRegistered := range previous {
		if wasRegistered {
			if err := m.bind(i, m.bindings[i]); err != nil {
				failures = append(failures, fmt.Sprintf("%s（%s）：%v", cfg.ShortcutLabels[i], m.bindings[i].Display(), err))
			}
		}
	}
	if m.quickLockSuspended && m.quickLockEnabled {
		if err := m.bindQuickLock(m.quickLockBinding); err != nil {
			failures = append(failures, fmt.Sprintf("%s（%s）：%v", cfg.QuickLockShortcutLabel, m.quickLockBinding.Display(), err))
		}
	}
	m.quickLockSuspended = false
	m.suppressed = false
	return failures
}

// update 在全部变更键位注册成功且持久化成功后提交配置；失败时尽量恢复旧注册。
func (m *shortcutManager) update(bindings [4]cfg.ShortcutBinding, persist func() error) ([]string, error) {
	return m.updateAll(bindings, m.quickLockEnabled, m.quickLockBinding, persist)
}

// updateAll 原子更新窗口快捷键和可选的快速锁定快捷键；失败时回滚所有变更。
func (m *shortcutManager) updateAll(bindings [4]cfg.ShortcutBinding, quickLockEnabled bool, quickLock cfg.ShortcutBinding, persist func() error) ([]string, error) {
	old := m.bindings
	wasRegistered := m.registered
	oldQuickEnabled := m.quickLockEnabled
	oldQuickBinding := m.quickLockBinding
	wasQuickRegistered := m.quickLockRegistered

	var changed, added [4]bool
	quickChanged := oldQuickEnabled != quickLockEnabled || (quickLockEnabled && oldQuickBinding != quickLock)
	quickAdded := false

	m.suppressed = true
	defer func() { m.suppressed = false }()

	for i := range bindings {
		changed[i] = old[i] != bindings[i]
		if changed[i] {
			m.unbind(i)
		}
	}
	if m.quickLockRegistered && (!quickLockEnabled || oldQuickBinding != quickLock) {
		m.unbindQuickLock()
	}

	var failure error
	var notes []string
	for i, binding := range bindings {
		if m.registered[i] {
			continue
		}
		if err := m.bind(i, binding); err != nil {
			if changed[i] {
				failure = fmt.Errorf("%s（%s）注册失败：%w", cfg.ShortcutLabels[i], binding.Display(), err)
				break
			}
			notes = append(notes, fmt.Sprintf("%s（%s）", cfg.ShortcutLabels[i], binding.Display()))
			continue
		}
		added[i] = true
	}
	if failure == nil && quickLockEnabled && !m.quickLockRegistered {
		if err := m.bindQuickLock(quickLock); err != nil {
			if quickChanged {
				failure = fmt.Errorf("%s（%s）注册失败：%w", cfg.QuickLockShortcutLabel, quickLock.Display(), err)
			} else {
				notes = append(notes, fmt.Sprintf("%s（%s）", cfg.QuickLockShortcutLabel, quickLock.Display()))
			}
		} else {
			quickAdded = true
		}
	}
	if failure == nil {
		failure = persist()
	}
	if failure == nil {
		m.bindings = bindings
		m.quickLockEnabled = quickLockEnabled
		m.quickLockBinding = quickLock
		return notes, nil
	}

	for i := range added {
		if added[i] {
			m.unbind(i)
		}
	}
	if quickAdded {
		m.unbindQuickLock()
	}
	var failedRestore []string
	for i := range old {
		if wasRegistered[i] && !m.registered[i] {
			if err := m.bind(i, old[i]); err != nil {
				failedRestore = append(failedRestore, fmt.Sprintf("%s（%s）：%v", cfg.ShortcutLabels[i], old[i].Display(), err))
			}
		}
	}
	if wasQuickRegistered && !m.quickLockRegistered {
		if err := m.bindQuickLock(oldQuickBinding); err != nil {
			failedRestore = append(failedRestore, fmt.Sprintf("%s（%s）：%v", cfg.QuickLockShortcutLabel, oldQuickBinding.Display(), err))
		}
	}
	if len(failedRestore) > 0 {
		return nil, fmt.Errorf("%v；恢复原快捷键失败：%s", failure, strings.Join(failedRestore, "；"))
	}
	return nil, failure
}
