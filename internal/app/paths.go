package app

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
)

// userDataDir 准备应用数据目录，失败时返回空字符串。
func userDataDir() string {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil || dir == "" {
		fmt.Fprintf(os.Stderr, "ghostfish: 拿不到用户数据目录，本次不保存状态：%v\n", err)
		return ""
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "ghostfish: 创建数据目录失败，本次不保存状态：%v\n", err)
		return ""
	}
	return dir
}

// stateFilePath 准备应用状态文件路径，失败时禁用本次持久化。
func stateFilePath() string {
	dir := userDataDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "state.json")
}
