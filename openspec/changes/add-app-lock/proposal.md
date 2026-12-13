# Proposal

## Why

隐藏 GhostFish 后，任何能使用当前 Mac 的人都能重新显示网页。用户需要用独立密码限制访问，在离开电脑前也能立即锁定。

## What Changes

- 在 macOS 设置中单设「隐私与安全」标签页，加入默认关闭的应用锁，支持设置、修改、关闭和忘记密码后重置。
- 启用后在原主窗口内显示白底解锁页，密码验证通过后才创建网页。快速锁定隐藏窗口并暂停所有标签的媒体，系统休眠也触发锁定。普通隐藏保持原行为。
- 快速锁定默认为 `⌘⇧1`，允许修改；选用 `⌘⇧Q` 时提示 macOS 注销冲突。锁定后的任何显示操作只能进入解锁界面。
- 由钥匙串保存密钥材料。开启应用锁后，必须输入独立密码才能解密受保护的本地记录。关闭锁保留数据，忘记密码重置会清空历史和收藏。

## Capabilities

### New Capabilities

- `app-lock`: 规定独立密码、启动验证、运行中锁定、密钥保护和重置规则。

### Modified Capabilities

- `settings`: 增加应用锁设置和快捷键，兼容旧配置。
- `control-surface`: 增加全局快速锁定，限制锁定期间的托盘和快捷键操作。
- `browser-window`: 启动网址和首个标签页等到解锁后再加载。
- `click-through`: 解锁界面始终接收鼠标。
- `window-appearance`: 解锁页沿用主窗口的不透明度，支持快捷键调整。完全透明时可从托盘临时显示解锁页。

## Impact

涉及 `internal/app`、`internal/desktop`、`internal/browser`、`internal/settings` 和 `internal/config`。新增 `internal/applock`，使用 MyGo 系统凭据存储、Argon2id 和 Go 标准库加密。需要接入 macOS 休眠通知和网页媒体控制。

本变更可单独验收。用测试数据验证密钥保护，实际历史与收藏文件由 `add-history-and-bookmarks` 接入。网站认证、Windows 和 Linux 保持现状。
