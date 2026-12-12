package applock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

var (
	// ErrLocked 表示当前处于锁定或验证中状态，禁止访问数据密钥或记录。
	ErrLocked = errors.New("应用已锁定")
	// ErrStaleSession 表示异步操作绑定的解锁会话已过期。
	ErrStaleSession = errors.New("会话已失效")
	// ErrWrongPassword 表示独立密码验证失败。
	ErrWrongPassword = errors.New("密码不正确")
	// ErrEmptyPassword 表示密码不能为空。
	ErrEmptyPassword = errors.New("密码不能为空")
	// ErrRateLimited 表示连续输错密码，需稍后再试。
	ErrRateLimited = errors.New("尝试过于频繁，请稍后再试")
	// ErrCorruptedEnvelope 表示钥匙串条目或本地锁标记损坏。
	ErrCorruptedEnvelope = errors.New("应用锁验证材料损坏")
	// ErrKeychainUnavailable 表示系统钥匙串不可用或拒绝访问。
	ErrKeychainUnavailable = errors.New("无法访问系统钥匙串")
	// ErrResetIncomplete 表示上次忘记密码重置尚未清理完成。
	ErrResetIncomplete = errors.New("上次重置尚未完成，请继续清理")
	// ErrProtectedDataMissingKey 表示磁盘存在受保护文件但缺失密钥，拒绝静默覆盖。
	ErrProtectedDataMissingKey = errors.New("检测到受保护数据但缺少密钥，无法自动覆盖")
	// ErrDecryptFailed 表示密文解密或完整性校验失败。
	ErrDecryptFailed = errors.New("数据解密或完整性校验失败")
	// ErrInstanceRunning 表示同一数据目录已有另一个运行中的实例。
	ErrInstanceRunning = errors.New("同一数据目录已有运行中的 GhostFish 实例")
	// ErrNotEnabled 表示当前未开启应用锁。
	ErrNotEnabled = errors.New("应用锁尚未启用")
	// ErrAlreadyEnabled 表示应用锁已经启用。
	ErrAlreadyEnabled = errors.New("应用锁已启用")
)

// SecretStore 对应系统凭据存储，测试可替换为内存实现。
type SecretStore interface {
	Get(key string) ([]byte, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

// State 表示应用锁运行状态。
type State int

const (
	StateDisabled State = iota
	StateLocked
	StateVerifying
	StateUnlocked
)

// StartupStatus 描述启动核对结果。
type StartupStatus struct {
	State                State
	Enabled              bool
	NeedsUnlock          bool
	NeedsResetCompletion bool
	KeychainError        error
	Corrupted            bool
	Message              string
}

// Observer 接收锁定、解锁、结果不明强制锁定与确认重置事件。
type Observer struct {
	OnLocked   func(session uint64)
	OnUnlocked func(session uint64)
	// OnUncertainLock 在密钥切换回滚结果不明时触发，用于同步锁定窗口、浏览器与会话。
	OnUncertainLock func(session uint64)
	// OnReset 在用户明确确认重置时执行，用于清理受保护数据和临时文件。
	OnReset func(session uint64) error
}

// Options 配置应用锁管理器。
type Options struct {
	DataDir           string
	Secrets           SecretStore
	KeychainKey       string
	ConfigHintEnabled bool
	ProtectedFiles    []string
	KDFParams         KDFParams
	Now               func() time.Time
}

const (
	stateFileName   = "applock-state.json"
	stateFileVer    = 1
	rateLimitStart  = 3
	maxBackoffDelay = 30 * time.Second
)

type diskState struct {
	Version         int  `json:"version"`
	Enabled         bool `json:"enabled"`
	ResetInProgress bool `json:"reset_in_progress,omitempty"`
}

// VerifiedUnlock 保存后台密码校验通过、但尚未经有效主线程请求提交到运行会话的数据密钥。
type VerifiedUnlock struct {
	token   uint64
	dataKey []byte
}

// Discard 立即清除暂存的数据密钥，供已取消或过期的验证回调调用。
func (v *VerifiedUnlock) Discard() {
	if v != nil && v.dataKey != nil {
		clear(v.dataKey)
		v.dataKey = nil
	}
}

// Manager 统一管理应用锁状态、钥匙串数据密钥、会话加解密与重置。
type Manager struct {
	mu                   sync.Mutex
	keyMu                sync.Mutex // 串行化首次密钥初始化与钥匙串条目切换，不在 Argon2id 期间持有，也不被 Lock/IsLocked 获取。
	dataDir              string
	secrets              SecretStore
	keychainKey          string
	configHintEnabled    bool
	protectedFiles       []string
	kdfParams            KDFParams
	now                  func() time.Time
	state                State
	enabled              bool
	needsResetCompletion bool
	session              uint64
	verifyEpoch          uint64
	activeVerifyToken    uint64
	dataKey              []byte
	pendingInitKey       []byte
	failedAttempts       int
	lockedUntil          time.Time
	observers            []Observer
	onBeforeKDF          func() // 仅包内测试用于确定性注入 KDF 窗口交错
}

// New 创建应用锁管理器；调用 CheckStartup 后确定初始状态。
func New(opts Options) *Manager {
	secrets := opts.Secrets
	if secrets == nil {
		secrets = mygo.Secrets
	}
	key := opts.KeychainKey
	if key == "" {
		key = DefaultKeychainKey
	}
	params := opts.KDFParams
	if !params.valid() {
		params = DefaultKDFParams()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	protected := opts.ProtectedFiles
	if len(protected) == 0 {
		protected = []string{"history.enc", "bookmarks.enc"}
	}
	return &Manager{
		dataDir:           opts.DataDir,
		secrets:           secrets,
		keychainKey:       key,
		configHintEnabled: opts.ConfigHintEnabled,
		protectedFiles:    append([]string(nil), protected...),
		kdfParams:         params,
		now:               now,
		state:             StateDisabled,
		session:           1,
	}
}

// AddObserver 注册锁状态和重置观察者。
func (m *Manager) AddObserver(obs Observer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.observers = append(m.observers, obs)
}

// State 返回当前锁状态。
func (m *Manager) State() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

// Enabled 返回应用锁当前是否已启用。
func (m *Manager) Enabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.enabled
}

// IsLocked 判断当前是否处于锁定、验证中或待完成重置状态。
func (m *Manager) IsLocked() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == StateLocked || m.state == StateVerifying || m.needsResetCompletion
}

// NeedsResetCompletion 返回是否存在尚未完成的重置清理。
func (m *Manager) NeedsResetCompletion() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.needsResetCompletion
}

