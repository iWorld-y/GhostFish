//go:build darwin

package applock

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
)

// TestDarwinIsolatedKeychainFullFlow 使用隔离目录和专用测试钥匙串条目，
// 验证冷启动、快速锁定、休眠、解锁、修改密码和确认重置的完整流程，不触碰真实用户条目。
func TestDarwinIsolatedKeychainFullFlow(t *testing.T) {
	rnd := make([]byte, 8)
	if _, err := rand.Read(rnd); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(rnd)
	store := mygo.Secrets.Service("ghostfish.isolated.test." + suffix)
	keyName := "app-lock:test:" + suffix
	t.Cleanup(func() {
		_ = store.Delete(keyName)
	})

	dir := t.TempDir()
	aad := []byte("isolated:v1:sample")
	samplePlain := []byte(`{"url":"https://example.com/item","title":"Isolated"}`)
	samplePath := filepath.Join(dir, "sample.enc")

	// 1. 首次启动无锁 -> 写入加密测试样本 -> 开启应用锁。
	m1 := New(Options{
		DataDir:        dir,
		Secrets:        store,
		KeychainKey:    keyName,
		ProtectedFiles: []string{"sample.enc"},
		KDFParams:      KDFParams{Time: 1, Memory: 8 * 1024, Threads: 1},
	})
	if st := m1.CheckStartup(); st.NeedsUnlock {
		t.Fatalf("unexpected initial lock: %+v", st)
	}
	ct, err := m1.Encrypt(m1.Session(), aad, samplePlain)
	if err != nil {
		t.Fatalf("encrypt with real keychain failed: %v", err)
	}
	if err := os.WriteFile(samplePath, ct, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m1.Enable("Darwin-Pass-1!"); err != nil {
		t.Fatalf("enable with real keychain failed: %v", err)
	}

	// 2. 模拟冷启动：重新构造管理器，验证必须解锁后才能解密。
	m2 := New(Options{
		DataDir:        dir,
		Secrets:        store,
		KeychainKey:    keyName,
		ProtectedFiles: []string{"sample.enc"},
		KDFParams:      KDFParams{Time: 1, Memory: 8 * 1024, Threads: 1},
	})
	if st := m2.CheckStartup(); !st.NeedsUnlock || !st.Enabled {
		t.Fatalf("cold start should require unlock: %+v", st)
	}
	if _, err := m2.Unlock("wrong-password"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password = %v", err)
	}
	sess2, err := m2.Unlock("Darwin-Pass-1!")
	if err != nil {
		t.Fatalf("cold start unlock failed: %v", err)
	}
	got, err := m2.Decrypt(sess2, aad, ct)
	if err != nil || !bytes.Equal(got, samplePlain) {
		t.Fatalf("decrypt after cold start failed: got=%q err=%v", got, err)
	}

	// 3. 模拟运行中快速锁定 / 休眠锁定 -> 解锁 -> 修改密码 -> 再锁再解锁。
	m2.Lock()
	if _, err := m2.Decrypt(sess2, aad, ct); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked decrypt = %v", err)
	}
	if _, err := m2.Unlock("Darwin-Pass-1!"); err != nil {
		t.Fatalf("re-unlock failed: %v", err)
	}
	if err := m2.ChangePassword("Darwin-Pass-1!", "Darwin-Pass-2!"); err != nil {
		t.Fatalf("change password failed: %v", err)
	}
	m2.Lock()
	if _, err := m2.Unlock("Darwin-Pass-1!"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("old password should fail: %v", err)
	}
	sess3, err := m2.Unlock("Darwin-Pass-2!")
	if err != nil {
		t.Fatalf("unlock with new password failed: %v", err)
	}
	if got3, err := m2.Decrypt(sess3, aad, ct); err != nil || !bytes.Equal(got3, samplePlain) {
		t.Fatalf("decrypt after password change failed: got=%q err=%v", got3, err)
	}

	// 4. 确认重置：清理样本和专用钥匙串条目，之后重启直接无锁。
	m2.Lock()
	if err := m2.Reset(func() error {
		if err := os.Remove(samplePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("reset failed: %v", err)
	}
	if _, err := store.Get(keyName); !errors.Is(err, mygo.ErrSecretNotFound) {
		t.Fatalf("reset should delete keychain entry, got err=%v", err)
	}
	m3 := New(Options{
		DataDir:        dir,
		Secrets:        store,
		KeychainKey:    keyName,
		ProtectedFiles: []string{"sample.enc"},
	})
	if st := m3.CheckStartup(); st.NeedsUnlock || st.Enabled {
		t.Fatalf("post-reset startup should be unlocked: %+v", st)
	}
}
