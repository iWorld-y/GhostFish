package applock

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

// memSecretStore 是测试用的内存钥匙串替身，支持注入读写删故障。
type memSecretStore struct {
	mu     sync.Mutex
	items  map[string][]byte
	getErr error
	setErr error
	delErr error
	onGet  func(key string, call int) ([]byte, error, bool)
	onSet  func(key string, val []byte, call int) error
	getCnt int
	setCnt int
	delCnt int
}

func newMemSecretStore() *memSecretStore {
	return &memSecretStore{items: make(map[string][]byte)}
}

func (s *memSecretStore) Get(key string) ([]byte, error) {
	s.mu.Lock()
	s.getCnt++
	call := s.getCnt
	hook := s.onGet
	s.mu.Unlock()

	if hook != nil {
		if val, err, handled := hook(key, call); handled {
			return val, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return nil, s.getErr
	}
	v, ok := s.items[key]
	if !ok {
		return nil, mygo.ErrSecretNotFound
	}
	return append([]byte(nil), v...), nil
}

func (s *memSecretStore) Set(key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setCnt++
	if s.onSet != nil {
		if err := s.onSet(key, value, s.setCnt); err != nil {
			return err
		}
	}
	if s.setErr != nil {
		return s.setErr
	}
	s.items[key] = append([]byte(nil), value...)
	return nil
}

func (s *memSecretStore) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.delCnt++
	if s.delErr != nil {
		return s.delErr
	}
	delete(s.items, key)
	return nil
}

func (s *memSecretStore) raw(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.items[key]
	return append([]byte(nil), v...), ok
}

func fastTestKDF() KDFParams {
	return KDFParams{Time: 1, Memory: 4 * 1024, Threads: 1}
}

func TestStartupFirstUseMissingConfigDeniedAndCorrupted(t *testing.T) {
	t.Run("首次使用且无锁时不创建钥匙串条目", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		st := m.CheckStartup()
		if st.NeedsUnlock || st.Enabled || st.State != StateDisabled {
			t.Fatalf("unexpected startup status: %+v", st)
		}
		if len(store.items) != 0 {
			t.Fatalf("首次无锁启动不应创建钥匙串条目，实际有 %d 项", len(store.items))
		}
	})

	t.Run("普通配置丢失但钥匙串与标记表明已开启时仍锁定", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()
		if err := m.Enable("secret-123"); err != nil {
			t.Fatal(err)
		}

		// 模拟重启且普通 state.json 丢失（ConfigHintEnabled=false）。
		m2 := New(Options{DataDir: dir, Secrets: store, ConfigHintEnabled: false, KDFParams: fastTestKDF()})
		st := m2.CheckStartup()
		if !st.NeedsUnlock || !st.Enabled || st.State != StateLocked || st.Corrupted {
			t.Fatalf("expected locked startup, got %+v", st)
		}
	})

	t.Run("仅普通配置提示开启但钥匙串缺失时禁止无锁启动", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, ConfigHintEnabled: true, KDFParams: fastTestKDF()})
		st := m.CheckStartup()
		if !st.NeedsUnlock || !st.Corrupted || st.State != StateLocked {
			t.Fatalf("expected locked conflict status, got %+v", st)
		}
	})

	t.Run("钥匙串拒绝访问时不自动取消锁定或覆盖条目", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()
		if err := m.Enable("secret-123"); err != nil {
			t.Fatal(err)
		}
		orig, _ := store.raw(DefaultKeychainKey)
		store.getErr = errors.New("user denied keychain access")

		m2 := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		st := m2.CheckStartup()
		if !st.NeedsUnlock || st.KeychainError == nil || st.State != StateLocked {
			t.Fatalf("expected keychain error lock, got %+v", st)
		}
		after, _ := store.raw(DefaultKeychainKey)
		if !bytes.Equal(orig, after) {
			t.Fatal("钥匙串拒绝访问时不得覆盖原有条目")
		}
	})

	t.Run("钥匙串条目损坏时保持锁定且不覆盖", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		corrupt := []byte(`{"version":1,"mode":"argon2id_aes256gcm","wrapped_key":"bad"}`)
		_ = store.Set(DefaultKeychainKey, corrupt)

		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		st := m.CheckStartup()
		if !st.NeedsUnlock || !st.Corrupted || st.State != StateLocked {
			t.Fatalf("expected corrupted locked status, got %+v", st)
		}
		after, _ := store.raw(DefaultKeychainKey)
		if !bytes.Equal(corrupt, after) {
			t.Fatal("条目损坏时不得自动覆盖")
		}
	})

	t.Run("磁盘已有受保护文件但无密钥时拒绝静默生成新密钥", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "dummy.enc"), []byte("ciphertext"), 0o600); err != nil {
			t.Fatal(err)
		}
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, ProtectedFiles: []string{"dummy.enc"}, KDFParams: fastTestKDF()})
		m.CheckStartup()
		if err := m.Enable("pw-1"); !errors.Is(err, ErrProtectedDataMissingKey) {
			t.Fatalf("got err = %v, want ErrProtectedDataMissingKey", err)
		}
	})
}

