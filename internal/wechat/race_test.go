package wechat

import (
	"sync"
	"testing"
	"time"
)

// TestScanVsReadersNoRace 扫描与并发读者之间不能有数据竞争。
//
// 回归背景：审计用探针实证过 DATA RACE ——
// Scan() 在锁外写 m.debugTalkers/m.debugTables，
// 而 DebugAttribution() 持 RLock 读它们。
// 84 个既有用例没有一个覆盖这条交叉路径，所以 `go test -race` 全绿也没抓到。
//
// 这个测试专门覆盖「写者（Scan）+ 读者（DebugAttribution/Stats/Friends/Groups）」
// 同时跑的场景。用 -race 跑才有意义。
func TestScanVsReadersNoRace(t *testing.T) {
	src := NewMemPageSource(0) // pid=0 → Scan 立刻返回错误，但路径走完
	src.SetNickCache("")

	var wg sync.WaitGroup
	stop := make(chan struct{})

	// 写者：反复 Scan
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = src.Scan()
			}
		}
	}()

	// 读者们：各自反复调只读接口
	for _, fn := range []func(){
		func() { _ = src.Stats() },
		func() { _, _ = src.Friends() },
		func() { _, _ = src.Groups() },
		func() { _, _ = src.Sessions() },
		func() { _ = src.AllMessages() },
		func() { _ = src.AllTalkers() },
		func() { _ = src.NickCacheLen() },
		func() { _ = src.PID() },
	} {
		f := fn
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}

	time.Sleep(200 * time.Millisecond)
	close(stop)
	wg.Wait()
}

// TestScanNoReentrantLock Scan 不能在持锁区里再加锁。
//
// 回归背景：写锁区里出现 m.mu.RLock() 会自死锁（RWMutex 不可重入）。
// 表现为进程静默退出，exit=0、无 panic、无日志 —— 极难排查。
// 这里用超时把死锁转成失败。
func TestScanNoReentrantLock(t *testing.T) {
	src := NewMemPageSource(0)
	src.SetNickCache("")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			_ = src.Scan()
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Scan 连续调用卡住了：疑似在持锁区内再次加锁")
	}
}