// Session 返回当前会话编号，锁定和重置会使其单调递增。
func (m *Manager) Session() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.session
}

// RateLimitRemaining 返回剩余的密码重试冷却时间。
func (m *Manager) RateLimitRemaining() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lockedUntil.IsZero() {
		return 0
	}
	rem := m.lockedUntil.Sub(m.now())
	if rem < 0 {
		return 0
	}
	return rem
}

func (m *Manager) stateFilePath() string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, stateFileName)
}

func (m *Manager) readDiskState() (diskState, bool, error) {
	path := m.stateFilePath()
	if path == "" {
		return diskState{}, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return diskState{}, false, nil
		}
		return diskState{}, false, err
	}
	var ds diskState
	if err := json.Unmarshal(raw, &ds); err != nil || ds.Version != stateFileVer {
		return diskState{}, true, fmt.Errorf("%w：无法解析应用锁状态标记", ErrCorruptedEnvelope)
	}
	return ds, true, nil
}

func (m *Manager) writeAndVerifyDiskState(ds diskState) error {
	path := m.stateFilePath()
	if path == "" {
		return errors.New("无法确定应用锁状态文件路径")
	}
	if err := os.MkdirAll(m.dataDir, 0o700); err != nil {
		return err
	}
	ds.Version = stateFileVer
	data, err := json.MarshalIndent(ds, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	got, exists, err := m.readDiskState()
	if err != nil || !exists || got != ds {
		return errors.New("回读应用锁状态标记失败")
	}
	return nil
}

func (m *Manager) hasProtectedFiles() bool {
	if m.dataDir == "" {
		return false
	}
	for _, name := range m.protectedFiles {
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(m.dataDir, name)
		}
		if _, err := os.Stat(path); err == nil {
			return true
		}
	}
	return false
}

// CheckStartup 核对本地标记、普通设置提示与钥匙串条目，确定启动时是否必须先解锁。
// 无锁且未使用记录功能时不创建钥匙串密钥。
func (m *Manager) CheckStartup() StartupStatus {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.wipeKeyLocked()

	ds, dsExists, dsErr := m.readDiskState()
	if dsErr != nil {
		m.enabled = true
		m.state = StateLocked
		return StartupStatus{
			State:       StateLocked,
			Enabled:     true,
			NeedsUnlock: true,
			Corrupted:   true,
			Message:     "应用锁状态标记损坏，已保持锁定。请重试、退出或确认清空数据后重置。",
		}
	}
	if dsExists && ds.ResetInProgress {
		m.enabled = true
		m.needsResetCompletion = true
		m.state = StateLocked
		return StartupStatus{
			State:                StateLocked,
			Enabled:              true,
			NeedsUnlock:          true,
			NeedsResetCompletion: true,
			Message:              "上次重置尚未清理完成，请继续清理后进入应用。",
		}
	}

	raw, secErr := m.secrets.Get(m.keychainKey)
	secretFound := secErr == nil
	if secErr != nil && !errors.Is(secErr, mygo.ErrSecretNotFound) {
		m.enabled = ds.Enabled || m.configHintEnabled
		// 钥匙串不可用或拒绝访问时，不能假定未启用或自动取消锁定。
		if ds.Enabled || m.configHintEnabled || m.hasProtectedFiles() {
			m.enabled = true
			m.state = StateLocked
			return StartupStatus{
				State:         StateLocked,
				Enabled:       true,
				NeedsUnlock:   true,
				KeychainError: fmt.Errorf("%w：%v", ErrKeychainUnavailable, secErr),
				Message:       "无法访问系统钥匙串，应用已保持锁定。请授权访问后重试或退出。",
			}
		}
		// 既无启用标记也无受保护数据时仍需谨慎：钥匙串可能正包含受保护条目而被拒绝访问。
		m.enabled = true
		m.state = StateLocked
		return StartupStatus{
			State:         StateLocked,
			Enabled:       true,
			NeedsUnlock:   true,
			KeychainError: fmt.Errorf("%w：%v", ErrKeychainUnavailable, secErr),
			Message:       "无法读取系统钥匙串以确认应用锁状态。请检查钥匙串权限后重试或退出。",
		}
	}

	var env *keyEnvelope
	if secretFound {
		var parseErr error
		env, parseErr = parseEnvelope(raw)
		if parseErr != nil {
			m.enabled = true
			m.state = StateLocked
			return StartupStatus{
				State:       StateLocked,
				Enabled:     true,
				NeedsUnlock: true,
				Corrupted:   true,
				Message:     "钥匙串中的应用锁密钥条目已损坏，无法自动取消锁定。请重试、退出或确认清空数据后重置。",
			}
		}
	}

	keychainLocked := env != nil && env.Mode == modePasswordWrapped
	markerEnabled := dsExists && ds.Enabled
	anyEnabled := keychainLocked || markerEnabled || m.configHintEnabled

	if anyEnabled {
		m.enabled = true
		m.state = StateLocked
		if !keychainLocked {
			// 任一来源表明已启用，但钥匙串中缺少受保护条目或处于明文模式，属于状态冲突，禁止无锁启动。
			return StartupStatus{
				State:       StateLocked,
				Enabled:     true,
				NeedsUnlock: true,
				Corrupted:   true,
				Message:     "应用锁配置与钥匙串密钥状态不一致，禁止跳过验证。请恢复钥匙串条目后重试、退出，或确认清空数据后重置。",
			}
		}
		return StartupStatus{
			State:       StateLocked,
			Enabled:     true,
			NeedsUnlock: true,
			Message:     "应用锁已启用，请输入独立密码以解锁。",
		}
	}

	// 确认未启用应用锁：无受保护记录且无钥匙串条目时，不创建密钥。
	m.enabled = false
	m.state = StateDisabled
	if m.session == 0 {
		m.session = 1
	}
	return StartupStatus{
		State:       StateDisabled,
		Enabled:     false,
		NeedsUnlock: false,
	}
}

