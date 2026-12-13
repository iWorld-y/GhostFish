package library

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ghostfish/internal/applock"

	"github.com/egoist/mygo"
)

const (
	// HistoryFileName 是历史记录加密文件名。
	HistoryFileName = "history.enc"
	// BookmarksFileName 是收藏夹加密文件名。
	BookmarksFileName = "bookmarks.enc"
	// CleanupStateFileName 记录尚未完成清理的类别。
	CleanupStateFileName = "library-cleanup.json"

	// MaxHistoryEntries 是历史记录最多保留的不同规范网址数量。
	MaxHistoryEntries = 500

	fileFormatVersion = 1
	cleanupVersion    = 1
)

var (
	historyAAD   = []byte("ghostfish:library:v1:history")
	bookmarksAAD = []byte("ghostfish:library:v1:bookmarks")

	// ErrDisabled 表示对应记录功能尚未开启。
	ErrDisabled = errors.New("功能未开启")
	// ErrPendingCleanup 表示该类别上次关闭清理尚未完成，完成前禁止重新开启或读取。
	ErrPendingCleanup = errors.New("上次清空尚未完成，请先重试清理")
	// ErrCorrupted 表示密文损坏或类型不匹配，原文件已保留。
	ErrCorrupted = errors.New("记录文件损坏或校验失败，已保留原文件")
	// ErrInvalidURL 表示网址不符合记录规则。
	ErrInvalidURL = errors.New("当前网页不可保存")
	// ErrEmptyTitle 表示收藏名称不能为空。
	ErrEmptyTitle = errors.New("收藏名称不能为空")
	// ErrNotFound 表示未找到指定条目。
	ErrNotFound = errors.New("未找到对应记录")
	// ErrNoDataDir 表示数据目录不可用，无法执行磁盘持久化或清理。
	ErrNoDataDir = errors.New("数据目录不可用")
	// ErrStaleEpoch 表示任务入队后对应类别已被关闭、清空、重置或重新锁定，已拒绝写入。
	ErrStaleEpoch = errors.New("记录状态已变更")
)

// CryptoProvider 抽象应用锁提供的受会话约束的加解密能力。
type CryptoProvider interface {
	Session() uint64
	IsLocked() bool
	Encrypt(session uint64, aad, plaintext []byte) ([]byte, error)
	Decrypt(session uint64, aad, ciphertext []byte) ([]byte, error)
}

// HistoryEntry 是一条去重后的浏览历史记录。
type HistoryEntry struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	VisitedAt int64  `json:"visited_at"`
}

// BookmarkEntry 是一条用户手动保存的收藏。
type BookmarkEntry struct {
	URL       string `json:"url"`
	Title     string `json:"title"`
	CreatedAt int64  `json:"created_at"`
}

type historyFile struct {
	Version int            `json:"version"`
	Entries []HistoryEntry `json:"entries"`
}

type bookmarkFile struct {
	Version int             `json:"version"`
	Entries []BookmarkEntry `json:"entries"`
}

type cleanupDiskState struct {
	Version          int  `json:"version"`
	PendingHistory   bool `json:"pending_history,omitempty"`
	PendingBookmarks bool `json:"pending_bookmarks,omitempty"`
}

// Options 配置历史与收藏管理器。
type Options struct {
	DataDir          string
	Crypto           CryptoProvider
	HistoryEnabled   bool
	BookmarksEnabled bool
	Now              func() time.Time
	// RemoveFile 仅供测试注入删除故障，默认使用 os.Remove。
	RemoveFile func(string) error
	// WriteTempFile 仅供测试注入写入故障。
	WriteTempFile func(path string, data []byte) error
	// RenameFile 仅供测试注入替换故障，默认使用 os.Rename。
	RenameFile func(oldPath, newPath string) error
}

