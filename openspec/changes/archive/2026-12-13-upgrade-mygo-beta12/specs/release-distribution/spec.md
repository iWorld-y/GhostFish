## ADDED Requirements

### Requirement: macOS 最低系统版本一致

GhostFish 的 macOS 安装说明和应用包 SHALL 将最低系统版本标为 macOS 13.0。发布流程 SHALL 在任一架构的应用包声明不符时停止发布。

#### Scenario: 核对两种架构的最低版本

- **WHEN** 检查 Apple 芯片和 Intel 架构的应用包及各自 DMG 中的应用
- **THEN** 每份应用的 `LSMinimumSystemVersion` 均为 `13.0`，安装说明标明需要 macOS 13 或更高版本

#### Scenario: 应用包仍声明支持旧系统

- **WHEN** 任一待发布应用包遗漏最低版本，或仍声明支持 macOS 12
- **THEN** 构建校验失败，流程不得发布该版本

### Requirement: 本地和发布构建使用一致的框架版本

同一份源码的本地构建说明和自动发布流程 SHALL 使用与应用依赖相同的明确版本打包，应用自身的版本号 SHALL 独立于框架版本。

#### Scenario: 按文档和自动流程分别打包

- **WHEN** 开发者按本地说明和自动流程分别构建相同版本的应用
- **THEN** 两次使用的打包工具版本均与源码声明的框架版本一致
- **AND** 两份应用的 `-version` 输出均对应 GhostFish 的应用版本，且不包含框架的预发布版本号
