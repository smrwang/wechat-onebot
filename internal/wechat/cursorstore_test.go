package wechat

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCursorStoreRoundTrip(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor.json")

	s := NewCursorStore(p)
	if _, ok := s.Load(); ok {
		t.Fatal("空文件不应有游标")
	}

	want := Cursor{Shard: "mem", WalSalt: 7, LocalID: 12345}
	s.Save(want)

	// 新建实例模拟"重启"
	s2 := NewCursorStore(p)
	got, ok := s2.Load()
	if !ok {
		t.Fatal("重启后应能读到游标")
	}
	if got != want {
		t.Errorf("游标不一致: got %+v want %+v", got, want)
	}
}

// 游标回退不得覆盖磁盘进度。
//
// 场景：一次误重扫把游标推小，如果照写，磁盘上的正确进度就永久丢了。
func TestCursorStoreIgnoresRegression(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor.json")
	s := NewCursorStore(p)

	s.Save(Cursor{Shard: "mem", WalSalt: 1, LocalID: 500})
	s.Save(Cursor{Shard: "mem", WalSalt: 1, LocalID: 100}) // 倒退

	got, ok := NewCursorStore(p).Load()
	if !ok || got.LocalID != 500 {
		t.Errorf("倒退游标不应覆盖磁盘: got LocalID=%d", got.LocalID)
	}
}

// WAL 周期变化时游标可以"倒退"——那是新周期，位置本来就没意义。
func TestCursorStoreAllowsResetOnNewWalSalt(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor.json")
	s := NewCursorStore(p)

	s.Save(Cursor{Shard: "mem", WalSalt: 1, LocalID: 500})
	s.Save(Cursor{Shard: "mem", WalSalt: 2, LocalID: 10})

	got, _ := NewCursorStore(p).Load()
	if got.WalSalt != 2 || got.LocalID != 10 {
		t.Errorf("新 WAL 周期应允许重置: got %+v", got)
	}
}

// 损坏的游标文件不能导致进程起不来，也不能被误当成"有效游标"。
func TestCursorStoreCorruptFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := NewCursorStore(p).Load()
	if ok {
		t.Errorf("损坏文件不应返回有效游标: %+v", got)
	}
}

// 空路径 = 不落盘，但也不能 panic。
func TestCursorStoreDisabled(t *testing.T) {
	s := NewCursorStore("")
	s.Save(Cursor{Shard: "mem", WalSalt: 1, LocalID: 1})
	if _, ok := s.Load(); ok {
		t.Error("空路径不应有游标")
	}
	st := s.Stats()
	if st["enabled"] != false {
		t.Errorf("enabled 应为 false: %v", st)
	}
}

// 原子写：不应留下临时文件。
func TestCursorStoreNoTempLeftover(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor.json")
	s := NewCursorStore(p)
	s.Save(Cursor{Shard: "mem", WalSalt: 1, LocalID: 42})

	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "cursor.json" {
			t.Errorf("残留临时文件: %s", e.Name())
		}
	}
}

// 权限必须是 0600：游标泄露会暴露"用户读到哪条消息"。
func TestCursorStoreFileMode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cursor.json")
	NewCursorStore(p).Save(Cursor{Shard: "mem", WalSalt: 1, LocalID: 1})

	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := st.Mode().Perm(); perm != 0o600 {
		t.Errorf("权限应为 0600，实际 %o", perm)
	}
}

// TestPumpResumesFromDiskCursor 是这一层最重要的测试：
// 适配器重启后必须从磁盘游标继续，而不是把游标重置到快照最大值。
//
// 不这么做的话，停机期间到达的消息 local_id 已小于新算出的初始游标，
// 会被当成"历史"永久跳过 —— 使用者看到的是"消息随机丢失"，
// 而 /health 一片绿，从外部完全看不出来。
func TestPumpResumesFromDiskCursor(t *testing.T) {
	dir := t.TempDir()
	cp := filepath.Join(dir, "cursor.json")

	// 构造"上次运行停在第 2 条"的磁盘状态
	src := NewMemSource()
	src.Append(Message{Talker: "wxid_a", Content: "m1"}) // LocalID=1
	src.Append(Message{Talker: "wxid_a", Content: "m2"}) // LocalID=2

	cs := NewCursorStore(cp)
	if err := cs.writeAtomic(Cursor{Shard: "mem", WalSalt: 1, LocalID: 2}); err != nil {
		t.Fatal(err)
	}

	b := NewBackend(src, nil)
	b.SetCursorStore(NewCursorStore(cp))

	if err := b.Pump(context.Background()); err != nil {
		t.Fatalf("Pump: %v", err)
	}

	b.mu.RLock()
	got := b.cursor
	b.mu.RUnlock()

	if got.LocalID != 2 {
		t.Errorf("应从磁盘游标 2 继续，实际 %d（被重置成快照最大值就是丢消息 bug）", got.LocalID)
	}
}

// MemSource 的语义是"Append 的就是新消息"，冷启动时不做快照对齐
// （对齐会把刚追加的消息一起丢掉）。这条测试锁住这个语义。
func TestPumpColdStartWithoutCursor(t *testing.T) {
	src := NewMemSource()
	src.Append(Message{LocalID: 10, SvrID: 10, Talker: "wxid_a", Content: "old"})
	src.Append(Message{LocalID: 20, SvrID: 20, Talker: "wxid_a", Content: "old"})

	b := NewBackend(src, nil)
	b.SetCursorStore(NewCursorStore(""))

	var got []any
	b.SetEmitter(func(m any) { got = append(got, m) })

	if err := b.Pump(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("MemSource 冷启动应推出全部已 Append 消息，实际 %d 条", len(got))
	}
}

// 验证磁盘游标真的被消费：把游标设成 2，再 Append 第 3 条，
// 只有第 3 条应该被推出；若游标没生效会推出 3 条。
func TestPumpDiskCursorActuallyConsumed(t *testing.T) {
	dir := t.TempDir()
	cp := filepath.Join(dir, "cursor.json")

	src := NewMemSource()
	src.Append(Message{Talker: "wxid_a", Content: "m1"})
	src.Append(Message{Talker: "wxid_a", Content: "m2"})

	if err := NewCursorStore(cp).writeAtomic(Cursor{Shard: "mem", WalSalt: 1, LocalID: 2}); err != nil {
		t.Fatal(err)
	}

	b := NewBackend(src, nil)
	b.SetCursorStore(NewCursorStore(cp))

	var got []any
	b.SetEmitter(func(m any) { got = append(got, m) })

	// 第一次 Pump：冷启动
	if err := b.Pump(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := len(got)

	// 第二次 Pump：新增一条，应只推这 1 条
	src.Append(Message{Talker: "wxid_a", Content: "m3"})
	if err := b.Pump(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := len(got) - first

	if second != 1 {
		t.Errorf("第二次 Pump 应只推 1 条新消息，实际 %d 条（>1 说明磁盘游标没生效）", second)
	}
}
