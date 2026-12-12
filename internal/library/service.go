package library

import (
	"fmt"
	"strings"

	"ghostfish/internal/applock"
)

// HistoryEntries 返回当前内存中的历史记录副本（按最近访问倒序）。
func (m *Manager) HistoryEntries() ([]HistoryEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		return nil, applock.ErrLocked
	}
	if m.pendingHistory {
		return nil, ErrPendingCleanup
	}
	if !m.historyEnabled {
		return nil, nil
	}
	if m.historyErr != nil {
		return nil, m.historyErr
	}
	out := make([]HistoryEntry, len(m.history))
	copy(out, m.history)
	return out, nil
}

// BookmarkEntries 返回当前内存中的收藏副本（按收藏时间倒序）。
func (m *Manager) BookmarkEntries() ([]BookmarkEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		return nil, applock.ErrLocked
	}
	if m.pendingBookmarks {
		return nil, ErrPendingCleanup
	}
	if !m.bookmarksEnabled {
		return nil, nil
	}
	if m.bookmarksErr != nil {
		return nil, m.bookmarksErr
	}
	out := make([]BookmarkEntry, len(m.bookmarks))
	copy(out, m.bookmarks)
	return out, nil
}

// RecordVisit 记录一次已完成加载的主文档访问：去重、置顶、最多保留 500 条并加密保存。
func (m *Manager) RecordVisit(rawURL, title string) (visitID uint64, canonical string, recorded bool, err error) {
	return m.RecordVisitWithEpoch(0, rawURL, title)
}

// RecordVisitWithEpoch 记录一次已完成加载的主文档访问；若指定了 expectedEpoch 且已与当前开关代次不一致，则跳过。
func (m *Manager) RecordVisitWithEpoch(expectedEpoch uint64, rawURL, title string) (visitID uint64, canonical string, recorded bool, err error) {
	canonical, _, ok := NormalizeURL(rawURL)
	if !ok {
		return 0, "", false, nil
	}

	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.mu.Unlock()
		return 0, "", false, applock.ErrLocked
	}
	if !m.historyEnabled || m.pendingHistory {
		m.mu.Unlock()
		return 0, "", false, nil
	}
	if expectedEpoch != 0 && m.historyEpoch != expectedEpoch {
		m.mu.Unlock()
		return 0, "", false, nil
	}
	if m.historyErr != nil {
		err := m.historyErr
		m.mu.Unlock()
		return 0, "", false, err
	}

	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" || cleanTitle == "新标签页" {
		cleanTitle = canonical
	}
	now := m.now().UnixNano()
	prev := append([]HistoryEntry(nil), m.history...)
	next := make([]HistoryEntry, 0, min(len(m.history)+1, MaxHistoryEntries))
	next = append(next, HistoryEntry{URL: canonical, Title: cleanTitle, VisitedAt: now})
	var evicted []string
	for _, item := range m.history {
		if item.URL == canonical {
			continue
		}
		if len(next) < MaxHistoryEntries {
			next = append(next, item)
		} else {
			evicted = append(evicted, item.URL)
		}
	}
	m.nextVisitID++
	visitID = m.nextVisitID
	prevVisit, hadPrevVisit := m.visitByURL[canonical]
	evictedVisits := make(map[string]uint64, len(evicted))
	for _, evictedURL := range evicted {
		if v, exists := m.visitByURL[evictedURL]; exists {
			evictedVisits[evictedURL] = v
			delete(m.visitByURL, evictedURL)
		}
	}
	m.visitByURL[canonical] = visitID
	m.history = next
	sess := m.session
	epoch := m.historyEpoch
	payload := historyFile{Version: fileFormatVersion, Entries: append([]HistoryEntry(nil), next...)}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(true, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.historyEpoch == epoch && m.session == sess {
			m.history = prev
			if hadPrevVisit {
				m.visitByURL[canonical] = prevVisit
			} else {
				delete(m.visitByURL, canonical)
			}
			for evictedURL, v := range evictedVisits {
				m.visitByURL[evictedURL] = v
			}
		}
		m.mu.Unlock()
		return 0, "", false, err
	}
	m.notifyChange()
	return visitID, canonical, true, nil
}