// Manager 分别维护历史记录和收藏夹的内存视图、加密持久化与独立清理。
type Manager struct {
	mu      sync.Mutex
	writeMu sync.Mutex

	dataDir       string
	crypto        CryptoProvider
	now           func() time.Time
	removeFile    func(string) error
	writeTempFile func(path string, data []byte) error
	renameFile    func(oldPath, newPath string) error

	locked  bool
	session uint64

	historyEnabled   bool
	bookmarksEnabled bool
	pendingHistory   bool
	pendingBookmarks bool

	historyEpoch   uint64
	bookmarksEpoch uint64

	history      []HistoryEntry
	bookmarks    []BookmarkEntry
	historyErr   error
	bookmarksErr error
	nextVisitID  uint64
	visitByURL   map[string]uint64
	onChange     func()
}

// New 创建历史与收藏管理器并读取待清理标记。
func New(opts Options) *Manager {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	removeFn := opts.RemoveFile
	if removeFn == nil {
		removeFn = os.Remove
	}
	renameFn := opts.RenameFile
	if renameFn == nil {
		renameFn = os.Rename
	}
	writeTmpFn := opts.WriteTempFile
	if writeTmpFn == nil {
		writeTmpFn = writePrivateFile
	}
	m := &Manager{
		dataDir:          opts.DataDir,
		crypto:           opts.Crypto,
		now:              now,
		removeFile:       removeFn,
		writeTempFile:    writeTmpFn,
		renameFile:       renameFn,
		historyEnabled:   opts.HistoryEnabled,
		bookmarksEnabled: opts.BookmarksEnabled,
		historyEpoch:     1,
		bookmarksEpoch:   1,
		visitByURL:       make(map[string]uint64),
	}
	if opts.Crypto != nil {
		m.locked = opts.Crypto.IsLocked()
		m.session = opts.Crypto.Session()
	}
	m.loadPendingCleanupState()
	// 若存在未完成清理的类别，启动时自动强制关闭并隔离，待用户重试完成后才允许重新开启。
	if m.pendingHistory {
		m.historyEnabled = false
	}
	if m.pendingBookmarks {
		m.bookmarksEnabled = false
	}
	return m
}

// SetOnChange 注册列表变更通知（用于同步所有标签星标与列表界面）。
func (m *Manager) SetOnChange(fn func()) {
	m.mu.Lock()
	m.onChange = fn
	m.mu.Unlock()
}

func (m *Manager) notifyChange() {
	m.mu.Lock()
	fn := m.onChange
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// HistoryEnabled 返回历史记录当前是否开启。
func (m *Manager) HistoryEnabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.historyEnabled && !m.pendingHistory
}

// BookmarksEnabled 返回收藏夹当前是否开启。
func (m *Manager) BookmarksEnabled() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.bookmarksEnabled && !m.pendingBookmarks
}

// EnabledStates 原子返回两类记录当前的实际启用状态。
func (m *Manager) EnabledStates() (historyEnabled, bookmarksEnabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.historyEnabled && !m.pendingHistory, m.bookmarksEnabled && !m.pendingBookmarks
}

// HistoryEpoch 返回当前历史记录开关代次以及是否允许记录，用于排除跨开关或跨锁定的导航事件。
func (m *Manager) HistoryEpoch() (epoch uint64, enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		return m.historyEpoch, false
	}
	return m.historyEpoch, m.historyEnabled && !m.pendingHistory && m.historyErr == nil
}

// BookmarksEpoch 返回当前收藏夹开关代次以及是否允许操作，用于排除跨开关或跨锁定的异步请求。
func (m *Manager) BookmarksEpoch() (epoch uint64, enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		return m.bookmarksEpoch, false
	}
	return m.bookmarksEpoch, m.bookmarksEnabled && !m.pendingBookmarks && m.bookmarksErr == nil
}

// Snapshot 原子返回当前会话编号与两类记录代次，用于约束后台异步初始加载不覆盖新会话。
func (m *Manager) Snapshot() (session, historyEpoch, bookmarksEpoch uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crypto != nil && !m.locked && !m.crypto.IsLocked() {
		m.session = m.crypto.Session()
	}
	return m.session, m.historyEpoch, m.bookmarksEpoch
}

// PendingCleanup 返回各类别是否存在未完成的清空清理。
func (m *Manager) PendingCleanup() (historyPending, bookmarksPending bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pendingHistory, m.pendingBookmarks
}

