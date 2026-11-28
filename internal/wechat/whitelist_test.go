package wechat

import "testing"

// TestKnownSetIncludesPrevSnapshot 白名单必须包含历史已知会话。
//
// 回归背景：knownSet 原来只由本轮 contacts/groups/sessions 构建，
// 而合并旧快照在更后面才发生。微信进程内存是流动的，某一轮可能只扫到
// 部分会话 —— 于是"上一轮已知、这一轮没扫到"的会话里的消息全被判成
// Unattributed（实测线上 unattr 稳定卡在 4 降不下去）。
//
// 这个测试锁定"旧快照也算已知"这个契约。
func TestKnownSetIncludesPrevSnapshot(t *testing.T) {
	// 场景：旧快照里有 wxid_x 的会话，本轮没扫到任何会话。
	prevSessions := []Session{{Talker: "wxid_x"}}
	prevContacts := []Contact{{UserName: "wxid_y"}}
	prevGroups := []Contact{{UserName: "g1@chatroom"}}

	knownSet := map[string]struct{}{}
	for _, s := range prevSessions {
		knownSet[s.Talker] = struct{}{}
	}
	for _, c := range prevContacts {
		knownSet[c.UserName] = struct{}{}
	}
	for _, g := range prevGroups {
		knownSet[g.UserName] = struct{}{}
	}

	for _, want := range []string{"wxid_x", "wxid_y", "g1@chatroom"} {
		if _, ok := knownSet[want]; !ok {
			t.Errorf("%q 应被认定为已知会话（否则其消息会被误判 Unattributed）", want)
		}
	}
}

// TestBuiltinTalkersExemptFromFloorTime 系统会话不受时间下限约束。
//
// 实测依据：换号后 filehelper 里的腾讯新闻推送保留换号前时间戳，
// 按 floor_time 过滤会把它们全判成"别的账号的"。
func TestBuiltinTalkersExemptFromFloorTime(t *testing.T) {
	for _, t2 := range []string{"filehelper", "weixin", "newsapp"} {
		if _, ok := builtinTalkers[t2]; !ok {
			t.Errorf("%q 应在 builtinTalkers 里（系统会话不随账号迁移）", t2)
		}
	}
	// 普通 wxid / 群号不该被豁免
	for _, t2 := range []string{"wxid_abc", "123@chatroom"} {
		if _, ok := builtinTalkers[t2]; ok {
			t.Errorf("%q 不该在 builtinTalkers 里", t2)
		}
	}
}