func (m *Manager) wipeKeyLocked() {
	if m.dataKey != nil {
		clear(m.dataKey)
		m.dataKey = nil
	}
	if m.pendingInitKey != nil {
		clear(m.pendingInitKey)
		m.pendingInitKey = nil
	}
}

func (m *Manager) copyObserversLocked() []Observer {
	out := make([]Observer, len(m.observers))
	copy(out, m.observers)
	return out
}

// BeginVerify 在主线程提交密码时分配并绑定唯一的验证请求令牌。
// 后续若窗口关闭、触发锁定或发起新验证，令牌立即失效，旧任务即使尚未开始也无法成功。
func (m *Manager) BeginVerify() (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.needsResetCompletion {
		return 0, ErrResetIncomplete
	}
	if m.state == StateDisabled {
		return 0, ErrNotEnabled
	}
	if m.state == StateUnlocked {
		return 0, ErrStaleSession
	}
	if !m.lockedUntil.IsZero() {
		now := m.now()
		if now.Before(m.lockedUntil) {
			rem := m.lockedUntil.Sub(now)
			return 0, fmt.Errorf("%w（还需等待 %d 秒）", ErrRateLimited, max(1, int((rem+time.Second-1)/time.Second)))
		}
	}
	m.verifyEpoch++
	token := m.verifyEpoch
	m.activeVerifyToken = token
	m.state = StateVerifying
	return token, nil
}

// VerifyPassword 在后台使用绑定令牌验证独立密码。
// 验证通过后仅返回待提交的 VerifiedUnlock，不提前发布解锁状态或触发 OnUnlocked 读取记录。
func (m *Manager) VerifyPassword(token uint64, password string) (*VerifiedUnlock, error) {
	m.mu.Lock()
	if token == 0 || m.needsResetCompletion || m.state != StateVerifying || m.activeVerifyToken != token {
		m.mu.Unlock()
		return nil, ErrStaleSession
	}
	secrets := m.secrets
	key := m.keychainKey
	m.mu.Unlock()

	raw, err := secrets.Get(key)
	if err != nil {
		m.mu.Lock()
		if m.activeVerifyToken == token && m.state == StateVerifying {
			m.state = StateLocked
			m.activeVerifyToken = 0
		}
		m.mu.Unlock()
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return nil, fmt.Errorf("%w：缺少密钥条目", ErrCorruptedEnvelope)
		}
		return nil, fmt.Errorf("%w：%v", ErrKeychainUnavailable, err)
	}
	env, err := parseEnvelope(raw)
	if err != nil {
		m.mu.Lock()
		if m.activeVerifyToken == token && m.state == StateVerifying {
			m.state = StateLocked
			m.activeVerifyToken = 0
		}
		m.mu.Unlock()
		return nil, err
	}
	if env.Mode != modePasswordWrapped {
		m.mu.Lock()
		if m.activeVerifyToken == token && m.state == StateVerifying {
			m.state = StateLocked
			m.activeVerifyToken = 0
		}
		m.mu.Unlock()
		return nil, fmt.Errorf("%w：钥匙串条目未受密码保护", ErrCorruptedEnvelope)
	}
	dataKey, unwrapErr := unwrapDataKey(env, password)

	m.mu.Lock()
	if m.needsResetCompletion || m.state != StateVerifying || m.activeVerifyToken != token {
		clear(dataKey)
		m.mu.Unlock()
		return nil, ErrStaleSession
	}
	if unwrapErr != nil {
		m.state = StateLocked
		m.activeVerifyToken = 0
		if errors.Is(unwrapErr, ErrWrongPassword) {
			m.failedAttempts++
			if m.failedAttempts >= rateLimitStart {
				shift := min(m.failedAttempts-rateLimitStart, 5)
				delay := time.Second << shift
				if delay > maxBackoffDelay {
					delay = maxBackoffDelay
				}
				m.lockedUntil = m.now().Add(delay)
			}
		}
		m.mu.Unlock()
		return nil, unwrapErr
	}
	m.mu.Unlock()
	return &VerifiedUnlock{token: token, dataKey: dataKey}, nil
}