// UpdateVisitTitle 在页面标题延迟更新时仅修改同一次访问仍存在的历史条目，不新增访问也不改动收藏。
func (m *Manager) UpdateVisitTitle(visitID uint64, canonical, title string) error {
	cleanTitle := strings.TrimSpace(title)
	if visitID == 0 || canonical == "" || cleanTitle == "" || cleanTitle == "新标签页" {
		return nil
	}
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) || !m.historyEnabled || m.pendingHistory || m.historyErr != nil {
		m.mu.Unlock()
		return nil
	}
	if m.visitByURL[canonical] != visitID {
		m.mu.Unlock()
		return nil
	}
	idx := -1
	for i, item := range m.history {
		if item.URL == canonical {
			idx = i
			break
		}
	}
	if idx < 0 || m.history[idx].Title == cleanTitle {
		m.mu.Unlock()
		return nil
	}
	oldTitle := m.history[idx].Title
	m.history[idx].Title = cleanTitle
	sess := m.session
	epoch := m.historyEpoch
	payload := historyFile{Version: fileFormatVersion, Entries: append([]HistoryEntry(nil), m.history...)}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(true, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.historyEpoch == epoch && m.session == sess && idx < len(m.history) && m.history[idx].URL == canonical {
			m.history[idx].Title = oldTitle
		}
		m.mu.Unlock()
		return err
	}
	m.notifyChange()
	return nil
}

// DeleteHistory 删除单条历史记录，不影响收藏。
func (m *Manager) DeleteHistory(canonical string) error {
	return m.DeleteHistoryWithEpoch(0, canonical)
}

// DeleteHistoryWithEpoch 在校验历史开关代次一致后删除单条历史记录，不影响收藏。
func (m *Manager) DeleteHistoryWithEpoch(expectedEpoch uint64, canonical string) error {
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.mu.Unlock()
		return applock.ErrLocked
	}
	if expectedEpoch != 0 && m.historyEpoch != expectedEpoch {
		m.mu.Unlock()
		return ErrStaleEpoch
	}
	if !m.historyEnabled || m.pendingHistory {
		m.mu.Unlock()
		return ErrDisabled
	}
	if m.historyErr != nil {
		err := m.historyErr
		m.mu.Unlock()
		return err
	}
	idx := -1
	for i, item := range m.history {
		if item.URL == canonical {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return nil
	}
	prev := append([]HistoryEntry(nil), m.history...)
	next := append(append([]HistoryEntry(nil), m.history[:idx]...), m.history[idx+1:]...)
	m.history = next
	prevVisit, hadVisit := m.visitByURL[canonical]
	delete(m.visitByURL, canonical)
	sess := m.session
	epoch := m.historyEpoch
	payload := historyFile{Version: fileFormatVersion, Entries: append([]HistoryEntry(nil), next...)}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(true, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.historyEpoch == epoch && m.session == sess {
			m.history = prev
			if hadVisit {
				m.visitByURL[canonical] = prevVisit
			}
		}
		m.mu.Unlock()
		return err
	}
	m.notifyChange()
	return nil
}

// ClearHistory 手动清空全部历史记录，保留历史开关为开启状态，且不影响收藏。
func (m *Manager) ClearHistory() error {
	return m.ClearHistoryWithEpoch(0)
}

// ClearHistoryWithEpoch 在校验历史开关代次一致后清空全部历史记录，保留历史开关开启且不影响收藏。
func (m *Manager) ClearHistoryWithEpoch(expectedEpoch uint64) error {
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.mu.Unlock()
		return applock.ErrLocked
	}
	if expectedEpoch != 0 && m.historyEpoch != expectedEpoch {
		m.mu.Unlock()
		return ErrStaleEpoch
	}
	if !m.historyEnabled || m.pendingHistory {
		m.mu.Unlock()
		return ErrDisabled
	}
	prev := append([]HistoryEntry(nil), m.history...)
	prevErr := m.historyErr
	m.history = nil
	m.historyErr = nil
	clear(m.visitByURL)
	sess := m.session
	epoch := m.historyEpoch
	payload := historyFile{Version: fileFormatVersion, Entries: []HistoryEntry{}}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(true, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.historyEpoch == epoch && m.session == sess {
			m.history = prev
			m.historyErr = prevErr
		}
		m.mu.Unlock()
		return err
	}
	m.notifyChange()
	return nil
}

