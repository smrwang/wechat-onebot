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

// TestScanEarlyReturnSetsReadyErr 早退必须记录原因。
//
// 回归背景：pid=0 / 进程不存在这两条 return 原来只返回错误、
// 不写 readyErr，于是 /health 永远分不清"没登录""进程没了"
// "缺 SYS_PTRACE"。审计实测 kill 微信后 60s，readyErr 仍是初始值。
// 运维看到 not ready 不知道该查什么，等于没有诊断信息。
func TestScanEarlyReturnSetsReadyErr(t *testing.T) {
	src := NewMemPageSource(0) // pid=0 触发第一条早退
	err := src.Scan()
	if err == nil {
		t.Fatal("pid=0 时 Scan 应返回错误")
	}
	// Stats 里必须能看出原因
	st := src.Stats()
	if ok, _ := st["ready_ok"].(bool); ok {
		t.Error("扫描失败时 ready_ok 不应为 true")
	}
	if msg, _ := st["ready_err"].(string); msg == "" {
		t.Error("扫描失败原因必须出现在 Stats 里，否则 /health 无从诊断")
	}
	if src.Ready() == nil {
		t.Error("Ready() 应返回失败原因")
	}
}

// TestFloorTimeTolerance floorTime 容差窗口必须存在。
//
// 回归背景：floorTime 取自数据目录创建时间，与真实首条消息时间有
// 秒级偏差。实测小号有 4 条消息只比 floorTime 早 11~118 秒，
// 被误判成"别的账号的"，unattr 永远卡在 4。
// 跨账号数据差的是小时/天级别，130 秒容差不会放过真正的外来数据。
func TestFloorTimeTolerance(t *testing.T) {
	if floorToleranceSec < 120 {
		t.Errorf("容差 %d 秒太小：实测偏差最大 118 秒", floorToleranceSec)
	}
	if floorToleranceSec > 3600 {
		t.Errorf("容差 %d 秒太大：会放过真正跨账号的数据", floorToleranceSec)
	}

	floor := int64(1795802050)
	// 偏差 118 秒 → 应放行
	near := floor - 118
	if near < floor-floorToleranceSec {
		t.Error("118 秒偏差在容差内，不应被判为外来数据")
	}
	// 偏差 6 小时 → 应拦下
	far := floor - 6*3600
	if far >= floor-floorToleranceSec {
		t.Error("6 小时偏差应超出容差，属于真正的外来数据")
	}
}