// CommitVerify 在主线程确认该验证请求仍然有效后，正式发布解锁状态并通知观察者。
func (m *Manager) CommitVerify(verified *VerifiedUnlock) (uint64, error) {
	if verified == nil || len(verified.dataKey) != dataKeySize {
		verified.Discard()
		return 0, ErrStaleSession
	}
	m.mu.Lock()
	if m.needsResetCompletion || m.state != StateVerifying || m.activeVerifyToken != verified.token {
		m.mu.Unlock()
		verified.Discard()
		return 0, ErrStaleSession
	}
	m.wipeKeyLocked()
	m.dataKey = verified.dataKey
	verified.dataKey = nil
	m.enabled = true
	m.state = StateUnlocked
	m.activeVerifyToken = 0
	m.failedAttempts = 0
	m.lockedUntil = time.Time{}
	m.session++
	sess := m.session
	observers := m.copyObserversLocked()
	m.mu.Unlock()

	for _, obs := range observers {
		if obs.OnUnlocked != nil {
			obs.OnUnlocked(sess)
		}
	}
	return sess, nil
}

// Unlock 同步完成绑定令牌、后台校验与提交解锁（供直接调用方和测试使用）。
func (m *Manager) Unlock(password string) (uint64, error) {
	m.mu.Lock()
	if !m.needsResetCompletion && (m.state == StateDisabled || m.state == StateUnlocked) {
		sess := m.session
		m.mu.Unlock()
		return sess, nil
	}
	m.mu.Unlock()

	token, err := m.BeginVerify()
	if err != nil {
		return 0, err
	}
	verified, err := m.VerifyPassword(token, password)
	if err != nil {
		return 0, err
	}
	return m.CommitVerify(verified)
}

// CancelVerify 使当前进行中或待提交的验证令牌立即失效，不撤回其他已生效会话。
func (m *Manager) CancelVerify() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.verifyEpoch++
	m.activeVerifyToken = 0
	if m.state == StateVerifying {
		m.state = StateLocked
	}
}

// Lock 立即进入锁定状态，递增会话编号、清除内存中的密钥和验证令牌并通知观察者。
// 已锁定时重复调用是幂等的，不会解锁。
func (m *Manager) Lock() uint64 {
	m.mu.Lock()
	if !m.enabled && !m.needsResetCompletion {
		sess := m.session
		m.mu.Unlock()
		return sess
	}
	wasLocked := m.state == StateLocked
	m.verifyEpoch++
	m.activeVerifyToken = 0
	m.wipeKeyLocked()
	m.state = StateLocked
	m.session++
	sess := m.session
	observers := m.copyObserversLocked()
	m.mu.Unlock()

	if !wasLocked {
		for _, obs := range observers {
			if obs.OnLocked != nil {
				obs.OnLocked(sess)
			}
		}
	}
	return sess
}

func (m *Manager) staleOpLocked(myEpoch, mySession uint64) bool {
	return m.verifyEpoch != myEpoch || m.session != mySession || m.needsResetCompletion || m.state == StateLocked || m.state == StateVerifying
}

