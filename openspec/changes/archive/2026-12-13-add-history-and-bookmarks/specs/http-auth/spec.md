# Spec Delta

## MODIFIED Requirements

### Requirement: 凭据不落明文文件

应用 SHALL NOT 把密码写进配置或状态文件；需要跨重启保留时只用系统凭据存储。应用 SHALL NOT 将网站认证密码或带有用户名和密码的网址写入历史、收藏及其临时文件。

#### Scenario: 检查磁盘

- **WHEN** 用户认证成功后查看应用数据目录
- **THEN** 目录可以包含窗口状态、设置以及加密的历史和收藏文件，文件中不得包含网站认证密码
