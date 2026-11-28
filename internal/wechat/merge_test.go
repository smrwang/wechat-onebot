package wechat

import "testing"

// TestMergeContactsKeepsNickname 跨扫描合并不丢昵称。
//
// 实测依据：微信进程内存布局流动，不同时刻扫到的联系人集合不同，
// contacts 数量在 6~22 之间波动，昵称会"时而有时而无"。
// 单次扫描直接替换视图 → 下游看到数据随机丢失。
func TestMergeContactsKeepsNickname(t *testing.T) {
	old := []Contact{
		{UserName: "wxid_a", NickName: "示例用户戊"},
		{UserName: "wxid_b", NickName: "示例用户乙"},
	}
	// 第二次扫描只扫到 wxid_a 且没扫到昵称
	cur := []Contact{
		{UserName: "wxid_a"},
		{UserName: "wxid_c", NickName: "新人"},
	}
	got := mergeContacts(old, cur)

	byName := map[string]Contact{}
	for _, c := range got {
		byName[c.UserName] = c
	}
	if len(got) != 3 {
		t.Fatalf("应合并成 3 条，得到 %d", len(got))
	}
	if byName["wxid_a"].NickName != "示例用户戊" {
		t.Errorf("wxid_a 昵称丢失: %q", byName["wxid_a"].NickName)
	}
	if byName["wxid_b"].NickName != "示例用户乙" {
		t.Errorf("只在旧结果里的联系人被丢了")
	}
	if byName["wxid_c"].NickName != "新人" {
		t.Errorf("新联系人没合并进来")
	}
}

// TestMergeContactsNewNickWins 新扫描拿到昵称时要覆盖空值。
func TestMergeContactsNewNickWins(t *testing.T) {
	old := []Contact{{UserName: "wxid_a"}}
	cur := []Contact{{UserName: "wxid_a", NickName: "补上了"}}
	got := mergeContacts(old, cur)
	if len(got) != 1 || got[0].NickName != "补上了" {
		t.Errorf("空昵称应被新结果补上，得到 %+v", got)
	}
}

// TestMergeMessagesDedup 消息按 server_id 去重，空内容不覆盖非空。
func TestMergeMessagesDedup(t *testing.T) {
	old := []Message{
		{SvrID: 100, LocalID: 1, Talker: "wxid_a", Content: "你好"},
	}
	cur := []Message{
		{SvrID: 100, LocalID: 1, Talker: "wxid_a", Content: ""}, // 重复，内容空
		{SvrID: 200, LocalID: 2, Talker: "wxid_a", Content: "新消息"},
	}
	got := mergeMessages(old, cur)
	if len(got) != 2 {
		t.Fatalf("应合并成 2 条，得到 %d", len(got))
	}
	if got[0].Content != "你好" {
		t.Errorf("空内容不该覆盖已有内容，得到 %q", got[0].Content)
	}
	if got[1].SvrID != 200 {
		t.Errorf("新消息没合并进来")
	}
}

// TestMergeSessions 会话只增不减。
func TestMergeSessions(t *testing.T) {
	old := []Session{{Talker: "wxid_a"}}
	cur := []Session{{Talker: "wxid_a"}, {Talker: "g1@chatroom"}}
	got := mergeSessions(old, cur)
	if len(got) != 2 {
		t.Errorf("应合并成 2 个会话，得到 %d", len(got))
	}
}
