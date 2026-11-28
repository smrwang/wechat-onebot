package wechat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// NickCache 持久化 wxid → 昵称 的映射。
//
// 为什么需要它：微信进程内存布局是流动的，昵称页不一定每次扫描都在。
// 实测同一个小号，contacts 数在 6~22 之间波动，同一个 wxid 的昵称
// 会"这次扫到、下次没有"。光靠内存内合并解决不了进程重启后的丢失。
//
// 策略：只增不改（新的非空昵称覆盖旧的），落盘为 JSON。
// 这里没有敏感信息——只有 wxid 和公开昵称，与 IDMap 同目录同权限。
type NickCache struct {
	mu   sync.RWMutex
	path string
	nick map[string]string
}

// NewNickCache 创建缓存。dir 为空则只在内存中工作。
func NewNickCache(dir string) *NickCache {
	c := &NickCache{nick: map[string]string{}}
	if dir == "" {
		return c
	}
	c.path = filepath.Join(dir, "nicknames.json")
	c.load()
	return c
}

func (c *NickCache) load() {
	b, err := os.ReadFile(c.path)
	if err != nil {
		return
	}
	var m map[string]string
	if json.Unmarshal(b, &m) != nil {
		return
	}
	c.mu.Lock()
	for k, v := range m {
		if k != "" && v != "" {
			c.nick[k] = v
		}
	}
	c.mu.Unlock()
}

// Save 落盘（0600：只有属主可读写）。
func (c *NickCache) Save() error {
	if c.path == "" {
		return nil
	}
	c.mu.RLock()
	b, err := json.MarshalIndent(c.nick, "", " ")
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	tmp := c.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	// 同目录 rename：原子替换，崩溃不会留半截文件
	return os.Rename(tmp, c.path)
}

// Put 记录一个昵称。空值忽略，非空覆盖。
func (c *NickCache) Put(wxid, nick string) {
	if wxid == "" || nick == "" {
		return
	}
	c.mu.Lock()
	if c.nick[wxid] != nick {
		c.nick[wxid] = nick
	}
	c.mu.Unlock()
}

// PutAll 批量记录。
func (c *NickCache) PutAll(m map[string]string) {
	if len(m) == 0 {
		return
	}
	c.mu.Lock()
	for k, v := range m {
		if k != "" && v != "" {
			c.nick[k] = v
		}
	}
	c.mu.Unlock()
}

// Get 查昵称（不存在返回空）。
func (c *NickCache) Get(wxid string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.nick[wxid]
}

// Snapshot 返回副本（供合并使用）。
func (c *NickCache) Snapshot() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]string, len(c.nick))
	for k, v := range c.nick {
		out[k] = v
	}
	return out
}

// Len 返回缓存条目数。
func (c *NickCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.nick)
}