// LoadErrors 返回两类文件当前的读取错误（如密文损坏或钥匙串不可用）。
func (m *Manager) LoadErrors() (historyErr, bookmarksErr error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.historyErr, m.bookmarksErr
}

// Observer 返回可注册到 applock.Manager 的生命周期观察者。
func (m *Manager) Observer() applock.Observer {
	return applock.Observer{
		OnLocked:   m.OnLocked,
		OnUnlocked: m.OnUnlocked,
		OnReset:    m.OnReset,
	}
}

// OnLocked 在应用锁定时立即停止读写并清除内存中的明文列表，保留磁盘密文。
func (m *Manager) OnLocked(session uint64) {
	m.mu.Lock()
	m.locked = true
	m.session = session
	m.historyEpoch++
	m.bookmarksEpoch++
	m.wipeMemoryLocked(true, true)
	m.mu.Unlock()
	m.notifyChange()
}

// OnUnlocked 在应用解锁或重置完成后更新会话编号并仅读取已开启且未处于待清理状态的类别。
func (m *Manager) OnUnlocked(session uint64) {
	m.mu.Lock()
	m.locked = false
	m.session = session
	m.mu.Unlock()
	_ = m.Reload()
	m.notifyChange()
}

// OnReset 在忘记密码确认重置时清理两类记录和临时文件，不论开关当前取值如何。
func (m *Manager) OnReset(session uint64) error {
	m.mu.Lock()
	m.locked = true
	m.session = session
	m.mu.Unlock()
	return m.ClearCategories(true, true)
}

// Reload 在未锁定时读取已开启且未待清理的历史与收藏密文。
func (m *Manager) Reload() error {
	_, err := m.ReloadForSnapshot(0, 0, 0)
	return err
}

// ReloadForSnapshot 按入队时捕获的会话和类别代次异步读取密文；
// 若会话已切换或类别代次已变化，拒绝覆写新会话，并在实际更新内存后触发界面刷新通知。
func (m *Manager) ReloadForSnapshot(expectedSession, expectedHistEpoch, expectedBookEpoch uint64) (bool, error) {
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.locked = true
		m.wipeMemoryLocked(true, true)
		m.mu.Unlock()
		return false, applock.ErrLocked
	}
	if m.crypto != nil {
		curSess := m.crypto.Session()
		if expectedSession != 0 && curSess != expectedSession {
			m.mu.Unlock()
			return false, nil
		}
		m.session = curSess
	}
	if expectedSession != 0 && m.session != expectedSession {
		m.mu.Unlock()
		return false, nil
	}
	sess := m.session
	loadHist := m.historyEnabled && !m.pendingHistory && (expectedHistEpoch == 0 || m.historyEpoch == expectedHistEpoch)
	loadBook := m.bookmarksEnabled && !m.pendingBookmarks && (expectedBookEpoch == 0 || m.bookmarksEpoch == expectedBookEpoch)
	histEpoch := m.historyEpoch
	bookEpoch := m.bookmarksEpoch
	m.mu.Unlock()

	var firstErr error
	updated := false
	if loadHist {
		entries, err := m.readHistoryFile(sess)
		m.mu.Lock()
		if !m.locked && (m.crypto == nil || (!m.crypto.IsLocked() && m.crypto.Session() == sess)) &&
			m.session == sess && m.historyEpoch == histEpoch && m.historyEnabled && !m.pendingHistory {
			if err != nil {
				m.history = nil
				m.historyErr = err
				firstErr = err
			} else {
				m.history = entries
				m.historyErr = nil
			}
			updated = true
		}
		m.mu.Unlock()
	}
	if loadBook {
		entries, err := m.readBookmarksFile(sess)
		m.mu.Lock()
		if !m.locked && (m.crypto == nil || (!m.crypto.IsLocked() && m.crypto.Session() == sess)) &&
			m.session == sess && m.bookmarksEpoch == bookEpoch && m.bookmarksEnabled && !m.pendingBookmarks {
			if err != nil {
				m.bookmarks = nil
				m.bookmarksErr = err
				if firstErr == nil {
					firstErr = err
				}
			} else {
				m.bookmarks = entries
				m.bookmarksErr = nil
			}
			updated = true
		}
		m.mu.Unlock()
	}
	if updated {
		m.notifyChange()
	}
	return updated, firstErr
}