// CanBookmark 检查当前网址是否允许收藏并返回规范网址或不可收藏原因。
func (m *Manager) CanBookmark(rawURL string) (canonical string, reason string, ok bool) {
	m.mu.Lock()
	locked := m.locked || (m.crypto != nil && m.crypto.IsLocked())
	enabled := m.bookmarksEnabled
	pending := m.pendingBookmarks
	loadErr := m.bookmarksErr
	m.mu.Unlock()

	if locked {
		return "", "应用已锁定，解锁后才可操作收藏", false
	}
	if pending {
		return "", "收藏夹清理尚未完成，请先在设置中重试清理", false
	}
	if !enabled {
		return "", "收藏夹未开启", false
	}
	if loadErr != nil {
		return "", "收藏夹文件读取失败，已保留原文件", false
	}
	return NormalizeURL(rawURL)
}

// IsBookmarked 判断指定网址当前是否已收藏（锁定或关闭时返回 false）。
func (m *Manager) IsBookmarked(rawURL string) bool {
	_, ok := m.BookmarkForURL(rawURL)
	return ok
}

// BookmarkForURL 按规范网址查找已有收藏。
func (m *Manager) BookmarkForURL(rawURL string) (BookmarkEntry, bool) {
	canonical, _, ok := NormalizeURL(rawURL)
	if !ok {
		return BookmarkEntry{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) || !m.bookmarksEnabled || m.pendingBookmarks || m.bookmarksErr != nil {
		return BookmarkEntry{}, false
	}
	for _, item := range m.bookmarks {
		if item.URL == canonical {
			return item, true
		}
	}
	return BookmarkEntry{}, false
}

// AddBookmark 手动收藏指定网址：按规范网址去重，默认使用页面标题（无标题时使用网址），按收藏时间倒序插入首位。
func (m *Manager) AddBookmark(rawURL, defaultTitle string) (BookmarkEntry, error) {
	return m.AddBookmarkWithEpoch(0, rawURL, defaultTitle)
}

// AddBookmarkWithEpoch 在校验收藏夹开关代次一致后手动收藏指定网址，防止过期异步任务复活旧收藏。
func (m *Manager) AddBookmarkWithEpoch(expectedEpoch uint64, rawURL, defaultTitle string) (BookmarkEntry, error) {
	canonical, reason, ok := NormalizeURL(rawURL)
	if !ok {
		return BookmarkEntry{}, fmt.Errorf("%w：%s", ErrInvalidURL, reason)
	}
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.mu.Unlock()
		return BookmarkEntry{}, applock.ErrLocked
	}
	if expectedEpoch != 0 && m.bookmarksEpoch != expectedEpoch {
		m.mu.Unlock()
		return BookmarkEntry{}, ErrStaleEpoch
	}
	if !m.bookmarksEnabled || m.pendingBookmarks {
		m.mu.Unlock()
		return BookmarkEntry{}, ErrDisabled
	}
	if m.bookmarksErr != nil {
		err := m.bookmarksErr
		m.mu.Unlock()
		return BookmarkEntry{}, err
	}
	// 已存在同一规范网址时保留用户名称与原收藏时间，不重复添加也不重排。
	for _, existing := range m.bookmarks {
		if existing.URL == canonical {
			m.mu.Unlock()
			return existing, nil
		}
	}
	title := strings.TrimSpace(defaultTitle)
	if title == "" || title == "新标签页" {
		title = canonical
	}
	entry := BookmarkEntry{
		URL:       canonical,
		Title:     title,
		CreatedAt: m.now().UnixNano(),
	}
	prev := append([]BookmarkEntry(nil), m.bookmarks...)
	next := append([]BookmarkEntry{entry}, m.bookmarks...)
	m.bookmarks = next
	sess := m.session
	epoch := m.bookmarksEpoch
	payload := bookmarkFile{Version: fileFormatVersion, Entries: append([]BookmarkEntry(nil), next...)}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(false, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.bookmarksEpoch == epoch && m.session == sess {
			m.bookmarks = prev
		}
		m.mu.Unlock()
		return BookmarkEntry{}, err
	}
	m.notifyChange()
	return entry, nil
}

