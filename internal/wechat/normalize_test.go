package wechat

import "testing"

// TestNormalizePat 验证拍一拍（type=49 sub=62）。
//
// 实测样本取自小号群聊，7 条群消息全是这个类型。
// 之前被当 unknown 原样抛出，下游只能看到一大坨 XML。
func TestNormalizePat(t *testing.T) {
	content := `<msg><appmsg appid="" sdkver="0"><title>"示例用户戊" 拍了拍 "lhc"</title>` +
		`<type>62</type><patinfo><fromusername>wxid_sample_user0002</fromusername>` +
		`<chatusername>49401336461@chatroom</chatusername>` +
		`<template>"${wxid_sample_user0002}" 拍了拍 "${wxid_sample_user0006}"</template>` +
		`</patinfo></appmsg></msg>`

	segs, notice, ok := Normalize(Message{Type: MsgApp, SubType: 62, Content: content})
	if !ok {
		t.Fatal("拍一拍应解析成功")
	}
	if notice != "" {
		t.Errorf("notice = %q, want 空（是消息不是通知）", notice)
	}
	if len(segs) != 1 || segs[0].Kind != "text" {
		t.Fatalf("segs = %+v, want 单个 text 段", segs)
	}
	if segs[0].Text != `"示例用户戊" 拍了拍 "lhc"` {
		t.Errorf("Text = %q", segs[0].Text)
	}
}

// TestNormalizePatNoTitle 拍一拍没有 title 时退回 template。
func TestNormalizePatNoTitle(t *testing.T) {
	content := `<msg><appmsg><type>62</type><patinfo>` +
		`<template>你拍了拍某人</template></patinfo></appmsg></msg>`
	segs, _, ok := Normalize(Message{Type: MsgApp, SubType: 62, Content: content})
	if !ok || len(segs) != 1 || segs[0].Text != "你拍了拍某人" {
		t.Errorf("segs = %+v ok=%v", segs, ok)
	}
}
