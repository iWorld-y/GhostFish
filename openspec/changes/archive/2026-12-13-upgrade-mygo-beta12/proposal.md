# Proposal

## Why

GhostFish 要从 MyGo `v0.8.3` 直接升级到 `v1.0.0-beta.12`。新版只在挂载时运行视图函数，现有代码靠重绘切换解锁页、网页和认证表单，单改版本号会导致编译失败，部分旧刷新调用即使能编译也无法更新界面。

## What Changes

- 将应用依赖、macOS 打包工具和本地构建示例固定到同一个 MyGo 版本，直接使用上游模块。
- 迁移主窗口、标签、地址栏、认证、解锁、设置、历史和收藏界面及测试。保留现有交互、原生网页实例和异步操作的取消规则。
- **BREAKING** 将 macOS 最低版本声明从 12.0 调整为 13.0，与项目使用的 Go 1.27 和新版打包工具一致。同步安装说明、应用元数据和 DMG 校验。

## Capabilities

### New Capabilities

无。

### Modified Capabilities

- `release-distribution`：明确 macOS 最低版本、安装包校验要求和框架与打包工具的版本一致性。沿用现行分架构构建方式。

## Impact

- 代码涉及 `internal/app`、`internal/browser`、`internal/settings` 及其测试。核验 `internal/desktop` 的托盘、快捷键、穿透、窗口拖动和原生窗口句柄。
- 更新 `go.mod`、`go.sum`、`mygo.json`、`.github/workflows/release.yml`、`script/verify_macos_dmg.sh` 和 `README.md`。
- 保留 Windows 和 Linux 的现有功能范围。应用版本号、标签规则、下载文件名、数据目录、钥匙串条目和加密文件格式均保持不变。
