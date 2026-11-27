package wechat

import (
	"errors"
	"testing"

	"wechat-onebot/internal/onebot"
)

// ---- 去重器 ----

func TestDeduper(t *testing.T) {
	d := NewDeduper(4)
	if !d.FirstSeen(1) {
		t.Fatal("首次应返回 true")
	}
	if d.FirstSeen(1) {
		t.Fatal("重复应返回 false")
	}
	for i := int64(2); i <= 6; i++ {
		d.FirstSeen(i)
	}
	// cap=4，1 应已被挤出
	if !d.FirstSeen(1) {
		t.Fatal("被挤出后应重新视为首次")
	}
	if d.FirstSeen(0) != true {
		t.Fatal("svrID=0 不做去重，应恒 true")
	}
}

// ---- 游标 ----

func TestCursorSalt(t *testing.T) {
	c := Cursor{Shard: "message_0.db", WalSalt: 42, LocalID: 100}
	if !c.Valid(42) {
		t.Fatal("同 salt 应有效")
	}
	if c.Valid(43) {
		t.Fatal("salt 变化应判定游标作废（防 WAL 重放）")
	}
}

// ---- 规范化 ----

func TestNormalizeText(t *testing.T) {
	segs, notice, ok := Normalize(Message{Type: MsgText, Content: "hello"})
	if !ok || notice != "" || len(segs) != 1 || segs[0].Text != "hello" {
		t.Fatalf("文本解析异常: %+v %q %v", segs, notice, ok)
	}
}

func TestNormalizeImage(t *testing.T) {
	segs, _, ok := Normalize(Message{
		Type:    MsgImage,
		Content: `<msg><img md5="abc123" cdnbigimgurl="http://x/y" length="100"/></msg>`,
	})
	if !ok || segs[0].Kind != "image" || segs[0].MD5 != "abc123" {
		t.Fatalf("图片解析异常: %+v", segs)
	}
}

func TestNormalizeVoice(t *testing.T) {
	segs, _, ok := Normalize(Message{Type: MsgVoice, Content: `<msg><voicemsg length="3200"/></msg>`})
	if !ok || segs[0].Kind != "voice" || segs[0].Size != 3200 {
		t.Fatalf("语音解析异常: %+v", segs)
	}
}

func TestNormalizeAppFile(t *testing.T) {
	content := `<msg><appmsg><type>6</type><title>a.pdf</title><totallen>1024</totallen></appmsg></msg>`
	segs, _, ok := Normalize(Message{Type: MsgApp, Content: content})
	if !ok || segs[0].Kind != "file" || segs[0].Text != "a.pdf" || segs[0].Size != 1024 {
		t.Fatalf("文件解析异常: %+v", segs)
	}
}

func TestNormalizeAppQuote(t *testing.T) {
	content := `<msg><appmsg><title>回复内容</title><refermsg><svrid>999</svrid><displayname>张三</displayname></refermsg></appmsg></msg>`
	segs, _, ok := Normalize(Message{Type: MsgApp, Content: content})
	if !ok || segs[0].Kind != "quote" || segs[0].QuoteSvrID != 999 {
		t.Fatalf("引用解析异常: %+v", segs)
	}
}

func TestNormalizeSystem(t *testing.T) {
	cases := []struct{ content, want string }{
		{`"张三"邀请"李四"加入了群聊`, "group_increase"},
		{`"张三"将"李四"移出了群聊`, "group_decrease"},
		{`"李四"退出了群聊`, "group_decrease_leave"},
		{`"李四"已成为群管理员`, "group_admin"},
		{`"李四"撤回了一条消息`, "recall"},
		{`李四拍了拍我`, "poke"},
		{`完全无法识别的系统消息`, ""},
	}
	for _, c := range cases {
		_, got, _ := Normalize(Message{Type: MsgSystem, Content: c.content})
		if got != c.want {
			t.Fatalf("%q → %q, want %q", c.content, got, c.want)
		}
	}
}

func TestSystemActors(t *testing.T) {
	op, target := SystemActors(`"张三"将"李四"移出了群聊`)
	if op != "张三" || target != "李四" {
		t.Fatalf("actos = %q/%q", op, target)
	}
}

func TestNormalizeUnknownKeepsData(t *testing.T) {
	segs, _, ok := Normalize(Message{Type: 9999, Content: "raw-content"})
	if ok {
		t.Fatal("未知类型应标记 ok=false")
	}
	if len(segs) == 0 || segs[0].Text != "raw-content" {
		t.Fatalf("未知类型必须保留原文: %+v", segs)
	}
}

// ---- Backend ----

