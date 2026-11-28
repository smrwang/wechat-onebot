package wechat

import (
	"fmt"
	"math/rand"
	"sync"
	"time"
)

// 发送限流。docs/01-limitations.md 第 E.2 条明确承诺：
//
//	已内置：全局发送限速（默认 20 msg/min）、日上限（默认 500）、
//	发送抖动、连续失败熔断。**不要关掉它们**。
//
// 这条承诺之前是**空的** —— RetRateLimited 常量定义后零引用，
// 发送通道一旦接通就是无节流直发。第三方客户端最容易被封的就是
// "短时间高频发送"，没有这层保护等于把账号直接推上去。
//
// 四道闸：
//  1. 分钟窗：滑动窗口计每分钟发送数
//  2. 日上限：跨零点的自然日计数
//  3. 抖动：每次发送前随机等待，避免固定节奏（机器特征）
//  4. 熔断：连续失败到阈值后冷却，防止对端异常时重试风暴

const (
	defaultPerMinute = 20
	defaultPerDay    = 500
	// 连续失败多少次开熔断
	breakerThreshold = 5
	// 熔断冷却时长
	breakerCooldown = 60 * time.Second
	// 抖动区间（毫秒）
	jitterMinMS = 200
	jitterMaxMS = 900
)

// ErrRateLimited 表示本次发送被限流拦下。
type ErrRateLimited struct {
	Reason string
	Retry  time.Duration
}

func (e *ErrRateLimited) Error() string {
	return fmt.Sprintf("wechat: 发送被限流（%s），%.0fs 后可重试", e.Reason, e.Retry.Seconds())
}

// IsRateLimited 让协议层能用接口识别它并映射成 1405，
// 而不用让 onebot 包反向 import wechat 包。
func (e *ErrRateLimited) IsRateLimited() bool { return true }

// RateLimiter 是全局发送限流器。零值不可用，用 NewRateLimiter。
type RateLimiter struct {
	mu       sync.Mutex
	perMin   int
	perDay   int
	minute   []time.Time // 最近 60s 内的发送时刻
	dayKey   string
	dayCount int
	fails    int       // 连续失败次数
	openTill time.Time // 熔断打开到何时
	rnd      *rand.Rand
}

// NewRateLimiter 创建限流器。perMin/perDay <= 0 时用默认值。
func NewRateLimiter(perMin, perDay int) *RateLimiter {
	if perMin <= 0 {
		perMin = defaultPerMinute
	}
	if perDay <= 0 {
		perDay = defaultPerDay
	}
	return &RateLimiter{
		perMin: perMin,
		perDay: perDay,
		rnd:    rand.New(rand.NewSource(time.Now().UnixNano())),
	}
}

// Acquire 申请一次发送许可。返回 nil 表示放行（调用方随后应真的发送）。
//
// 注意：这里只做"预算"判断，不做等待。限流应当是**快速失败**，
// 而不是把调用方挂住 —— 挂住会让上游超时，反而放大问题。
func (r *RateLimiter) Acquire() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()

	// 4) 熔断：连续失败后整段时间拒绝，避免重试风暴
	if now.Before(r.openTill) {
		return &ErrRateLimited{Reason: "熔断冷却中", Retry: r.openTill.Sub(now)}
	}

	// 2) 日上限：跨天重置
	key := now.Format("2006-01-02")
	if r.dayKey != key {
		r.dayKey = key
		r.dayCount = 0
	}
	if r.dayCount >= r.perDay {
		return &ErrRateLimited{
			Reason: fmt.Sprintf("已达日上限 %d 条", r.perDay),
			Retry:  nextMidnight(now).Sub(now),
		}
	}

	// 1) 分钟窗：滑出 60s 之外的
	cut := now.Add(-time.Minute)
	keep := r.minute[:0]
	for _, t := range r.minute {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	r.minute = keep
	if len(r.minute) >= r.perMin {
		oldest := r.minute[0]
		return &ErrRateLimited{
			Reason: fmt.Sprintf("已达分钟上限 %d 条", r.perMin),
			Retry:  oldest.Add(time.Minute).Sub(now),
		}
	}

	r.minute = append(r.minute, now)
	r.dayCount++
	return nil
}

// Jitter 返回本次发送前的随机等待时长。
//
// 为什么需要：固定间隔是机器特征。人发消息不会每 3000ms 一次。
// 这个抖动不改变总量（总量由分钟/日上限控制），只打散节奏。
func (r *RateLimiter) Jitter() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	span := jitterMaxMS - jitterMinMS
	return time.Duration(jitterMinMS+r.rnd.Intn(span)) * time.Millisecond
}

// Success 报告一次发送成功（清零连续失败计数）。
func (r *RateLimiter) Success() {
	r.mu.Lock()
	r.fails = 0
	r.mu.Unlock()
}

// Failure 报告一次发送失败。连续失败到阈值时开熔断。
func (r *RateLimiter) Failure() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fails++
	if r.fails >= breakerThreshold {
		r.openTill = time.Now().Add(breakerCooldown)
		r.fails = 0
	}
}

// State 返回当前限流状态（供诊断接口）。
func (r *RateLimiter) State() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	cut := now.Add(-time.Minute)
	n := 0
	for _, t := range r.minute {
		if t.After(cut) {
			n++
		}
	}
	open := now.Before(r.openTill)
	var cool float64
	if open {
		cool = r.openTill.Sub(now).Seconds()
	}
	return map[string]any{
		"per_minute":      r.perMin,
		"per_day":         r.perDay,
		"used_last_min":   n,
		"used_today":      r.dayCount,
		"breaker_open":    open,
		"breaker_cool_s":  cool,
		"consecutive_err": r.fails,
	}
}

// nextMidnight 返回第二天零点。
func nextMidnight(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d+1, 0, 0, 0, 0, t.Location())
}
