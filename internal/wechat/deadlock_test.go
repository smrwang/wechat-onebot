package wechat

import (
	"sync"
	"testing"
	"time"
)

// TestScanWithNickCacheNoDeadlock 带持久缓存扫描不能自锁。
//
// 回归背景：NickCache 一开始是在 Scan 的写锁区内读取的
// （m.mu.Lock() 之后又 m.mu.RLock()），Go 的 RWMutex 不支持同
// goroutine 重入 → 直接死锁。表现为进程静默退出（exit=0，
// 无 panic，无日志），排查代价很高。
//
// 这个测试用超时机制把死锁变成失败，而不是让测试挂住。
func TestScanWithNickCacheNoDeadlock(t *testing.T) {
	src := NewMemPageSource(0)
	src.SetNickCache("")
	done := make(chan struct{})
	go func() {
		defer close(done)
		// pid=0 会立刻返回错误，但**必须能返回**
		_ = src.Scan()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Scan 卡住了：很可能在持锁区里又加锁（自死锁）")
	}
}

// TestNickCacheConcurrent 缓存并发读写安全。
func TestNickCacheConcurrent(t *testing.T) {
	c := NewNickCache("")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				c.Put("wxid_test", "昵称")
				_ = c.Get("wxid_test")
				_ = c.Snapshot()
				_ = c.Len()
			}
		}(i)
	}
	wg.Wait()
	if c.Get("wxid_test") != "昵称" {
		t.Error("并发写入后值不对")
	}
}

// TestNickCacheEmptyIgnored 空值不该污染缓存。
func TestNickCacheEmptyIgnored(t *testing.T) {
	c := NewNickCache("")
	c.Put("wxid_a", "有名字")
	c.Put("wxid_a", "") // 不该清空
	if got := c.Get("wxid_a"); got != "有名字" {
		t.Errorf("空值覆盖了有效昵称: %q", got)
	}
	c.Put("", "x") // 空 wxid 不该记录
	if c.Len() != 1 {
		t.Errorf("条目数应为 1，得到 %d", c.Len())
	}
}