// Enable 开启应用锁：用独立密码保护 256 位数据密钥并替换钥匙串条目，写后回读核验，失败时恢复旧状态。
// 在 Argon2id 期间不持有主互斥锁或密钥互斥锁；提交前在 keyMu 下复核钥匙串，确保与并发首次记录写入复用同一把密钥且不覆盖有效密钥。
func (m *Manager) Enable(newPassword string) error {
	if newPassword == "" {
		return ErrEmptyPassword
	}
	m.mu.Lock()
	if m.needsResetCompletion {
		m.mu.Unlock()
		return ErrResetIncomplete
	}
	if m.enabled {
		m.mu.Unlock()
		return ErrAlreadyEnabled
	}
	if m.state == StateLocked || m.state == StateVerifying {
		m.mu.Unlock()
		return ErrLocked
	}
	myEpoch := m.verifyEpoch
	mySession := m.session
	secrets := m.secrets
	keyName := m.keychainKey
	params := m.kdfParams
	prevDisk, prevDiskExists, prevDiskErr := m.readDiskState()
	m.mu.Unlock()

	if prevDiskErr != nil {
		return prevDiskErr
	}

	defer func() {
		m.mu.Lock()
		if m.pendingInitKey != nil {
			clear(m.pendingInitKey)
			m.pendingInitKey = nil
		}
		m.mu.Unlock()
	}()

	var targetKey []byte
	var prevRaw []byte
	var prevExisted bool
	defer func() {
		clear(targetKey)
	}()

	// 第一阶段：在 keyMu 外先读取一次（允许并发写入交错），若为空生成候选密钥并记入 pendingInitKey 供并发写入复用。
	// 若并发写入抢先写入了不同的 plain_key，则在提交阶段检测到并采用该密钥重新包装，绝不覆盖有效数据密钥。
	initialRaw, initialErr := secrets.Get(keyName)
	if initialErr == nil {
		env, err := parseEnvelope(initialRaw)
		if err != nil {
			return err
		}
		if env.Mode != modePlainKey {
			return ErrAlreadyEnabled
		}
		key, err := extractPlainKey(env)
		if err != nil {
			return err
		}
		targetKey = key
		prevRaw = initialRaw
		prevExisted = true
	} else if !errors.Is(initialErr, mygo.ErrSecretNotFound) {
		return fmt.Errorf("%w：%v", ErrKeychainUnavailable, initialErr)
	} else {
		m.keyMu.Lock()
		// 持有 keyMu 再快速检查一次内存 dataKey / 受保护文件，避免与刚完成的首次写入错位。
		m.mu.Lock()
		hasInMem := len(m.dataKey) == dataKeySize
		if hasInMem {
			targetKey = append([]byte(nil), m.dataKey...)
		}
		hasProtected := m.hasProtectedFiles()
		m.mu.Unlock()
		if !hasInMem {
			if hasProtected {
				m.keyMu.Unlock()
				return ErrProtectedDataMissingKey
			}
			m.mu.Lock()
			if len(m.pendingInitKey) == dataKeySize {
				targetKey = append([]byte(nil), m.pendingInitKey...)
				m.mu.Unlock()
			} else {
				m.mu.Unlock()
				key, err := randomBytes(dataKeySize)
				if err != nil {
					m.keyMu.Unlock()
					return err
				}
				targetKey = key
				m.mu.Lock()
				m.pendingInitKey = append([]byte(nil), key...)
				m.mu.Unlock()
			}
		}
		m.keyMu.Unlock()
	}

	for attempt := 0; attempt < 3; attempt++ {
		if m.onBeforeKDF != nil {
			m.onBeforeKDF()
		}
		// 耗时 Argon2id 在锁外执行，不阻塞 Lock/IsLocked 或并发记录加密。
		wrappedRaw, err := encodeWrappedEnvelope(targetKey, newPassword, params)
		if err != nil {
			return err
		}

		m.keyMu.Lock()
		m.mu.Lock()
		if m.staleOpLocked(myEpoch, mySession) {
			m.mu.Unlock()
			m.keyMu.Unlock()
			return ErrStaleSession
		}
		m.mu.Unlock()

		// 在 keyMu 下提交前复核钥匙串当前条目，防止覆盖并发首次写入生成的 plain_key。
		curRaw, curErr := secrets.Get(keyName)
		if curErr == nil {
			curEnv, parseErr := parseEnvelope(curRaw)
			if parseErr != nil {
				m.keyMu.Unlock()
				return parseErr
			}
			if curEnv.Mode != modePlainKey {
				m.keyMu.Unlock()
				return ErrAlreadyEnabled
			}
			curKey, extErr := extractPlainKey(curEnv)
			if extErr != nil {
				m.keyMu.Unlock()
				return extErr
			}
			prevExisted = true
			prevRaw = curRaw
			if !keysEqual(curKey, targetKey) {
				// 并发首次写入使用了另一把有效密钥：改用该密钥重新执行 Argon2id，绝不覆盖！
				clear(targetKey)
				targetKey = curKey
				m.keyMu.Unlock()
				continue
			}
			clear(curKey)
		} else if errors.Is(curErr, mygo.ErrSecretNotFound) {
			prevExisted = false
			prevRaw = nil
		} else {
			m.keyMu.Unlock()
			return fmt.Errorf("%w：%v", ErrKeychainUnavailable, curErr)
		}

		// 写入受保护条目并回读验证。
		if err := secrets.Set(keyName, wrappedRaw); err != nil {
			m.keyMu.Unlock()
			return fmt.Errorf("写入钥匙串失败：%w", err)
		}
		if err := verifyWrappedReadBack(secrets, keyName, newPassword, targetKey); err != nil {
			rbErr := rollbackSecret(secrets, keyName, prevExisted, prevRaw)
			m.keyMu.Unlock()
			if rbErr != nil {
				m.forceLockedUncertain()
				return fmt.Errorf("应用锁密钥核验失败（%v），且恢复原密钥失败（%v），已保持锁定", err, rbErr)
			}
			return fmt.Errorf("应用锁密钥核验失败，已恢复原状态：%w", err)
		}

		// 写入本地启用标记并回读核验。
		if err := m.writeAndVerifyDiskState(diskState{Enabled: true}); err != nil {
			rbErr := rollbackSecret(secrets, keyName, prevExisted, prevRaw)
			if prevDiskExists {
				_ = m.writeAndVerifyDiskState(prevDisk)
			} else if m.stateFilePath() != "" {
				_ = os.Remove(m.stateFilePath())
			}
			m.keyMu.Unlock()
			if rbErr != nil {
				m.forceLockedUncertain()
				return fmt.Errorf("保存应用锁标记失败（%v），且恢复原密钥失败（%v），已保持锁定", err, rbErr)
			}
			return fmt.Errorf("保存应用锁标记失败，已恢复原状态：%w", err)
		}

		m.mu.Lock()
		if m.staleOpLocked(myEpoch, mySession) {
			m.mu.Unlock()
			rbErr := rollbackSecret(secrets, keyName, prevExisted, prevRaw)
			if prevDiskExists {
				_ = m.writeAndVerifyDiskState(prevDisk)
			} else if m.stateFilePath() != "" {
				_ = os.Remove(m.stateFilePath())
			}
			m.keyMu.Unlock()
			if rbErr != nil {
				m.forceLockedUncertain()
			}
			return ErrStaleSession
		}
		m.wipeKeyLocked()
		m.dataKey = append([]byte(nil), targetKey...)
		m.enabled = true
		m.state = StateUnlocked
		if m.session == 0 {
			m.session = 1
		}
		m.mu.Unlock()
		m.keyMu.Unlock()
		return nil
	}
	return errors.New("并发密钥变更过多，请重试开启应用锁")
}

