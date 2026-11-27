package wechat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// IDMap 维护 wxid ↔ OneBot 数字 ID 的双向映射，并持久化到磁盘。
//
// 为什么需要它：
//   - OneBot v11 的 user_id/group_id 是 int64，微信的标识是字符串（wxid_xxx / 123@chatroom）
//   - 哈希映射虽然确定，但**无法反查**（拿到 user_id 不知道是谁）
//   - 上层需要 get_stranger_info / get_group_info 反查，以及"这个数字是谁"的可读性
//
// 设计取舍：
//   - 哈希仍是主键来源（同一个 wxid 永远得到同一个 ID，即使映射表丢了也不会漂移）
//   - 映射表只做**反查加速与持久化**，不是 ID 的生成者
//   - 落盘用 JSON，原子写（临时文件 + rename），避免半截文件
type IDMap struct {
	mu     sync.RWMutex
	dir    string
	byWxid map[string]int64
	byID   map[int64]string
	dirty  bool
}

type idMapFile struct {
	Version int              `json:"version"`
	Users   map[string]int64 `json:"users"`
	Groups  map[string]int64 `json:"groups"`
}

// NewIDMap 创建映射表。dir 为空则只在内存中工作（不持久化）。
func NewIDMap(dir string) *IDMap {
	m := &IDMap{
		dir:    dir,
		byWxid: make(map[string]int64, 1024),
		byID:   make(map[int64]string, 1024),
	}
	if dir != "" {
		m.load()
	}
	return m
}

func (m *IDMap) path() string { return filepath.Join(m.dir, "id-map.json") }

func (m *IDMap) load() {
	data, err := os.ReadFile(m.path())
	if err != nil {
		return
	}
	var f idMapFile
	if json.Unmarshal(data, &f) != nil {
		return
	}
	for w, id := range f.Users {
		m.byWxid[w] = id
		m.byID[id] = w
	}
	for w, id := range f.Groups {
		m.byWxid[w] = id
		m.byID[id] = w
	}
}

// Save 原子落盘。没有改动时直接返回。
func (m *IDMap) Save() error {
	if m.dir == "" {
		return nil
	}
	m.mu.Lock()
	if !m.dirty {
		m.mu.Unlock()
		return nil
	}
	f := idMapFile{Version: 1, Users: map[string]int64{}, Groups: map[string]int64{}}
	for w, id := range m.byWxid {
		if IsGroupTalker(w) {
			f.Groups[w] = id
		} else {
			f.Users[w] = id
		}
	}
	m.dirty = false
	m.mu.Unlock()

	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return err
	}
	tmp := m.path() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path())
}

// Record 登记一个 wxid，返回它的 OneBot ID。
//
// 冲突处理：如果算出来的 ID 已经被别的 wxid 占用（哈希碰撞，概率约 2^-62），
// 就地线性探测，直到找到空位。碰撞时 ID 会偏离纯哈希值，但仍确定且唯一。
func (m *IDMap) Record(wxid string) int64 {
	if wxid == "" {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if id, ok := m.byWxid[wxid]; ok {
		return id
	}
	id := hashID(wxid)
	for {
		if owner, taken := m.byID[id]; !taken || owner == wxid {
			break
		}
		id = (id + 1) & 0x3FFFFFFFFFFFFFFF
		if id == 0 {
			id = 1
		}
	}
	m.byWxid[wxid] = id
	m.byID[id] = wxid
	m.dirty = true
	return id
}

// Lookup 用 OneBot ID 反查 wxid。找不到返回空串。
func (m *IDMap) Lookup(id int64) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.byID[id]
}

// ID 用 wxid 查已登记的 OneBot ID（不登记）。
func (m *IDMap) ID(wxid string) (int64, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	id, ok := m.byWxid[wxid]
	return id, ok
}

// Len 返回已登记数量。
func (m *IDMap) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.byWxid)
}
