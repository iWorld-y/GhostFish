# Proposal

## Why

GhostFish 退出后不恢复标签页，用户需要重新输入常用网址。用户希望自主决定是否保存访问记录和收藏，并能通过关闭对应功能清空数据。

## What Changes

- 在 macOS「隐私与安全」中分别提供「历史记录」和「收藏夹」，默认均关闭。确认关闭并保存后清空对应数据，再次开启从空列表开始。
- 历史按最终网址去重，保留最近 500 条。支持单条删除和全部清空。
- 支持手动收藏、改名和取消收藏。标签栏常驻入口随开关显示，打开记录时优先使用空白标签。
- 两类文件始终加密。锁定时停止读写并清理内存中的记录，忘记密码确认重置时清空两类数据。

## Capabilities

### New Capabilities

- `browsing-history`: 定义记录时机、网址过滤、去重、保留和删除规则。
- `bookmarks`: 定义收藏、改名、排序和取消收藏规则。

### Modified Capabilities

- `settings`: 分别控制历史与收藏的启停、清空确认和失败反馈。
- `browser-navigation`: 在标签栏提供入口并复用原有网址打开流程。
- `http-auth`: 更新检查磁盘的场景，允许加密记录文件，继续禁止保存网站密码到文件。

## Impact

新增 `internal/library`，连接 `internal/browser` 的导航事件、`internal/settings` 的开关和 `internal/app` 的生命周期。复用 `add-app-lock` 的密钥和锁定接口，独立维护历史和收藏规则。交付顺序为先应用锁，再接入记录。用户无需开启应用锁即可使用任一功能。

不恢复上次会话，不增加云同步、分组或标签，不改变 Windows 和 Linux 的界面。
