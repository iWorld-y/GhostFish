package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyFourShortcutsUpgradeWithQuickLockDefault(t *testing.T) {
	setSettingsSupported(t, true)
	path := filepath.Join(t.TempDir(), "state.json")
	// 旧配置只包含四组快捷键，且其中一组恰好使用了 ⌘⇧Q。
	legacy := `{
  "opacity": 0.75,
  "click_through": false,
  "settings": {
    "min_opacity": 20,
    "max_opacity": 90,
    "shortcuts": [
      {"key": "-", "command": true, "shift": true},
      {"key": "=", "command": true, "shift": true},
      {"key": "Q", "command": true, "shift": true},
      {"key": "H", "command": true, "shift": true}
    ],
    "drag_modifiers": {"command": true}
  }
}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	got := LoadState(path, true)
	if got.Settings == nil {
		t.Fatal("settings missing")
	}
	if got.Settings.AppLockEnabled {
		t.Fatal("旧配置默认不应开启应用锁")
	}
	if got.Settings.Shortcuts[ShortcutThrough] != (ShortcutBinding{Key: "Q", Command: true, Shift: true}) {
		t.Fatalf("旧配置四组快捷键不应被重置：%+v", got.Settings.Shortcuts)
	}
	if got.Settings.EffectiveQuickLockShortcut() != DefaultQuickLockShortcut() {
		t.Fatalf("快速锁定默认应为 ⌘⇧Q，实际 %+v", got.Settings.EffectiveQuickLockShortcut())
	}

	// 未开启应用锁时，原有配置校验通过；开启应用锁前若有重复则要求改键。
	if err := ValidateSettings(*got.Settings); err != nil {
		t.Fatalf("未启用应用锁时应保留旧四键：%v", err)
	}
	enabling := *got.Settings
	enabling.AppLockEnabled = true
	if err := ValidateSettings(enabling); err == nil {
		t.Fatal("启用应用锁且快速锁定键与现有四键重复时应拒绝")
	}
	enabling.QuickLockShortcut = ShortcutBinding{Key: "L", Command: true, Shift: true}
	if err := ValidateSettings(enabling); err != nil {
		t.Fatalf("改用不重复的快速锁定键后应通过：%v", err)
	}
}

func TestCorruptedQuickLockFieldKeepsValidFourShortcuts(t *testing.T) {
	setSettingsSupported(t, true)
	path := filepath.Join(t.TempDir(), "state.json")
	raw := `{
  "opacity": 0.85,
  "settings": {
    "min_opacity": 10,
    "max_opacity": 95,
    "shortcuts": [
      {"key": "A", "control": true},
      {"key": "B", "control": true},
      {"key": "C", "control": true},
      {"key": "D", "control": true}
    ],
    "drag_modifiers": {"option": true},
    "app_lock_enabled": "yes",
    "quick_lock_shortcut": {"key": "F99", "shift": true}
  }
}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got := LoadState(path, true)
	if got.Settings == nil {
		t.Fatal("settings missing")
	}
	if got.Settings.Shortcuts[0].Key != "A" || got.Settings.Shortcuts[3].Key != "D" {
		t.Fatalf("原有四组快捷键被意外覆盖：%+v", got.Settings.Shortcuts)
	}
	if got.Settings.AppLockEnabled {
		t.Fatal("损坏的 app_lock_enabled 应回退为 false")
	}
	if got.Settings.QuickLockShortcut != DefaultQuickLockShortcut() {
		t.Fatalf("损坏的 quick_lock_shortcut 应回退为默认值：%+v", got.Settings.QuickLockShortcut)
	}
}