// ChangePassword 验证原密码后用新密码重新包装同一数据密钥，并回读验证。
func (m *Manager) ChangePassword(oldPassword, newPassword string) error {
	if newPassword == "" {
		return ErrEmptyPassword
	}
	m.mu.Lock()
	if m.needsResetCompletion {
		m.mu.Unlock()
		return ErrResetIncomplete
	}
	if !m.enabled {
		m.mu.Unlock()
		return ErrNotEnabled
	}
	if m.state != StateUnlocked {
		m.mu.Unlock()
		return ErrLocked
	}
	myEpoch := m.verifyEpoch
	mySession := m.session
	secrets := m.secrets
	keyName := m.keychainKey
	params := m.kdfParams
	m.mu.Unlock()

	prevRaw, err := secrets.Get(keyName)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return ErrCorruptedEnvelope
		}
		return fmt.Errorf("%w：%v", ErrKeychainUnavailable, err)
	}
	prevEnv, err := parseEnvelope(prevRaw)
	if err != nil {
		return err
	}
	if prevEnv.Mode != modePasswordWrapped {
		return ErrCorruptedEnvelope
	}
	dataKey, err := unwrapDataKey(prevEnv, oldPassword)
	if err != nil {
		return err
	}
	defer clear(dataKey)

	nextRaw, err := encodeWrappedEnvelope(dataKey, newPassword, params)
	if err != nil {
		return err
	}

	m.mu.Lock()
	if m.staleOpLocked(myEpoch, mySession) {
		m.mu.Unlock()
		return ErrStaleSession
	}
	m.mu.Unlock()

	if err := secrets.Set(keyName, nextRaw); err != nil {
		return fmt.Errorf("更新钥匙串密钥失败：%w", err)
	}
	if err := verifyWrappedReadBack(secrets, keyName, newPassword, dataKey); err != nil {
		rbErr := rollbackSecret(secrets, keyName, true, prevRaw)
		if rbErr != nil {
			m.forceLockedUncertain()
			return fmt.Errorf("新密码密钥核验失败（%v），且恢复旧密钥失败（%v），已保持锁定", err, rbErr)
		}
		return fmt.Errorf("新密码密钥核验失败，已保留原密码：%w", err)
	}

	m.mu.Lock()
	stale := m.staleOpLocked(myEpoch, mySession)
	m.mu.Unlock()
	if stale {
		if rbErr := rollbackSecret(secrets, keyName, true, prevRaw); rbErr != nil {
			m.forceLockedUncertain()
		}
		return ErrStaleSession
	}
	return nil
}

// Disable 验证原密码后关闭应用锁，保留加密数据密钥供记录继续加密保存。
func (m *Manager) Disable(oldPassword string) error {
	m.mu.Lock()
	if m.needsResetCompletion {
		m.mu.Unlock()
		return ErrResetIncomplete
	}
	if !m.enabled {
		m.mu.Unlock()
		return ErrNotEnabled
	}
	if m.state != StateUnlocked {
		m.mu.Unlock()
		return ErrLocked
	}
	myEpoch := m.verifyEpoch
	mySession := m.session
	secrets := m.secrets
	keyName := m.keychainKey
	m.mu.Unlock()

	prevRaw, err := secrets.Get(keyName)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return ErrCorruptedEnvelope
		}
		return fmt.Errorf("%w：%v", ErrKeychainUnavailable, err)
	}
	prevEnv, err := parseEnvelope(prevRaw)
	if err != nil {
		return err
	}
	if prevEnv.Mode != modePasswordWrapped {
		return ErrCorruptedEnvelope
	}
	dataKey, err := unwrapDataKey(prevEnv, oldPassword)
	if err != nil {
		return err
	}
	defer clear(dataKey)

	plainRaw, err := encodePlainEnvelope(dataKey)
	if err != nil {
		return err
	}

	// 若验证原密码期间触发了休眠或快速锁定，严禁解除钥匙串密码保护或重新解锁！
	m.mu.Lock()
	if m.staleOpLocked(myEpoch, mySession) {
		m.mu.Unlock()
		return ErrStaleSession
	}
	m.mu.Unlock()

	if err := secrets.Set(keyName, plainRaw); err != nil {
		return fmt.Errorf("更新钥匙串密钥失败：%w", err)
	}
	if err := verifyPlainReadBack(secrets, keyName, dataKey); err != nil {
		rbErr := rollbackSecret(secrets, keyName, true, prevRaw)
		if rbErr != nil {
			m.forceLockedUncertain()
			return fmt.Errorf("关闭应用锁核验失败（%v），且恢复原密钥失败（%v），已保持锁定", err, rbErr)
		}
		return fmt.Errorf("关闭应用锁核验失败，已保持开启：%w", err)
	}

	if err := m.writeAndVerifyDiskState(diskState{Enabled: false}); err != nil {
		rbErr := rollbackSecret(secrets, keyName, true, prevRaw)
		if rbErr != nil {
			m.forceLockedUncertain()
			return fmt.Errorf("更新应用锁标记失败（%v），且恢复原密钥失败（%v），已保持锁定", err, rbErr)
		}
		return fmt.Errorf("更新应用锁标记失败，已保持开启：%w", err)
	}

	m.mu.Lock()
	if m.staleOpLocked(myEpoch, mySession) {
		m.mu.Unlock()
		// 并发锁定已发生：必须立即恢复受密码保护的钥匙串条目与启用标记，绝不重新解锁。
		rbErr := rollbackSecret(secrets, keyName, true, prevRaw)
		_ = m.writeAndVerifyDiskState(diskState{Enabled: true})
		if rbErr != nil {
			m.forceLockedUncertain()
		}
		return ErrStaleSession
	}
	m.wipeKeyLocked()
	m.dataKey = append([]byte(nil), dataKey...)
	m.enabled = false
	m.state = StateDisabled
	m.mu.Unlock()
	return nil
}

