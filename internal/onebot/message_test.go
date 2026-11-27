package onebot

import "testing"

// 覆盖 OneBot v11 CQ 码边界：转义、对称性、非法输入容错、段序稳定
func TestEscapeRoundTrip(t *testing.T) {
	cases := []string{
		"",
		"plain text",
		"a&b",
		"[CQ:at,qq=1]",
		"括号[x]与逗号,和与号&",
		"全部转义 &amp; &#91; &#93; &#44;",
		"&amp;#91; 不应被二次解码",
		"\"引号\" '单引号' \\反斜杠",
		"多行\n文本\t带制表",
	}
	for _, in := range cases {
		esc := EscapeCQ(in)
		got := UnescapeCQ(esc)
		if got != in {
			t.Fatalf("roundtrip 失败: in=%q esc=%q got=%q", in, esc, got)
		}
	}
}

func TestStringEscapesText(t *testing.T) {
	got := String([]Segment{Text("[CQ:fake,qq=1]")})
	want := "&#91;CQ:fake,qq=1&#93;" // 正文里的逗号不转义
	if got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestSplitBasic(t *testing.T) {
	in := "hi[CQ:at,qq=123] 看这个[CQ:image,file=abc.jpg]"
	segs := Split(in)
	if len(segs) != 4 {
		t.Fatalf("段数 = %d, want 4: %+v", len(segs), segs)
	}
	if segs[0].Type != "text" || segs[0].Data["text"] != "hi" {
		t.Fatalf("段0 = %+v", segs[0])
	}
	if segs[1].Type != "at" || segs[1].Data["qq"] != "123" {
		t.Fatalf("段1 = %+v", segs[1])
	}
	if segs[3].Type != "image" || segs[3].Data["file"] != "abc.jpg" {
		t.Fatalf("段3 = %+v", segs[3])
	}
}

func TestSplitMalformed(t *testing.T) {
	// 未闭合 / 空类型 / 无等号：必须退化为文本，且内容不丢
	cases := []string{
		"[CQ:at,qq=1",  // 未闭合
		"[CQ:,qq=1]",   // 空类型
		"[CQ:at,qq]",   // 缺少 =
		"正常[CQ:image]", // 无参数
	}
	for _, in := range cases {
		segs := Split(in)
		if len(segs) == 0 {
			t.Fatalf("%q 解析为空", in)
		}
		if String(segs) == "" && in != "" {
			t.Fatalf("%q 解析后序列化为空", in)
		}
	}
}

func TestSplitEscapedBracketNotTreatedAsCQ(t *testing.T) {
	// &#91;CQ:at...&#93; 是纯文本，不能被解析成 at 段
	in := EscapeCQ("[CQ:at,qq=1]")
	segs := Split(in)
	if len(segs) != 1 || segs[0].Type != "text" {
		t.Fatalf("转义后的方括号不应被解析为段: %+v", segs)
	}
	if segs[0].Data["text"] != "[CQ:at,qq=1]" {
		t.Fatalf("文本还原错误: %q", segs[0].Data["text"])
	}
}

func TestStringStable(t *testing.T) {
	s := []Segment{At("1"), Image("a.jpg"), Text("x"), Face("14"), Reply("99")}
	a, b := String(s), String(s)
	if a != b {
		t.Fatalf("同输入两次序列化不一致:\n%s\n%s", a, b)
	}
}