// BeginCleanup 先将待清理标记持久化到磁盘，再使对应类别的旧代次与内存数据失效。
// 必须在写入 state.json 关闭开关之前调用，避免中途崩溃后重启重读旧密文。
func (m *Manager) BeginCleanup(clearHistory, clearBookmarks bool) error {
	if !clearHistory && !clearBookmarks {
		return nil
	}
	if m.dataDir == "" {
		return ErrNoDataDir
	}
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	m.mu.Lock()
	ds := cleanupDiskState{
		Version:          cleanupVersion,
		PendingHistory:   m.pendingHistory || clearHistory,
		PendingBookmarks: m.pendingBookmarks || clearBookmarks,
	}
	m.mu.Unlock()

	// 先落盘待清理标记；若落盘失败，不改动内存状态，也不报告清理开始。
	if err := m.savePendingCleanupState(ds); err != nil {
		return fmt.Errorf("记录待清理状态失败：%w", err)
	}

	m.mu.Lock()
	if clearHistory {
		m.pendingHistory = true
		m.historyEnabled = false
		m.historyEpoch++
		m.wipeMemoryLocked(true, false)
	}
	if clearBookmarks {
		m.pendingBookmarks = true
		m.bookmarksEnabled = false
		m.bookmarksEpoch++
		m.wipeMemoryLocked(false, true)
	}
	m.mu.Unlock()
	m.notifyChange()
	return nil
}

// EnableCategories 启用指定类别（禁止启用处于待清理状态的类别），并加载已有密文。
func (m *Manager) EnableCategories(enableHistory, enableBookmarks bool) error {
	m.mu.Lock()
	if enableHistory && m.pendingHistory {
		m.mu.Unlock()
		return fmt.Errorf("历史记录：%w", ErrPendingCleanup)
	}
	if enableBookmarks && m.pendingBookmarks {
		m.mu.Unlock()
		return fmt.Errorf("收藏夹：%w", ErrPendingCleanup)
	}
	changed := false
	if enableHistory && !m.historyEnabled {
		m.historyEnabled = true
		m.historyEpoch++
		m.history = nil
		m.historyErr = nil
		m.visitByURL = make(map[string]uint64)
		changed = true
	}
	if enableBookmarks && !m.bookmarksEnabled {
		m.bookmarksEnabled = true
		m.bookmarksEpoch++
		m.bookmarks = nil
		m.bookmarksErr = nil
		changed = true
	}
	m.mu.Unlock()

	if changed && !m.isLockedNow() {
		_ = m.Reload()
	}
	if changed {
		m.notifyChange()
	}
	return nil
}

// ApplyToggleChange 在用户保存设置开关后执行开启或确认后的独立清空。
// 存在未完成清理的类别在清理成功前禁止重新开启。
func (m *Manager) ApplyToggleChange(nextHistory, nextBookmarks bool) error {
	m.mu.Lock()
	if nextHistory && m.pendingHistory {
		m.mu.Unlock()
		return fmt.Errorf("历史记录：%w", ErrPendingCleanup)
	}
	if nextBookmarks && m.pendingBookmarks {
		m.mu.Unlock()
		return fmt.Errorf("收藏夹：%w", ErrPendingCleanup)
	}
	clearHist := m.historyEnabled && !nextHistory
	clearBook := m.bookmarksEnabled && !nextBookmarks
	enableHist := !m.historyEnabled && nextHistory
	enableBook := !m.bookmarksEnabled && nextBookmarks
	m.mu.Unlock()

	var clearErr error
	if clearHist || clearBook {
		clearErr = m.ClearCategories(clearHist, clearBook)
	}
	// 即使其中一类清理失败，另一类若为开启请求仍可独立生效（但不得掩盖清理错误）。
	if enableHist || enableBook {
		if err := m.EnableCategories(enableHist, enableBook); err != nil && clearErr == nil {
			return err
		}
	}
	return clearErr
}

