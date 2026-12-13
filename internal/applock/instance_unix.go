//go:build darwin || linux

package applock

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// InstanceLock 保证同一数据目录同一时间只有一个进程持有锁或密钥会话。
type InstanceLock struct {
	file *os.File
}

// AcquireInstanceLock 为指定数据目录获取非阻塞排他文件锁。
func AcquireInstanceLock(dataDir string) (*InstanceLock, error) {
	if dataDir == "" {
		return &InstanceLock{}, nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, "instance.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrInstanceRunning
		}
		return nil, err
	}
	return &InstanceLock{file: f}, nil
}

// Release 释放数据目录文件锁。
func (l *InstanceLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