// RenameBookmark 修改已有收藏的名称，保留原收藏时间与排序位置。
func (m *Manager) RenameBookmark(canonical, newTitle string) error {
	return m.RenameBookmarkWithEpoch(0, canonical, newTitle)
}

// RenameBookmarkWithEpoch 在校验收藏夹开关代次一致后修改已有收藏名称。
func (m *Manager) RenameBookmarkWithEpoch(expectedEpoch uint64, canonical, newTitle string) error {
	clean := strings.TrimSpace(newTitle)
	if clean == "" {
		return ErrEmptyTitle
	}
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.mu.Unlock()
		return applock.ErrLocked
	}
	if expectedEpoch != 0 && m.bookmarksEpoch != expectedEpoch {
		m.mu.Unlock()
		return ErrStaleEpoch
	}
	if !m.bookmarksEnabled || m.pendingBookmarks {
		m.mu.Unlock()
		return ErrDisabled
	}
	if m.bookmarksErr != nil {
		err := m.bookmarksErr
		m.mu.Unlock()
		return err
	}
	idx := -1
	for i, item := range m.bookmarks {
		if item.URL == canonical {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return ErrNotFound
	}
	oldTitle := m.bookmarks[idx].Title
	m.bookmarks[idx].Title = clean
	sess := m.session
	epoch := m.bookmarksEpoch
	payload := bookmarkFile{Version: fileFormatVersion, Entries: append([]BookmarkEntry(nil), m.bookmarks...)}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(false, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.bookmarksEpoch == epoch && m.session == sess && idx < len(m.bookmarks) && m.bookmarks[idx].URL == canonical {
			m.bookmarks[idx].Title = oldTitle
		}
		m.mu.Unlock()
		return err
	}
	m.notifyChange()
	return nil
}

// RemoveBookmark 取消指定网址的收藏，不影响历史记录。
func (m *Manager) RemoveBookmark(rawOrCanonical string) error {
	return m.RemoveBookmarkWithEpoch(0, rawOrCanonical)
}

// RemoveBookmarkWithEpoch 在校验收藏夹开关代次一致后取消指定网址的收藏，不影响历史记录。
func (m *Manager) RemoveBookmarkWithEpoch(expectedEpoch uint64, rawOrCanonical string) error {
	target := rawOrCanonical
	if canonical, _, ok := NormalizeURL(rawOrCanonical); ok {
		target = canonical
	}
	m.mu.Lock()
	if m.locked || (m.crypto != nil && m.crypto.IsLocked()) {
		m.mu.Unlock()
		return applock.ErrLocked
	}
	if expectedEpoch != 0 && m.bookmarksEpoch != expectedEpoch {
		m.mu.Unlock()
		return ErrStaleEpoch
	}
	if !m.bookmarksEnabled || m.pendingBookmarks {
		m.mu.Unlock()
		return ErrDisabled
	}
	if m.bookmarksErr != nil {
		err := m.bookmarksErr
		m.mu.Unlock()
		return err
	}
	idx := -1
	for i, item := range m.bookmarks {
		if item.URL == target {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return nil
	}
	prev := append([]BookmarkEntry(nil), m.bookmarks...)
	next := append(append([]BookmarkEntry(nil), m.bookmarks[:idx]...), m.bookmarks[idx+1:]...)
	m.bookmarks = next
	sess := m.session
	epoch := m.bookmarksEpoch
	payload := bookmarkFile{Version: fileFormatVersion, Entries: append([]BookmarkEntry(nil), next...)}
	m.mu.Unlock()

	if err := m.writeCategoryEncrypted(false, sess, epoch, payload); err != nil {
		m.mu.Lock()
		if m.bookmarksEpoch == epoch && m.session == sess {
			m.bookmarks = prev
		}
		m.mu.Unlock()
		return err
	}
	m.notifyChange()
	return nil
}