// ForceLockUncertain 在外部回滚结果不明时强制把应用锁、记录模块与会话切换为锁定状态。
func (m *Manager) ForceLockUncertain() {
	m.forceLockedUncertain()
}

// Reset 在用户明确确认后清空受保护数据、临时文件和旧密钥，完成后解除锁定并通知观察者新会话。
// 若数据目录不可用，拒绝跳过清理就删除钥匙串密钥；若中途失败或中断，保留重置进度并保持锁定。
func (m *Manager) Reset(extraCleaner func() error) error {
	m.mu.Lock()
	if m.dataDir == "" {
		m.mu.Unlock()
		return errors.New("无法确定应用数据目录，无法在不清理本地数据的情况下重置密钥")
	}
	m.verifyEpoch++
	m.activeVerifyToken = 0
	m.wipeKeyLocked()
	m.state = StateLocked
	m.enabled = true
	m.needsResetCompletion = true
	m.session++
	sess := m.session
	observers := m.copyObserversLocked()
	secrets := m.secrets
	keyName := m.keychainKey
	m.mu.Unlock()

	// 先让所有观察者使旧会话和内存明文立即失效。
	for _, obs := range observers {
		if obs.OnLocked != nil {
			obs.OnLocked(sess)
		}
	}

	// 持久化重置进度：即使进程在清理中途崩溃，重启也必须继续清理且禁止读取旧数据。
	if err := m.writeAndVerifyDiskState(diskState{Enabled: true, ResetInProgress: true}); err != nil {
		return fmt.Errorf("无法记录重置进度：%w", err)
	}

	// 调用各模块清理受保护数据与临时文件。
	for _, obs := range observers {
		if obs.OnReset != nil {
			if err := obs.OnReset(sess); err != nil {
				return fmt.Errorf("清理受保护数据失败：%w", err)
			}
		}
	}
	if extraCleaner != nil {
		if err := extraCleaner(); err != nil {
			return fmt.Errorf("清理受保护数据失败：%w", err)
		}
	}

	// 删除钥匙串旧密钥条目。
	if err := secrets.Delete(keyName); err != nil && !errors.Is(err, mygo.ErrSecretNotFound) {
		return fmt.Errorf("删除旧密钥失败：%w", err)
	}

	// 清除重置进度并标记为已关闭。
	if err := m.writeAndVerifyDiskState(diskState{Enabled: false, ResetInProgress: false}); err != nil {
		return fmt.Errorf("完成重置状态写入失败：%w", err)
	}

	m.mu.Lock()
	m.wipeKeyLocked()
	m.enabled = false
	m.needsResetCompletion = false
	m.state = StateDisabled
	m.failedAttempts = 0
	m.lockedUntil = time.Time{}
	m.session++
	newSess := m.session
	observers = m.copyObserversLocked()
	m.mu.Unlock()

	// 通知记录模块等观察者退出锁定态并绑定新会话，使重置后无需重启即可重新启用历史和收藏。
	for _, obs := range observers {
		if obs.OnUnlocked != nil {
			obs.OnUnlocked(newSess)
		}
	}
	return nil
}

// Encrypt 使用当前已解锁会话的数据密钥加密明文；未解锁或会话已过期时拒绝操作。
// 首次懒初始化密钥时在 keyMu 下访问钥匙串，不长时间持有主互斥锁 m.mu，避免阻塞锁定。
func (m *Manager) Encrypt(session uint64, aad, plaintext []byte) ([]byte, error) {
	key, err := m.resolveActiveKey(session, true)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return encryptPayload(key, aad, plaintext)
}

// Decrypt 使用当前已解锁会话的数据密钥解密密文；未解锁或会话已过期时拒绝操作。
func (m *Manager) Decrypt(session uint64, aad, ciphertext []byte) ([]byte, error) {
	key, err := m.resolveActiveKey(session, false)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return decryptPayload(key, aad, ciphertext)
}

