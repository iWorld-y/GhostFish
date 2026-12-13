//go:build darwin || linux

package applock

import (
	"errors"
	"testing"
)

func TestInstanceLockRejectsSecondProcessInSameDir(t *testing.T) {
	dir := t.TempDir()
	lock1, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("first lock failed: %v", err)
	}
	defer lock1.Release()

	if _, err := AcquireInstanceLock(dir); !errors.Is(err, ErrInstanceRunning) {
		t.Fatalf("second lock = %v, want ErrInstanceRunning", err)
	}

	lock1.Release()
	lock2, err := AcquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("lock after release failed: %v", err)
	}
	lock2.Release()
}