func TestCryptoArgon2idAESGCMAndPasswordChange(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecretStore()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	m := New(Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: fastTestKDF(),
		Now:       func() time.Time { return now },
	})
	m.CheckStartup()

	// 无锁先加密测试数据，验证不同随机数。
	sess := m.Session()
	aad := []byte("test:v1:record")
	plain := []byte(`{"url":"https://example.com","title":"Example"}`)
	ct1, err := m.Encrypt(sess, aad, plain)
	if err != nil {
		t.Fatalf("encrypt 1 failed: %v", err)
	}
	ct2, err := m.Encrypt(sess, aad, plain)
	if err != nil {
		t.Fatalf("encrypt 2 failed: %v", err)
	}
	if bytes.Equal(ct1, ct2) {
		t.Fatal("相同明文两次加密应使用不同随机数产生不同密文")
	}
	if bytes.Contains(ct1, []byte("example.com")) {
		t.Fatal("密文不应包含明文片段")
	}

	// 篡改密文或 AAD 必须解密失败。
	tampered := append([]byte(nil), ct1...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := m.Decrypt(sess, aad, tampered); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("tampered decrypt = %v, want ErrDecryptFailed", err)
	}
	if _, err := m.Decrypt(sess, []byte("test:v1:other"), ct1); !errors.Is(err, ErrDecryptFailed) {
		t.Fatalf("wrong AAD decrypt = %v, want ErrDecryptFailed", err)
	}

	// 为已有数据开启应用锁，检查钥匙串条目中无明文密码和明文密钥。
	if err := m.Enable("Pass-One!"); err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	rawEnv, ok := store.raw(DefaultKeychainKey)
	if !ok {
		t.Fatal("missing keychain envelope")
	}
	if strings.Contains(string(rawEnv), "Pass-One!") {
		t.Fatal("钥匙串条目不得包含独立密码原文")
	}
	var envCheck keyEnvelope
	if err := json.Unmarshal(rawEnv, &envCheck); err != nil || envCheck.Mode != modePasswordWrapped || envCheck.Key != "" {
		t.Fatalf("unexpected envelope after enable: %s", string(rawEnv))
	}

	// 重启后必须先解锁。
	m2 := New(Options{
		DataDir:   dir,
		Secrets:   store,
		KDFParams: fastTestKDF(),
		Now:       func() time.Time { return now },
	})
	st := m2.CheckStartup()
	if !st.NeedsUnlock {
		t.Fatalf("expected lock on restart: %+v", st)
	}
	if _, err := m2.Decrypt(m2.Session(), aad, ct1); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked decrypt = %v, want ErrLocked", err)
	}

	// 连续输错 3 次触发限频。
	for i := 0; i < 3; i++ {
		if _, err := m2.Unlock("wrong"); !errors.Is(err, ErrWrongPassword) {
			t.Fatalf("attempt %d: got %v, want ErrWrongPassword", i+1, err)
		}
	}
	if _, err := m2.Unlock("Pass-One!"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected rate limit after 3 failures, got %v", err)
	}
	// 等待冷却后正确密码可解锁并读取旧密文。
	now = now.Add(2 * time.Second)
	newSess, err := m2.Unlock("Pass-One!")
	if err != nil {
		t.Fatalf("unlock failed: %v", err)
	}
	got, err := m2.Decrypt(newSess, aad, ct1)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("decrypt after unlock: got=%q err=%v", got, err)
	}

	// 修改密码：原密码错误失败，正确修改后旧密码失效、新密码可解且旧密文仍可读。
	if err := m2.ChangePassword("wrong-old", "Pass-Two!"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong old password: got %v", err)
	}
	if err := m2.ChangePassword("Pass-One!", "Pass-Two!"); err != nil {
		t.Fatalf("change password failed: %v", err)
	}
	m2.Lock()
	if _, err := m2.Unlock("Pass-One!"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("old password should fail after change: %v", err)
	}
	sess3, err := m2.Unlock("Pass-Two!")
	if err != nil {
		t.Fatalf("new password unlock failed: %v", err)
	}
	got3, err := m2.Decrypt(sess3, aad, ct1)
	if err != nil || !bytes.Equal(got3, plain) {
		t.Fatalf("decrypt after password change: got=%q err=%v", got3, err)
	}

	// 关闭应用锁：错误密码拒绝，正确密码后保留加密密钥且重启免密码。
	if err := m2.Disable("Pass-One!"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("disable with wrong password: %v", err)
	}
	if err := m2.Disable("Pass-Two!"); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	m3 := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
	if st3 := m3.CheckStartup(); st3.NeedsUnlock || st3.Enabled {
		t.Fatalf("disabled restart should not lock: %+v", st3)
	}
	got4, err := m3.Decrypt(m3.Session(), aad, ct1)
	if err != nil || !bytes.Equal(got4, plain) {
		t.Fatalf("decrypt after disable & restart: got=%q err=%v", got4, err)
	}
}

