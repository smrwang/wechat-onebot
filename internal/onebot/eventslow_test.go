package onebot

import (
	"testing"
	"time"
)

// TestSlowClientDoesNotBlockOthers 慢下游不能拖死事件泵。
//
// 回归背景：PushEvent 原来是同步串行写每个客户端 ——
// 任何一个慢客户端（对端不读 socket、网络拥塞）都会把整条事件泵堵住，
// 表现是"所有下游一起收不到事件"，而且日志里只有一条推送失败，
// 完全看不出是某个下游的问题。
//
// 改成每连接独立队列后：慢的只丢自己的事件并计数，其他人照常收。
func TestSlowClientDoesNotBlockOthers(t *testing.T) {
	s := &Server{}
	// 造两个客户端：都没真实连接，靠队列行为验证
	slow := &wsClient{srv: s, role: "slow", out: make(chan []byte, 2)}
	fast := &wsClient{srv: s, role: "fast", out: make(chan []byte, eventQueueSize)}

	s.events = []*wsClient{slow, fast}

	// 打 10 条事件。slow 队列深度只有 2 且没人消费，必然丢弃；
	// 但 enqueue 必须是非阻塞的，不能卡住。
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 10; i++ {
			s.PushEvent(map[string]int{"i": i})
		}
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PushEvent 被慢客户端阻塞了 —— 说明还是同步写")
	}

	// fast 队列应当收到了事件（没被 slow 拖累）
	if len(fast.out) == 0 {
		t.Error("正常客户端一条都没收到，事件泵被拖死了")
	}
	// slow 应当记录了丢弃
	slow.mu.Lock()
	dropped := slow.dropped
	slow.mu.Unlock()
	if dropped == 0 {
		t.Error("慢客户端的队列溢出应被计数（否则问题静默）")
	}
}

// TestEnqueueAfterClose 连接关闭后投递不能 panic。
func TestEnqueueAfterClose(t *testing.T) {
	c := &wsClient{role: "x", out: make(chan []byte, 4)}
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	// 不能 panic，也不能阻塞
	c.enqueue([]byte("x"))
}
