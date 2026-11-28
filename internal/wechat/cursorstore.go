package wechat

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// CursorStore 把事件游标持久化到磁盘，让适配器重启后能接着上次的位置。
//
// 为什么必须有：
//
//	游标只在内存里时，适配器每次重启都会把"已推到哪"重置成快照里的最大
//	local_id。听起来像"从头对齐"，实际后果是**重启期间产生的新消息永远
//	不会被推送** —— 因为重启后重新扫描时，那些消息的 local_id 已经小于
//	新算出的初始游标，被当成"历史"跳过了。
//
// 设计取舍：
//
//	· 只在游标真正前进后落盘，不按定时器刷 —— 少写盘，且语义清晰
//	· 用原子替换（写临时文件再 rename），避免半截 JSON 让下次启动直接失败
//	· 读失败不致命：游标坏了就当没有，退化成"从当前快照对齐"，
//	  宁可漏几条也不能因为一个损坏的小文件让进程起不来
//	· WalSalt 变化时游标自动失效 —— 那是另一个 WAL 周期，位置没有意义
type CursorStore struct {
	path string

	mu      sync.Mutex
	last    Cursor
	saved   time.Time
	dirty   bool
	failCnt int
}

// NewCursorStore 创建游标存储。path 为空时返回一个不落盘的空实现，
// 这样调用方不必到处判空。
func NewCursorStore(path string) *CursorStore {
	return &CursorStore{path: path}
}

// Load 读取上次保存的游标。文件不存在或内容损坏都返回 ok=false。
func (s *CursorStore) Load() (Cursor, bool) {
	if s == nil || s.path == "" {
		return Cursor{}, false
	}
	b, err := os.ReadFile(s.path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("[onebot] 读取游标失败（按无游标处理）: %v", err)
		}
		return Cursor{}, false
	}
	var c Cursor
	if err := json.Unmarshal(b, &c); err != nil {
		// 损坏的游标不能直接当成"没有"，否则会静默丢消息；
		// 但也不能让进程起不来。折中：记日志 + 当作无游标（从头对齐）。
		log.Printf("[onebot] 游标文件损坏，将重新对齐: %v", err)
		return Cursor{}, false
	}
	return c, true
}

// Save 保存游标。
//
// 只在游标前进时写：如果本次 LocalID 比上次小，说明是回退/重扫，
// 不覆盖磁盘上的记录 —— 否则一次误回退会把进度永久抹掉。
func (s *CursorStore) Save(c Cursor) {
	if s == nil || s.path == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if c.LocalID <= 0 {
		return
	}
	if s.last.LocalID != 0 && c.LocalID < s.last.LocalID && c.WalSalt == s.last.WalSalt {
		return
	}
	if c == s.last {
		return
	}

	if err := s.writeAtomic(c); err != nil {
		s.failCnt++
		// 连续失败才刷日志，避免磁盘满时把日志刷爆
		if s.failCnt <= 3 || s.failCnt%100 == 0 {
			log.Printf("[onebot] 保存游标失败（第 %d 次）: %v", s.failCnt, err)
		}
		return
	}
	s.failCnt = 0
	s.last = c
	s.saved = time.Now()
	s.dirty = false
}

func (s *CursorStore) writeAtomic(c Cursor) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".cursor-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()

	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	// 先 fsync 再 rename：否则断电后可能 rename 成功但内容没落盘，
	// 得到一个"存在但为空"的游标文件。
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		return err
	}
	return os.Rename(name, s.path)
}

// Stats 供运维观察。
func (s *CursorStore) Stats() map[string]any {
	if s == nil || s.path == "" {
		return map[string]any{"enabled": false}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m := map[string]any{
		"enabled":  true,
		"shard":    s.last.Shard,
		"wal_salt": s.last.WalSalt,
		"local_id": s.last.LocalID,
		"fails":    s.failCnt,
	}
	if !s.saved.IsZero() {
		m["saved_at"] = s.saved.Format(time.RFC3339)
	}
	return m
}