func TestBackendNotReady(t *testing.T) {
	b := NewBackend(nil, nil)
	if _, err := b.Login(); err == nil {
		t.Fatal("无数据源应报错")
	}
	st := b.Status()
	if st.Good {
		t.Fatal("无数据源时 Good 必须为 false")
	}
	if _, err := b.SendPrivate(1, []onebot.Segment{onebot.Text("x")}); err == nil {
		t.Fatal("无 sender 应报错")
	}
}

func TestBackendMemSource(t *testing.T) {
	src := NewMemSource()
	src.SetLogin(LoginInfo{WxID: "wxid_a", Nickname: "n", UIN: 12345})
	b := NewBackend(src, nil)
	b.SetSelfID(12345)

	li, err := b.Login()
	if err != nil || li.UserID != 12345 || li.Nickname != "n" {
		t.Fatalf("登录信息: %+v %v", li, err)
	}
	if st := b.Status(); !st.Good || !st.Online {
		t.Fatalf("状态应 Good: %+v", st)
	}
}

func TestBackendPumpAndDedup(t *testing.T) {
	src := NewMemSource()
	src.SetLogin(LoginInfo{WxID: "wxid_a", UIN: 1})
	b := NewBackend(src, nil)
	b.SetSelfID(1)

	var got []any
	b.SetEmitter(func(ev any) { got = append(got, ev) })

	src.Append(Message{Talker: "wxid_b", Type: MsgText, Content: "hi", CreateTime: 100})
	src.Append(Message{Talker: "g1@chatroom", Type: MsgText, Content: "yo", CreateTime: 101})
	src.Append(Message{Talker: "wxid_b", Type: MsgText, Content: "self", IsSender: true, CreateTime: 102})

	if err := b.Pump(nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("应产生 2 个事件（自己发的不产生），得到 %d", len(got))
	}
	// 第二次 Pump 不应重复
	if err := b.Pump(nil); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("重复 Pump 不应重复推送，得到 %d", len(got))
	}

	me := got[0].(onebot.MessageEvent)
	if me.MessageType != "private" || me.Message[0].Data["text"] != "hi" {
		t.Fatalf("私聊事件异常: %+v", me)
	}
	ge := got[1].(onebot.MessageEvent)
	if ge.MessageType != "group" || ge.GroupID == 0 {
		t.Fatalf("群聊事件异常: %+v", ge)
	}
}

func TestBackendPumpSourceError(t *testing.T) {
	src := NewMemSource()
	src.SetReadyErr(ErrNoKey)
	b := NewBackend(src, nil)
	err := b.Pump(nil)
	if err == nil {
		t.Fatal("数据源不可用时应返回错误，不能静默")
	}
	if st := b.Status(); st.Good || st.Backend != "degraded" {
		t.Fatalf("应降级: %+v", st)
	}
}

func TestBackendCursorInvalidated(t *testing.T) {
	src := NewMemSource()
	src.SetLogin(LoginInfo{WxID: "a", UIN: 1})
	b := NewBackend(src, nil)
	b.SetSelfID(1)
	var n int
	b.SetEmitter(func(any) { n++ })

	src.Append(Message{Talker: "wxid_b", Type: MsgText, Content: "1"})
	_ = b.Pump(nil)
	// 模拟 WAL 周期变化：salt 改掉
	src.mu.Lock()
	src.cursor.WalSalt = 99
	src.mu.Unlock()
	src.Append(Message{Talker: "wxid_b", Type: MsgText, Content: "2"})
	_ = b.Pump(nil)
	if n < 2 {
		t.Fatalf("salt 变化后应重读，得到事件 %d", n)
	}
}

func TestHashIDStable(t *testing.T) {
	a, b := hashID("wxid_abc"), hashID("wxid_abc")
	if a != b || a <= 0 {
		t.Fatalf("hashID 必须稳定且为正: %d %d", a, b)
	}
	if hashID("") != 0 {
		t.Fatal("空串应为 0")
	}
}

func TestToWeChatSegments(t *testing.T) {
	segs, err := toWeChatSegments([]onebot.Segment{
		onebot.Text("hi"), onebot.At("123"), onebot.Image("a.jpg"),
	})
	if err != nil || len(segs) != 3 {
		t.Fatalf("%+v %v", segs, err)
	}
	if _, err := toWeChatSegments([]onebot.Segment{{Type: "unknown"}}); err == nil {
		t.Fatal("未知段应报错，不能静默丢弃")
	}
}

func TestBackendNoAbilityForGetMsg(t *testing.T) {
	b := NewBackend(NewMemSource(), nil)
	if _, err := b.GetMsg(1); !errors.Is(err, onebot.ErrNoAbility) {
		t.Fatalf("get_msg 应返回无能力错误: %v", err)
	}
}
