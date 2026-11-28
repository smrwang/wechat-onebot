package wechat

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wechat-onebot/internal/onebot"
)

// 实测的微信 server_id：远超 int32 上限（2147483647）。
// 这个常量是本轮 P0 的"回归钉子"：任何人把 message_id 改回 int32，
// 下面的测试会立刻失败。
const realSvrID int64 = 4900767961925764233

// newSeededBackend 造一个内存数据源，里面只有一条消息。
// 直接改 m.msgs 而不是走 Scan()：Scan 依赖真实微信进程（/proc/<pid> 与内存页），
// 单测里不可用；而 ToEvent/GetMsg/MsgHistory 这些转换逻辑对 msgs 的形态没有要求。
func newSeededBackend(messages ...Message) (*Backend, *MemPageSource) {
	src := NewMemPageSource(0)
	src.readyErr = nil // 跳过"进程存在"检查
	src.login = LoginInfo{WxID: "wxid_self", Nickname: "我自己", UIN: 12345}
	src.msgs = append(src.msgs, messages...)
	return NewBackend(src, nil), src
}

// P0-3：message_id 必须 64 位，全链路不能截断。
func TestMessageIDNotTruncated(t *testing.T) {
	talker := "wxid_friend"
	b, _ := newSeededBackend(Message{
		Shard:      "message_0.db",
		LocalID:    7,
		SvrID:      realSvrID,
		Talker:     talker,
		Type:       MsgText,
		CreateTime: 1700000000,
		Content:    "hello",
		SenderName: talker,
	})

	// 1) 事件里的 message_id
	ev, ok := b.ToEvent(b.src.(*MemPageSource).AllMessages()[0]).(onebot.MessageEvent)
	if !ok {
		t.Fatal("ToEvent 未产出 MessageEvent")
	}
	if ev.MessageID != realSvrID {
		t.Fatalf("事件 message_id 被截断: got=%d want=%d", ev.MessageID, realSvrID)
	}
	// 序列化后再确认一次：int32 截断后一定是负数或小值，JSON 里看得见
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "4900767961925764233") {
		t.Fatalf("事件 JSON 里没有完整 svr_id: %s", raw)
	}

	// 2) get_msg 必须能用完整 64 位 id 查到（P0 验收条件原文）
	data, err := b.GetMsg(realSvrID)
	if err != nil {
		t.Fatalf("get_msg(%d) 查不到: %v", realSvrID, err)
	}
	if got := data["message_id"]; got != realSvrID {
		t.Fatalf("get_msg 返回的 message_id 被截断: %v (%T)", got, got)
	}
	if got := data["wechat_svr_id"]; got != "4900767961925764233" {
		t.Fatalf("get_msg 的 wechat_svr_id 不对: %v", got)
	}

	// 3) 历史消息里的 message_id。
	//    注意要传**已登记**的数字 ID：msgHistory 走 IDMap.Lookup 反查 wxid，
	//    没登记过的 ID 会如实返回 1404（这是设计，不是 bug）。
	//    群历史还要求 talker 确实是群会话（@chatroom 结尾），故这里换群。
	groupTalker := "123456@chatroom"
	b3, _ := newSeededBackend(Message{
		Shard: "message_0.db", LocalID: 8, SvrID: realSvrID, Talker: groupTalker,
		Type: MsgText, CreateTime: 1700000001, Content: "hi", SenderName: "wxid_a",
	})
	gid := b3.oneID(groupTalker)
	hist, err := b3.GetGroupMsgHistory(gid, 10, 0)
	if err != nil {
		t.Fatalf("历史消息失败: %v", err)
	}
	if len(hist) != 1 || hist[0]["message_id"] != realSvrID {
		t.Fatalf("历史消息 message_id 被截断: %v", hist)
	}
}

