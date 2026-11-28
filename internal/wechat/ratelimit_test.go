package wechat

import (
	"errors"
	"testing"
	"time"
)

// TestRateLimiterMinuteWindow 分钟窗上限。
//
// 依据 docs/01-limitations.md E.2："全局发送限速（默认 20 msg/min）…
// 不要关掉它们"。这条承诺之前代码里是空的（1405 常量零引用）。
func TestRateLimiterMinuteWindow(t *testing.T) {
	r := NewRateLimiter(3, 100)
	for i := 0; i < 3; i++ {
		if err := r.Acquire(); err != nil {
			t.Fatalf("第 %d 次就限流了: %v", i+1, err)
		}
	}
	err := r.Acquire()
	if err == nil {
		t.Fatal("超过分钟上限应被拦下")
	}
	var rl *ErrRateLimited
	if !errors.As(err, &rl) {
		t.Fatalf("应是 ErrRateLimited，得到 %T", err)
	}
	if rl.Retry <= 0 {
		t.Error("应给出可重试的等待时间")
	}
}

// TestRateLimiterDayCap 日上限。
func TestRateLimiterDayCap(t *testing.T) {
	r := NewRateLimiter(1000, 2)
	if err := r.Acquire(); err != nil {
		t.Fatal(err)
	}
	if err := r.Acquire(); err != nil {
		t.Fatal(err)
	}
	if err := r.Acquire(); err == nil {
		t.Fatal("超过日上限应被拦下")
	}
}

// TestRateLimiterBreaker 连续失败后开熔断。
//
// 目的是防"对端异常时重试风暴" —— 这是第三方客户端被风控的典型诱因。
func TestRateLimiterBreaker(t *testing.T) {
	r := NewRateLimiter(100, 100)
	for i := 0; i < breakerThreshold; i++ {
		r.Failure()
	}
	err := r.Acquire()
	if err == nil {
		t.Fatal("连续失败到阈值后应开熔断")
	}
	var rl *ErrRateLimited
	if !errors.As(err, &rl) || rl.Retry <= 0 {
		t.Fatalf("熔断应给出冷却时长，得到 %v", err)
	}
}

// TestRateLimiterSuccessResets 成功发送清零连续失败计数。
func TestRateLimiterSuccessResets(t *testing.T) {
	r := NewRateLimiter(100, 100)
	for i := 0; i < breakerThreshold-1; i++ {
		r.Failure()
	}
	r.Success() // 清零
	for i := 0; i < breakerThreshold-1; i++ {
		r.Failure()
	}
	// 若没清零，这里已经累计 >= 阈值
	if err := r.Acquire(); err != nil {
		t.Fatalf("Success 应清零连续失败计数: %v", err)
	}
}

// TestRateLimiterJitter 抖动有界且不恒定。
func TestRateLimiterJitter(t *testing.T) {
	r := NewRateLimiter(100, 100)
	seen := map[time.Duration]bool{}
	for i := 0; i < 50; i++ {
		d := r.Jitter()
		if d < time.Duration(jitterMinMS)*time.Millisecond ||
			d >= time.Duration(jitterMaxMS)*time.Millisecond {
			t.Fatalf("抖动越界: %v", d)
		}
		seen[d] = true
	}
	if len(seen) < 2 {
		t.Error("抖动应当随机，不能恒定（固定间隔是机器特征）")
	}
}

// TestRateLimiterInterface 限流错误必须能被接口识别（供协议层映射 1405）。
func TestRateLimiterInterface(t *testing.T) {
	var e error = &ErrRateLimited{Reason: "test", Retry: time.Second}
	var rl interface{ IsRateLimited() bool }
	if !errors.As(e, &rl) {
		t.Fatal("ErrRateLimited 必须实现 IsRateLimited() 供协议层识别")
	}
	if !rl.IsRateLimited() {
		t.Error("IsRateLimited 应返回 true")
	}
}