func TestEnableChangeDisableReadBackAndRollback(t *testing.T) {
	t.Run("启用时钥匙串回读损坏则回滚并保留旧数据可读", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()

		aad := []byte("test:v1:rec")
		plain := []byte("hello-existing")
		ct, err := m.Encrypt(m.Session(), aad, plain)
		if err != nil {
			t.Fatal(err)
		}
		origPlainEnv, _ := store.raw(DefaultKeychainKey)

		// 注入回读损坏（第 2 次 Get 对应 verifyWrappedReadBack）。
		getCalls := 0
		store.onGet = func(key string, _ int) ([]byte, error, bool) {
			getCalls++
			if getCalls == 2 {
				return []byte(`{"version":1,"mode":"plain_key","key":"corrupt"}`), nil, true
			}
			return nil, nil, false
		}
		if err := m.Enable("pw-new"); err == nil {
			t.Fatal("expected read-back verification failure")
		}
		store.onGet = nil
		if m.Enabled() || m.State() != StateDisabled {
			t.Fatalf("state should remain disabled after rollback: enabled=%v state=%v", m.Enabled(), m.State())
		}
		afterEnv, _ := store.raw(DefaultKeychainKey)
		if !bytes.Equal(origPlainEnv, afterEnv) {
			t.Fatal("回滚后钥匙串应恢复原条目")
		}
		got, err := m.Decrypt(m.Session(), aad, ct)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("rollback broke existing data: got=%q err=%v", got, err)
		}
	})

	t.Run("启用时状态标记写失败则回滚钥匙串无遗留", func(t *testing.T) {
		// 使用不可写路径模拟标记写入失败。
		dir := filepath.Join(t.TempDir(), "blocked-file")
		if err := os.WriteFile(dir, []byte("not-a-dir"), 0o600); err != nil {
			t.Fatal(err)
		}
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		if err := m.Enable("pw-1"); err == nil {
			t.Fatal("expected marker write failure")
		}
		if _, exists := store.raw(DefaultKeychainKey); exists {
			t.Fatal("首次启用回滚后不得遗留钥匙串条目")
		}
	})

	t.Run("修改密码写入失败保留原密码且旧密文可读", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()
		if err := m.Enable("old-pw"); err != nil {
			t.Fatal(err)
		}
		aad := []byte("test:v1:rec")
		ct, err := m.Encrypt(m.Session(), aad, []byte("keep-me"))
		if err != nil {
			t.Fatal(err)
		}
		store.setErr = errors.New("keychain write I/O error")
		if err := m.ChangePassword("old-pw", "new-pw"); err == nil {
			t.Fatal("expected write failure")
		}
		store.setErr = nil
		m.Lock()
		sess, err := m.Unlock("old-pw")
		if err != nil {
			t.Fatalf("old password should still work: %v", err)
		}
		got, err := m.Decrypt(sess, aad, ct)
		if err != nil || string(got) != "keep-me" {
			t.Fatalf("old data unreadable: got=%q err=%v", got, err)
		}
	})

	t.Run("关闭应用锁写入失败后回滚并保持锁定保护", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()
		if err := m.Enable("pw-lock"); err != nil {
			t.Fatal(err)
		}
		// 让回读返回错误且回滚写入也失败，验证结果不明时保持锁定。
		setCount := 0
		store.onSet = func(_ string, _ []byte, _ int) error {
			setCount++
			if setCount == 2 {
				return errors.New("rollback failed")
			}
			return nil
		}
		getCount := 0
		store.onGet = func(_ string, _ int) ([]byte, error, bool) {
			getCount++
			if getCount == 2 {
				return nil, errors.New("readback failed"), true
			}
			return nil, nil, false
		}
		if err := m.Disable("pw-lock"); err == nil {
			t.Fatal("expected disable failure")
		}
		if !m.IsLocked() {
			t.Fatalf("结果不明时应保持锁定，当前状态=%v", m.State())
		}
	})
}