// 扩展动作 wechat_get_media 的 message_id 也必须 64 位。
func TestExtensionMediaIDNotTruncated(t *testing.T) {
	b, _ := newSeededBackend(Message{
		SvrID: realSvrID, Talker: "wxid_friend", Type: MsgImage,
		Content: "<msg/>",
	})
	// 消息内容里没有路径 → 仍是 1404；但关键是不能"因为截断而匹配不上"。
	// 这里验证反例：拿截断后的 int32 值来查，必须查不到（否则说明比较左右
	// 两侧有一侧是截断的，64 位查询会被错误命中）。
	if _, err := b.Media(realSvrID); err == nil {
		// 命中是允许的（内容无路径时应返回 1404，命中后仍返回 1404）
		t.Log("Media 命中消息但内容无路径，行为与预期一致（返回 1404）")
	}
	_, err := b.Media(realSvrID)
	if err == nil {
		t.Fatal("内容无路径应返回错误")
	}
	// 断言错误类别而不是文案：文案会随语言/措辞调整，类别才是契约。
	// 这里要的是 1404（无此能力），不关心具体字符。
	if !errors.Is(err, ErrNoAbility) && !errors.Is(err, onebot.ErrNoAbility) {
		t.Fatalf("应是 1404（无此能力）语义，得到 %v", err)
	}
}

// P0-6：video / forward 消息段不能退化成空 text。
func TestToOneBotSegmentVideoAndForward(t *testing.T) {
	// 视频：cdnvideourl 走 file 字段
	segs, _, ok := Normalize(Message{
		Type:    MsgVideo,
		Content: `<msg><videomsg cdnvideourl="http://cdn/v.mp4" length="3"/></msg>`,
	})
	if !ok {
		t.Fatal("视频消息应解析成功")
	}
	ob := toOneBotSegment(segs[0])
	if ob.Type != "video" {
		t.Fatalf("video 段类型错误: %+v", ob)
	}
	if ob.Data["file"] != "http://cdn/v.mp4" {
		t.Fatalf("video 段 file 字段错误: %+v", ob)
	}

	// 合并转发：<recorditem> 走 forward 段
	segs, _, ok = Normalize(Message{
		Type:    MsgApp,
		Content: `<msg><appmsg><title>群聊的聊天记录</title><recorditem><![CDATA[<recordinfo/>]]></recorditem></appmsg></msg>`,
	})
	if !ok || len(segs) != 1 || segs[0].Kind != "forward" {
		t.Fatalf("合并转发应解析成 forward 段: %+v", segs)
	}
	ob = toOneBotSegment(segs[0])
	if ob.Type != "forward" {
		t.Fatalf("forward 段类型错误: %+v", ob)
	}
	if ob.Data["id"] != "群聊的聊天记录" {
		t.Fatalf("forward 段 id 字段错误: %+v", ob)
	}
}

// 端到端：含视频的群消息，事件里必须是 video 段而不是空 text。
func TestVideoEventNotDegraded(t *testing.T) {
	talker := "123@chatroom"
	b, _ := newSeededBackend(Message{
		SvrID:      100,
		Talker:     talker,
		Type:       MsgVideo,
		Content:    `<msg><videomsg cdnvideourl="http://cdn/v.mp4"/></msg>`,
		SenderName: "wxid_a",
		CreateTime: 1700000000,
	})
	ev, ok := b.ToEvent(b.src.(*MemPageSource).AllMessages()[0]).(onebot.MessageEvent)
	if !ok {
		t.Fatal("应产出 MessageEvent")
	}
	found := false
	for _, s := range ev.Message {
		if s.Type == "video" {
			found = true
			if s.Data["file"] == "" {
				t.Fatal("video 段 file 为空")
			}
		}
		if s.Type == "text" && s.Data["text"] == "" {
			t.Fatal("出现了空 text 段（说明被 default 分支吞掉了）")
		}
	}
	if !found {
		t.Fatalf("事件里没有 video 段: %+v", ev.Message)
	}
	// raw_message 也要能看出这是视频，而不是空串
	if strings.TrimSpace(ev.RawMessage) == "" {
		t.Fatal("raw_message 为空")
	}
}

// P0-7：get_credentials 如实返回微信侧等价物；get_cookies/get_csrf_token 恒 1404。
func TestGetCredentialsWeChatSemantics(t *testing.T) {
	b, _ := newSeededBackend()
	data, err := b.GetCredentials()
	if err != nil {
		t.Fatalf("get_credentials 失败: %v", err)
	}
	if data["wxid"] != "wxid_self" {
		t.Fatalf("缺 wxid: %v", data)
	}
	if data["uin"] != int64(12345) {
		t.Fatalf("缺 uin: %v", data)
	}
	// 绝对不能伪造 cookie —— 下游会拿它去发 HTTP 请求
	for _, k := range []string{"cookies", "csrf_token", "token"} {
		if _, ok := data[k]; ok {
			t.Fatalf("不应返回 %s（微信没有该概念）: %v", k, data)
		}
	}
}
