// Package assets 提供应用内使用的托盘图标与彩色应用图标。
package assets

import _ "embed"

// AppIcon 是主窗口解锁页使用的彩色应用图标。
//
//go:embed logo/ghostfish-color.png
var AppIcon []byte

// TrayIcon 是 macOS 和 Windows 使用的模板图标。
//
//go:embed logo/ghostfish-tray.png
var TrayIcon []byte

// TrayLinuxIcon 是 Linux 托盘使用的带底色图标。
//
//go:embed logo/ghostfish-tray-linux.png
var TrayLinuxIcon []byte