func (m *Manager) resolveActiveKey(session uint64, allowCreate bool) ([]byte, error) {
	// 快速路径：内存中已有数据密钥，直接复制并在锁外执行 AES-GCM。
	m.mu.Lock()
	if err := m.checkSessionAllowedLocked(session); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if len(m.dataKey) == dataKeySize {
		keyCopy := append([]byte(nil), m.dataKey...)
		m.mu.Unlock()
		return keyCopy, nil
	}
	if m.state != StateDisabled {
		m.mu.Unlock()
		return nil, ErrLocked
	}
	m.mu.Unlock()

	// 慢速路径：在 keyMu 下访问钥匙串（与 Enable 互斥但不持有 m.mu），确保首次写入和开启应用锁共用同一把密钥。
	m.keyMu.Lock()
	defer m.keyMu.Unlock()

	m.mu.Lock()
	if err := m.checkSessionAllowedLocked(session); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	if len(m.dataKey) == dataKeySize {
		keyCopy := append([]byte(nil), m.dataKey...)
		m.mu.Unlock()
		return keyCopy, nil
	}
	if m.state != StateDisabled {
		m.mu.Unlock()
		return nil, ErrLocked
	}
	secrets := m.secrets
	keyName := m.keychainKey
	hasProtected := m.hasProtectedFiles()
	var pendingCopy []byte
	if len(m.pendingInitKey) == dataKeySize {
		pendingCopy = append([]byte(nil), m.pendingInitKey...)
	}
	m.mu.Unlock()
	defer clear(pendingCopy)

	raw, err := secrets.Get(keyName)
	if err == nil {
		env, parseErr := parseEnvelope(raw)
		if parseErr != nil {
			return nil, parseErr
		}
		if env.Mode != modePlainKey {
			// 钥匙串已被加密保护，立即锁定防止绕过。
			m.mu.Lock()
			m.enabled = true
			m.state = StateLocked
			m.wipeKeyLocked()
			m.mu.Unlock()
			return nil, ErrLocked
		}
		key, extErr := extractPlainKey(env)
		if extErr != nil {
			return nil, extErr
		}
		m.mu.Lock()
		if checkErr := m.checkSessionAllowedLocked(session); checkErr != nil {
			m.mu.Unlock()
			clear(key)
			return nil, checkErr
		}
		m.dataKey = key
		keyCopy := append([]byte(nil), key...)
		m.mu.Unlock()
		return keyCopy, nil
	}
	if !errors.Is(err, mygo.ErrSecretNotFound) {
		return nil, fmt.Errorf("%w：%v", ErrKeychainUnavailable, err)
	}
	if !allowCreate {
		return nil, mygo.ErrSecretNotFound
	}
	if hasProtected {
		return nil, ErrProtectedDataMissingKey
	}

	// 若同时有 Enable 正在为首次使用生成候选密钥，直接复用同一把密钥，避免产生两把密钥导致丢失记录。
	var key []byte
	if len(pendingCopy) == dataKeySize {
		key = append([]byte(nil), pendingCopy...)
	} else {
		var randErr error
		key, randErr = randomBytes(dataKeySize)
		if randErr != nil {
			return nil, randErr
		}
	}
	plainRaw, err := encodePlainEnvelope(key)
	if err != nil {
		clear(key)
		return nil, err
	}
	if err := secrets.Set(keyName, plainRaw); err != nil {
		clear(key)
		return nil, fmt.Errorf("保存数据密钥到钥匙串失败：%w", err)
	}
	if err := verifyPlainReadBack(secrets, keyName, key); err != nil {
		_ = secrets.Delete(keyName)
		clear(key)
		return nil, fmt.Errorf("核验数据密钥失败：%w", err)
	}
	m.mu.Lock()
	if checkErr := m.checkSessionAllowedLocked(session); checkErr != nil {
		m.mu.Unlock()
		clear(key)
		return nil, checkErr
	}
	m.dataKey = key
	keyCopy := append([]byte(nil), key...)
	m.mu.Unlock()
	return keyCopy, nil
}

func (m *Manager) checkSessionAllowedLocked(session uint64) error {
	if m.needsResetCompletion {
		return ErrResetIncomplete
	}
	if m.state == StateLocked || m.state == StateVerifying {
		return ErrLocked
	}
	if session == 0 || session != m.session {
		return ErrStaleSession
	}
	return nil
}

func (m *Manager) forceLockedUncertain() {
	m.mu.Lock()
	m.verifyEpoch++
	m.activeVerifyToken = 0
	m.wipeKeyLocked()
	m.enabled = true
	m.state = StateLocked
	m.session++
	sess := m.session
	observers := m.copyObserversLocked()
	m.mu.Unlock()

	for _, obs := range observers {
		if obs.OnLocked != nil {
			obs.OnLocked(sess)
		}
		if obs.OnUncertainLock != nil {
			obs.OnUncertainLock(sess)
		}
	}
}

func verifyWrappedReadBack(secrets SecretStore, keyName, password string, expectedKey []byte) error {
	raw, err := secrets.Get(keyName)
	if err != nil {
		return err
	}
	env, err := parseEnvelope(raw)
	if err != nil {
		return err
	}
	if env.Mode != modePasswordWrapped || env.Key != "" {
		return errors.New("回读条目仍含未保护密钥")
	}
	got, err := unwrapDataKey(env, password)
	if err != nil {
		return err
	}
	defer clear(got)
	if !keysEqual(got, expectedKey) {
		return errors.New("回读密钥与原数据密钥不一致")
	}
	return nil
}

func verifyPlainReadBack(secrets SecretStore, keyName string, expectedKey []byte) error {
	raw, err := secrets.Get(keyName)
	if err != nil {
		return err
	}
	env, err := parseEnvelope(raw)
	if err != nil {
		return err
	}
	if env.Mode != modePlainKey {
		return errors.New("回读条目保护方式不正确")
	}
	got, err := extractPlainKey(env)
	if err != nil {
		return err
	}
	defer clear(got)
	if !keysEqual(got, expectedKey) {
		return errors.New("回读密钥与原数据密钥不一致")
	}
	return nil
}

func rollbackSecret(secrets SecretStore, keyName string, prevExisted bool, prevRaw []byte) error {
	if !prevExisted {
		err := secrets.Delete(keyName)
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return nil
		}
		return err
	}
	return secrets.Set(keyName, prevRaw)
}