// ClearCategories 先持久记录待清理类别、使旧写入任务失效、清理内存，再串行删除加密文件与临时文件。
func (m *Manager) ClearCategories(clearHistory, clearBookmarks bool) error {
	if !clearHistory && !clearBookmarks {
		return nil
	}
	if err := m.BeginCleanup(clearHistory, clearBookmarks); err != nil {
		return err
	}
	return m.RetryPendingCleanup()
}

// RetryPendingCleanup 重试并完成所有尚未清理完毕的类别，不影响另一类已开启数据。
// 仅在磁盘待清理标记更新或移除成功后，才清除内存中的 pending 标志。
func (m *Manager) RetryPendingCleanup() error {
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	m.mu.Lock()
	needHist := m.pendingHistory
	needBook := m.pendingBookmarks
	m.mu.Unlock()

	if !needHist && !needBook {
		return nil
	}
	if m.dataDir == "" {
		return ErrNoDataDir
	}

	var errs []string
	nextPendingHist := needHist
	nextPendingBook := needBook

	if needHist {
		if err := m.removeCategoryFiles(HistoryFileName); err != nil {
			errs = append(errs, fmt.Sprintf("清理历史记录失败：%v", err))
		} else {
			nextPendingHist = false
		}
	}
	if needBook {
		if err := m.removeCategoryFiles(BookmarksFileName); err != nil {
			errs = append(errs, fmt.Sprintf("清理收藏夹失败：%v", err))
		} else {
			nextPendingBook = false
		}
	}

	ds := cleanupDiskState{
		Version:          cleanupVersion,
		PendingHistory:   nextPendingHist,
		PendingBookmarks: nextPendingBook,
	}
	// 必须先持久化更新/移除磁盘标记，成功后才清除内存中的 pending 标志，
	// 避免磁盘旧标记残留导致后续重启误清或提前允许重开。
	if err := m.savePendingCleanupState(ds); err != nil {
		errs = append(errs, fmt.Sprintf("更新清理状态失败：%v", err))
	} else {
		m.mu.Lock()
		m.pendingHistory = nextPendingHist
		m.pendingBookmarks = nextPendingBook
		m.mu.Unlock()
	}

	m.notifyChange()
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "；"))
	}
	return nil
}

func (m *Manager) wipeMemoryLocked(clearHistory, clearBookmarks bool) {
	if clearHistory {
		for i := range m.history {
			m.history[i] = HistoryEntry{}
		}
		m.history = nil
		m.historyErr = nil
		clear(m.visitByURL)
	}
	if clearBookmarks {
		for i := range m.bookmarks {
			m.bookmarks[i] = BookmarkEntry{}
		}
		m.bookmarks = nil
		m.bookmarksErr = nil
	}
}

func (m *Manager) isLockedNow() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.locked || (m.crypto != nil && m.crypto.IsLocked())
}

func (m *Manager) filePath(name string) string {
	if m.dataDir == "" {
		return ""
	}
	return filepath.Join(m.dataDir, name)
}

func (m *Manager) cleanupStatePath() string {
	return m.filePath(CleanupStateFileName)
}

func (m *Manager) loadPendingCleanupState() {
	path := m.cleanupStatePath()
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var ds cleanupDiskState
	if err := json.Unmarshal(raw, &ds); err != nil || ds.Version != cleanupVersion {
		return
	}
	m.pendingHistory = ds.PendingHistory
	m.pendingBookmarks = ds.PendingBookmarks
}

