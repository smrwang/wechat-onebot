package wechat

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestIDMapStable(t *testing.T) {
	m := NewIDMap("")
	a := m.Record("wxid_abc")
	b := m.Record("wxid_abc")
	if a != b {
		t.Fatalf("同一 wxid 两次取值不同: %d vs %d", a, b)
	}
	if a == 0 {
		t.Fatal("ID 不应为 0")
	}
	if got := m.Lookup(a); got != "wxid_abc" {
		t.Errorf("反查失败: got %q", got)
	}
	// 哈希值本身
	if a != hashID("wxid_abc") {
		t.Errorf("无碰撞时应等于哈希值")
	}
}

func TestIDMapDistinct(t *testing.T) {
	m := NewIDMap("")
	ids := map[int64]string{}
	for _, w := range []string{"wxid_a", "wxid_b", "123@chatroom", "filehelper", "gh_xxx"} {
		id := m.Record(w)
		if prev, ok := ids[id]; ok {
			t.Fatalf("ID 冲突: %s 与 %s 都是 %d", prev, w, id)
		}
		ids[id] = w
	}
	if m.Len() != 5 {
		t.Errorf("应有 5 条, 实际 %d", m.Len())
	}
}

func TestIDMapPersist(t *testing.T) {
	dir := t.TempDir()
	m1 := NewIDMap(dir)
	id1 := m1.Record("wxid_persist")
	gid1 := m1.Record("999@chatroom")
	if err := m1.Save(); err != nil {
		t.Fatal(err)
	}
	// 重新加载
	m2 := NewIDMap(dir)
	if got, ok := m2.ID("wxid_persist"); !ok || got != id1 {
		t.Errorf("重启后用户 ID 变了: %d (want %d)", got, id1)
	}
	if got := m2.Lookup(gid1); got != "999@chatroom" {
		t.Errorf("重启后群反查失败: %q", got)
	}
}

func TestIDMapPersistNoDirty(t *testing.T) {
	dir := t.TempDir()
	m := NewIDMap(dir)
	// 未记录任何东西时 Save 不应创建文件
	if err := m.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "id-map.json")); !os.IsNotExist(err) {
		t.Error("无改动时不应落盘")
	}
}

func TestIDMapConcurrent(t *testing.T) {
	m := NewIDMap("")
	var wg sync.WaitGroup
	results := make([][]int64, 8)
	for i := range results {
		results[i] = make([]int64, 100)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				results[idx][j] = m.Record("wxid_shared")
			}
		}(i)
	}
	wg.Wait()
	first := results[0][0]
	for _, rs := range results {
		for _, v := range rs {
			if v != first {
				t.Fatalf("并发下 ID 不一致: %d vs %d", v, first)
			}
		}
	}
	if m.Len() != 1 {
		t.Errorf("同一 wxid 应只 1 条, 实际 %d", m.Len())
	}
}

func TestIDMapCollisionProbe(t *testing.T) {
	m := NewIDMap("")
	// 人为制造碰撞：占住 hashID 值，再请求一个能算出同值的 wxid 不现实，
	// 所以直接验证"被占用时会线性探测到别的 ID"这一机制本身。
	id := m.Record("wxid_x")
	m.mu.Lock()
	m.byID[id] = "someone_else" // 强行占位
	m.byWxid = map[string]int64{}
	m.mu.Unlock()

	got := m.Record("wxid_x")
	if got == id {
		t.Fatal("ID 被占用后应探测到新值")
	}
	if m.Lookup(got) != "wxid_x" {
		t.Error("探测后的反查应正确")
	}
}