func TestScopedSessionAndResetInterruptRecovery(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecretStore()
	m := New(Options{
		DataDir:        dir,
		Secrets:        store,
		ProtectedFiles: []string{"fake-records.enc"},
		KDFParams:      fastTestKDF(),
	})
	m.CheckStartup()
	if err := m.Enable("pw-1"); err != nil {
		t.Fatal(err)
	}

	var lockedSessions, unlockedSessions []uint64
	failClean := true
	cleaned := false
	fakePath := filepath.Join(dir, "fake-records.enc")

	m.AddObserver(Observer{
		OnLocked:   func(s uint64) { lockedSessions = append(lockedSessions, s) },
		OnUnlocked: func(s uint64) { unlockedSessions = append(unlockedSessions, s) },
		OnReset: func(uint64) error {
			if failClean {
				return errors.New("disk busy")
			}
			cleaned = true
			return os.Remove(fakePath)
		},
	})

	oldSess := m.Session()
	aad := []byte("fake:v1")
	ct, err := m.Encrypt(oldSess, aad, []byte("secret-entry"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fakePath, ct, 0o600); err != nil {
		t.Fatal(err)
	}

	// 锁定后旧会话加解密被拒绝。
	m.Lock()
	if len(lockedSessions) != 1 {
		t.Fatalf("OnLocked count = %d, want 1", len(lockedSessions))
	}
	// 重复锁定幂等，不再重复触发也不解锁。
	m.Lock()
	if !m.IsLocked() || len(lockedSessions) != 1 {
		t.Fatalf("duplicate lock changed state: locked=%v count=%d", m.IsLocked(), len(lockedSessions))
	}
	if _, err := m.Encrypt(oldSess, aad, []byte("late")); !errors.Is(err, ErrLocked) {
		t.Fatalf("locked encrypt = %v, want ErrLocked", err)
	}

	// 解锁后旧会话编号仍失效，仅新会话编号有效。
	newSess, err := m.Unlock("pw-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(unlockedSessions) != 1 || unlockedSessions[0] != newSess {
		t.Fatalf("unlockedSessions = %v", unlockedSessions)
	}
	if _, err := m.Encrypt(oldSess, aad, []byte("stale")); !errors.Is(err, ErrStaleSession) {
		t.Fatalf("stale session encrypt = %v, want ErrStaleSession", err)
	}
	if _, err := m.Decrypt(newSess, aad, ct); err != nil {
		t.Fatalf("new session decrypt failed: %v", err)
	}

	// 模拟重置中途失败（中断）。
	if err := m.Reset(nil); err == nil {
		t.Fatal("expected reset failure")
	}
	if !m.IsLocked() || !m.NeedsResetCompletion() {
		t.Fatalf("interrupted reset must keep locked: locked=%v needsReset=%v", m.IsLocked(), m.NeedsResetCompletion())
	}
	if _, err := m.Unlock("pw-1"); !errors.Is(err, ErrResetIncomplete) {
		t.Fatalf("unlock during incomplete reset = %v, want ErrResetIncomplete", err)
	}

	// 模拟进程崩溃重启：应检测到未完成的重置，不允许解锁或读取旧文件。
	mRestart := New(Options{
		DataDir:        dir,
		Secrets:        store,
		ProtectedFiles: []string{"fake-records.enc"},
		KDFParams:      fastTestKDF(),
	})
	st := mRestart.CheckStartup()
	if !st.NeedsUnlock || !st.NeedsResetCompletion {
		t.Fatalf("restarted manager should require reset completion: %+v", st)
	}
	if _, err := mRestart.Unlock("pw-1"); !errors.Is(err, ErrResetIncomplete) {
		t.Fatalf("unlock on restarted incomplete reset = %v", err)
	}

	// 恢复清理条件，完成重置。
	failClean = false
	mRestart.AddObserver(Observer{
		OnReset: func(uint64) error {
			cleaned = true
			if err := os.Remove(fakePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			return nil
		},
	})
	if err := mRestart.Reset(nil); err != nil {
		t.Fatalf("retry reset failed: %v", err)
	}
	if !cleaned || mRestart.IsLocked() || mRestart.Enabled() || mRestart.NeedsResetCompletion() {
		t.Fatalf("reset did not finish cleanly: cleaned=%v locked=%v enabled=%v", cleaned, mRestart.IsLocked(), mRestart.Enabled())
	}
	if _, exists := store.raw(DefaultKeychainKey); exists {
		t.Fatal("重置完成后应删除旧钥匙串密钥")
	}
	if _, err := os.Stat(fakePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("重置完成后应删除旧数据文件: %v", err)
	}

	// 重置完成后再次重启，直接无锁启动。
	mFinal := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
	if stFinal := mFinal.CheckStartup(); stFinal.NeedsUnlock || stFinal.Enabled || stFinal.NeedsResetCompletion {
		t.Fatalf("post-reset startup should be unlocked & disabled: %+v", stFinal)
	}
}

func TestCancelResetKeepsDataAndConcurrentLockCancelsVerify(t *testing.T) {
	dir := t.TempDir()
	store := newMemSecretStore()
	m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
	m.CheckStartup()
	if err := m.Enable("pw-stay"); err != nil {
		t.Fatal(err)
	}
	aad := []byte("fake:v1")
	ct, err := m.Encrypt(m.Session(), aad, []byte("keep-intact"))
	if err != nil {
		t.Fatal(err)
	}
	m.Lock()

	// 取消重置（不调用 Reset）时，状态、密码和密文数据均保持不变。
	if !m.IsLocked() || m.NeedsResetCompletion() {
		t.Fatalf("expected locked state without reset: locked=%v reset=%v", m.IsLocked(), m.NeedsResetCompletion())
	}

	// 验证中途若触发 Lock()，迟到的 Unlock 结果不得把应用切回解锁状态。
	savedRaw, _ := store.raw(DefaultKeychainKey)
	inGet := make(chan struct{})
	releaseGet := make(chan struct{})
	store.onGet = func(key string, _ int) ([]byte, error, bool) {
		close(inGet)
		<-releaseGet
		return append([]byte(nil), savedRaw...), nil, true
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Unlock("pw-stay")
		done <- err
	}()
	<-inGet
	m.Lock()
	close(releaseGet)
	if err := <-done; !errors.Is(err, ErrStaleSession) {
		t.Fatalf("stale unlock err = %v, want ErrStaleSession", err)
	}
	if !m.IsLocked() {
		t.Fatal("stale unlock must not unlock manager")
	}

	// 取消重置且撤销故障后，原密码和数据仍完好。
	store.onGet = nil
	sess, err := m.Unlock("pw-stay")
	if err != nil {
		t.Fatalf("unlock with original password failed: %v", err)
	}
	got, err := m.Decrypt(sess, aad, ct)
	if err != nil || string(got) != "keep-intact" {
		t.Fatalf("original data changed: got=%q err=%v", got, err)
	}
}

func TestResetRefusesEmptyDataDirAndNotifiesUnlockOnSuccess(t *testing.T) {
	store := newMemSecretStore()
	_ = store.Set(DefaultKeychainKey, []byte(`{"version":1,"mode":"plain_key","key":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}`))

	mEmpty := New(Options{DataDir: "", Secrets: store, KDFParams: fastTestKDF()})
	if err := mEmpty.Reset(nil); err == nil {
		t.Fatal("数据目录不可用时不得跳过清理直接重置")
	}
	if _, exists := store.raw(DefaultKeychainKey); !exists {
		t.Fatal("数据目录不可用时不得删除钥匙串密钥")
	}

	// 验证 Reset 成功后触发 OnUnlocked 通知新会话，以及 ForceLockUncertain 触发 OnLocked + OnUncertainLock。
	dir := t.TempDir()
	store2 := newMemSecretStore()
	m := New(Options{DataDir: dir, Secrets: store2, KDFParams: fastTestKDF()})
	m.CheckStartup()
	if err := m.Enable("pw-1"); err != nil {
		t.Fatal(err)
	}
	var unlockedAfterReset []uint64
	var uncertainLocked []uint64
	m.AddObserver(Observer{
		OnUnlocked:      func(s uint64) { unlockedAfterReset = append(unlockedAfterReset, s) },
		OnUncertainLock: func(s uint64) { uncertainLocked = append(uncertainLocked, s) },
	})
	m.ForceLockUncertain()
	if !m.IsLocked() || len(uncertainLocked) != 1 {
		t.Fatalf("ForceLockUncertain 未通知观察者：locked=%v calls=%v", m.IsLocked(), uncertainLocked)
	}
	if err := m.Reset(nil); err != nil {
		t.Fatalf("reset failed: %v", err)
	}
	if len(unlockedAfterReset) != 1 || unlockedAfterReset[0] != m.Session() {
		t.Fatalf("Reset 成功后应通知观察者新会话：got=%v want=%d", unlockedAfterReset, m.Session())
	}
}

func TestEnableAndConcurrentFirstEncryptReuseSingleKey(t *testing.T) {
	t.Run("Enable 阻塞首次读取期间并发首次加密写入不丢数据", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()

		// 拦截 Enable 的第 1 次 Get（返回 NotFound 前先放行并发 Encrypt 写 plain_key）。
		enableInFirstGet := make(chan struct{})
		releaseEnableGet := make(chan struct{})
		var hookMu sync.Mutex
		blockedFirst := false
		store.onGet = func(key string, call int) ([]byte, error, bool) {
			hookMu.Lock()
			first := !blockedFirst
			if first {
				blockedFirst = true
			}
			hookMu.Unlock()
			if first {
				close(enableInFirstGet)
				<-releaseEnableGet
				return nil, mygo.ErrSecretNotFound, true
			}
			return nil, nil, false
		}

		enableDone := make(chan error, 1)
		go func() {
			enableDone <- m.Enable("pw-interleave-1")
		}()
		<-enableInFirstGet

		// 在 Enable 尚未进入 keyMu 之前，并发执行首次记录加密写入（此时会生成并写入 plain_key）。
		aad := []byte("history:v1")
		plain := []byte(`{"url":"https://concurrent.example.com/"}`)
		ct, err := m.Encrypt(m.Session(), aad, plain)
		if err != nil {
			t.Fatalf("并发首次加密失败：%v", err)
		}

		// 放行 Enable：必须检测到并发写入的 plain_key 并复用它重新包装，绝不用另一把密钥覆盖！
		close(releaseEnableGet)
		if err := <-enableDone; err != nil {
			t.Fatalf("Enable 失败：%v", err)
		}

		// 重启解锁后必须能解密之前并发保存成功的密文！
		store.onGet = nil
		mRestart := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		if st := mRestart.CheckStartup(); !st.NeedsUnlock {
			t.Fatalf("重启应锁定：%+v", st)
		}
		sess, err := mRestart.Unlock("pw-interleave-1")
		if err != nil {
			t.Fatalf("重启解锁失败：%v", err)
		}
		got, err := mRestart.Decrypt(sess, aad, ct)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("并发保存的密文在开启应用锁重启后无法解密：got=%q err=%v", got, err)
		}
	})

	t.Run("KDF 窗口内并发首次写入复用 pendingInitKey 且不阻塞状态读取", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()

		inKDF := make(chan struct{})
		releaseKDF := make(chan struct{})
		kdfCount := 0
		m.onBeforeKDF = func() {
			kdfCount++
			if kdfCount == 1 {
				close(inKDF)
				<-releaseKDF
			}
		}

		enableDone := make(chan error, 1)
		go func() {
			enableDone <- m.Enable("pw-kdf-reuse")
		}()
		<-inKDF

		// 验证 KDF 期间未持有主互斥锁，IsLocked 不会阻塞。
		if m.IsLocked() {
			t.Fatal("Enable KDF 期间不应提前进入锁定")
		}

		// KDF 窗口内并发首次加密写入：必须复用 pendingInitKey 写入 plain_key。
		aad := []byte("history:v1")
		plain := []byte(`{"url":"https://kdf-reuse.example.com/"}`)
		ct, err := m.Encrypt(m.Session(), aad, plain)
		if err != nil {
			t.Fatalf("KDF 期间并发首次 Encrypt 失败: %v", err)
		}

		close(releaseKDF)
		if err := <-enableDone; err != nil {
			t.Fatalf("Enable 应成功完成: %v", err)
		}
		if kdfCount != 1 {
			t.Fatalf("复用同一 pendingInitKey 时不应重复做 KDF，实际次数=%d", kdfCount)
		}

		// 重启并解锁后必须能解密该记录。
		mRestart := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		mRestart.CheckStartup()
		sess, err := mRestart.Unlock("pw-kdf-reuse")
		if err != nil {
			t.Fatalf("重启后解锁失败: %v", err)
		}
		got, err := mRestart.Decrypt(sess, aad, ct)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("重启解锁后无法读取 KDF 期间保存的记录：got=%q err=%v", got, err)
		}
	})

	t.Run("KDF 窗口内并发首次写入后 Enable 回读失败回滚必须保留 plain_key", func(t *testing.T) {
		dir := t.TempDir()
		store := newMemSecretStore()
		m := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		m.CheckStartup()

		inKDF := make(chan struct{})
		releaseKDF := make(chan struct{})
		m.onBeforeKDF = func() {
			close(inKDF)
			<-releaseKDF
		}

		enableDone := make(chan error, 1)
		go func() {
			enableDone <- m.Enable("pw-interleave-rollback")
		}()
		<-inKDF

		// 并发首次加密写入：复用 pendingInitKey 并落盘 plain_key。
		aad := []byte("history:v1")
		plain := []byte(`{"url":"https://keep-on-rollback.example.com/"}`)
		ct, err := m.Encrypt(m.Session(), aad, plain)
		if err != nil {
			t.Fatalf("KDF 期间并发首次 Encrypt 失败: %v", err)
		}

		// 安排 Enable 的回读校验失败（Enable 接下来第 1 次 Get 是提交前复核 plain_key，第 2 次 Get 是 Set 后的 verifyWrappedReadBack）。
		var hookMu sync.Mutex
		getsAfterRelease := 0
		store.onGet = func(key string, _ int) ([]byte, error, bool) {
			hookMu.Lock()
			getsAfterRelease++
			c := getsAfterRelease
			hookMu.Unlock()
			if c == 2 {
				return []byte(`{"version":1,"mode":"plain_key","key":"corrupt"}`), nil, true
			}
			return nil, nil, false
		}

		close(releaseKDF)
		if err := <-enableDone; err == nil {
			t.Fatal("预期 Enable 回读校验失败")
		}
		store.onGet = nil

		// 回滚必须恢复 plain_key，绝不能删除并发写入的有效密钥。
		raw, ok := store.raw(DefaultKeychainKey)
		if !ok {
			t.Fatal("Enable 回滚不得删除并发首次写入生成的 plain_key")
		}
		env, err := parseEnvelope(raw)
		if err != nil || env.Mode != modePlainKey {
			t.Fatalf("回滚后钥匙串应恢复为 plain_key，got=%v err=%v", env, err)
		}

		mRestart := New(Options{DataDir: dir, Secrets: store, KDFParams: fastTestKDF()})
		mRestart.CheckStartup()
		got, err := mRestart.Decrypt(mRestart.Session(), aad, ct)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("回滚后旧密文不可读：got=%q err=%v", got, err)
		}
	})
}