func (m *Manager) savePendingCleanupState(ds cleanupDiskState) error {
	path := m.cleanupStatePath()
	if path == "" {
		return ErrNoDataDir
	}
	if !ds.PendingHistory && !ds.PendingBookmarks {
		if err := m.removeFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(m.dataDir, 0o700); err != nil {
		return err
	}
	ds.Version = cleanupVersion
	data, err := json.MarshalIndent(ds, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := m.writeTempFile(tmp, data); err != nil {
		return err
	}
	if err := m.renameFile(tmp, path); err != nil {
		_ = m.removeFile(tmp)
		return err
	}
	return nil
}

func (m *Manager) removeCategoryFiles(baseName string) error {
	if m.dataDir == "" {
		return ErrNoDataDir
	}
	target := filepath.Join(m.dataDir, baseName)
	if err := m.removeFile(target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(m.dataDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	prefix := baseName + ".tmp"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			if err := m.removeFile(filepath.Join(m.dataDir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func (m *Manager) readHistoryFile(session uint64) ([]HistoryEntry, error) {
	plain, exists, err := m.readEncryptedFile(session, HistoryFileName, historyAAD)
	if err != nil || !exists {
		return nil, err
	}
	var f historyFile
	if err := json.Unmarshal(plain, &f); err != nil || f.Version != fileFormatVersion {
		return nil, ErrCorrupted
	}
	return f.Entries, nil
}

func (m *Manager) readBookmarksFile(session uint64) ([]BookmarkEntry, error) {
	plain, exists, err := m.readEncryptedFile(session, BookmarksFileName, bookmarksAAD)
	if err != nil || !exists {
		return nil, err
	}
	var f bookmarkFile
	if err := json.Unmarshal(plain, &f); err != nil || f.Version != fileFormatVersion {
		return nil, ErrCorrupted
	}
	return f.Entries, nil
}

func (m *Manager) readEncryptedFile(session uint64, fileName string, aad []byte) ([]byte, bool, error) {
	path := m.filePath(fileName)
	if path == "" {
		return nil, false, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	if m.crypto == nil {
		return nil, true, applock.ErrKeychainUnavailable
	}
	plain, err := m.crypto.Decrypt(session, aad, raw)
	if err != nil {
		if errors.Is(err, applock.ErrDecryptFailed) || errors.Is(err, mygo.ErrSecretNotFound) {
			return nil, true, fmt.Errorf("%w：%v", ErrCorrupted, err)
		}
		return nil, true, err
	}
	return plain, true, nil
}

// writeCategoryEncrypted 串行加密并原子替换密文文件；提交前复查锁会话与类别代次，防止迟到任务恢复已删数据。
func (m *Manager) writeCategoryEncrypted(isHistory bool, session, epoch uint64, payload any) error {
	if m.dataDir == "" {
		return ErrNoDataDir
	}
	if m.crypto == nil {
		return applock.ErrKeychainUnavailable
	}
	m.writeMu.Lock()
	defer m.writeMu.Unlock()

	if err := m.verifyWriteStillValid(isHistory, session, epoch); err != nil {
		return err
	}
	plain, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	defer clear(plain)

	fileName, aad := BookmarksFileName, bookmarksAAD
	if isHistory {
		fileName, aad = HistoryFileName, historyAAD
	}
	ciphertext, err := m.crypto.Encrypt(session, aad, plain)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.dataDir, 0o700); err != nil {
		return err
	}
	rnd := make([]byte, 6)
	_, _ = rand.Read(rnd)
	target := filepath.Join(m.dataDir, fileName)
	tmp := target + ".tmp." + hex.EncodeToString(rnd)

	// 临时文件只写入密文且仅限当前用户读写（0600）。
	if err := m.writeTempFile(tmp, ciphertext); err != nil {
		_ = m.removeFile(tmp)
		return err
	}
	// 原子替换前再次复查解锁和类别代次，确保锁定、关闭或重置后绝不落盘。
	if err := m.verifyWriteStillValid(isHistory, session, epoch); err != nil {
		_ = m.removeFile(tmp)
		return err
	}
	if err := m.renameFile(tmp, target); err != nil {
		_ = m.removeFile(tmp)
		return err
	}
	return nil
}

func (m *Manager) verifyWriteStillValid(isHistory bool, session, epoch uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		return applock.ErrLocked
	}
	if m.session != session {
		return applock.ErrStaleSession
	}
	if isHistory {
		if !m.historyEnabled || m.pendingHistory || m.historyEpoch != epoch {
			return applock.ErrStaleSession
		}
	} else {
		if !m.bookmarksEnabled || m.pendingBookmarks || m.bookmarksEpoch != epoch {
			return applock.ErrStaleSession
		}
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	syncErr := f.Sync()
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
