//go:build !darwin && !linux

package applock

// InstanceLock 在不支持应用锁的平台上为空操作。
type InstanceLock struct{}

// AcquireInstanceLock 在非 Unix 平台返回空锁。
func AcquireInstanceLock(string) (*InstanceLock, error) {
	return &InstanceLock{}, nil
}

// Release 释放锁。
func (*InstanceLock) Release() {}
