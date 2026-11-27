package onebot

import (
	"strings"
	"testing"
)

// fakeExt 是最小可用的扩展后端，用于验证路由与包装。
type fakeExt struct {
	status map[string]any
	fail   bool
}

func (f *fakeExt) ClientStatus() (map[string]any, error) {
	if f.fail {
		return nil, ErrNoAbility
	}
	return f.status, nil
}
func (f *fakeExt) ContactProfile(int64) (map[string]any, error) { return nil, ErrNoAbility }
func (f *fakeExt) GroupAnnouncement(int64) (map[string]any, error) {
	return nil, ErrNoAbility
}
func (f *fakeExt) SetGroupAnnouncement(int64, string) error { return ErrNoAbility }
func (f *fakeExt) CreateGroup([]int64, string) (map[string]any, error) {
	return nil, ErrNoAbility
}
func (f *fakeExt) ChatHistory(int64, int, int64) (map[string]any, error) {
	return nil, ErrNoAbility
}
func (f *fakeExt) Media(int32) (map[string]any, error) { return nil, ErrNoAbility }
func (f *fakeExt) ResolveID(int64) (map[string]any, error) {
	return nil, ErrNoAbility
}

func TestExtensionDispatch(t *testing.T) {
	s := New(Config{SelfID: 1}, NewStubBackend())
	s.SetExtensionBackend(&fakeExt{status: map[string]any{"pid": 123, "running": true}})

	resp := s.Dispatch("wechat_get_client_status", map[string]any{})
	if resp.RetCode != RetOK {
		t.Fatalf("期望 retcode 0, 得到 %d (%s)", resp.RetCode, resp.Message)
	}
	// 返回值必须是包装外壳
	m, ok := resp.Data.(map[string]any)
	if !ok {
		t.Fatalf("data 类型错误: %T", resp.Data)
	}
	if m["wechat"] != true {
		t.Error("缺少 wechat 标记，调用方无法区分标准与扩展")
	}
	if m["action"] != "wechat_get_client_status" {
		t.Errorf("action 回显错误: %v", m["action"])
	}
	inner, ok := m["data"].(map[string]any)
	if !ok || inner["pid"] != 123 {
		t.Errorf("内层 data 错误: %v", m["data"])
	}
}

func TestExtensionMissingBackend(t *testing.T) {
	s := New(Config{SelfID: 1}, NewStubBackend())
	// 未注入扩展后端 → 1404 且措辞明确
	resp := s.Dispatch("wechat_get_client_status", map[string]any{})
	if resp.RetCode != RetNoAbility {
		t.Errorf("期望 1404, 得到 %d", resp.RetCode)
	}
	if !strings.Contains(resp.Message, "not connected") {
		t.Errorf("措辞未说明原因: %q", resp.Message)
	}
}

func TestExtensionUnknown(t *testing.T) {
	s := New(Config{SelfID: 1}, NewStubBackend())
	s.SetExtensionBackend(&fakeExt{})
	resp := s.Dispatch("wechat_no_such_action", map[string]any{})
	if resp.RetCode != RetUnsupported {
		t.Errorf("未知扩展动作应为 102, 得到 %d", resp.RetCode)
	}
}

func TestExtensionBadParam(t *testing.T) {
	s := New(Config{SelfID: 1}, NewStubBackend())
	s.SetExtensionBackend(&fakeExt{})
	// 缺 user_id
	resp := s.Dispatch("wechat_get_contact_profile", map[string]any{})
	if resp.RetCode == RetOK {
		t.Error("缺参数不应返回成功")
	}
}

func TestListExtensions(t *testing.T) {
	list := ListExtensions(&fakeExt{})
	if len(list) != 8 {
		t.Fatalf("应有 8 个扩展动作, 实际 %d", len(list))
	}
	names := map[string]bool{}
	for _, it := range list {
		n := it["action"].(string)
		if !strings.HasPrefix(n, "wechat_") {
			t.Errorf("扩展动作必须以 wechat_ 开头: %s", n)
		}
		names[n] = true
	}
	for _, want := range []string{
		"wechat_create_group", "wechat_get_chat_history", "wechat_get_media",
		"wechat_get_client_status", "wechat_get_contact_profile",
		"wechat_get_group_announcement", "wechat_set_group_announcement",
		"wechat_resolve_id",
	} {
		if !names[want] {
			t.Errorf("缺少扩展动作: %s", want)
		}
	}
}

func TestExtensionNoStandardCollision(t *testing.T) {
	// 标准动作表里不应有任何 wechat_ 前缀的键
	s := New(Config{SelfID: 1}, NewStubBackend())
	for name := range s.actions() {
		if strings.HasPrefix(name, "wechat_") {
			t.Errorf("标准动作表混入了扩展动作: %s", name)
		}
	}
}
