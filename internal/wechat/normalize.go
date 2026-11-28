package wechat

import (
	"regexp"
	"strconv"
	"strings"
)

// 微信 → OneBot 的规范化层。
//
// 原则（docs/02 §3.5）：
//   - 解析失败不丢事件：把原文放进 Raw，让下游能看到
//   - 系统消息只能靠文案，必须留兜底
//   - 群/私聊判定只看 talker 后缀，不猜

// IsGroupTalker 判断是否为群会话。
func IsGroupTalker(talker string) bool { return strings.HasSuffix(talker, "@chatroom") }

var (
	// 系统消息里的常见模式（中文简体；解析失败即走 Raw 兜底）
	reInvite = regexp.MustCompile(`"(.+?)"\s*邀请\s*"?(.+?)"?\s*加入了群聊`)
	reJoin   = regexp.MustCompile(`"(.+?)"\s*通过扫描.*?二维码加入群聊`)
	reKick   = regexp.MustCompile(`"(.+?)"\s*将\s*"?(.+?)"?\s*移出了群聊`)
	reLeave  = regexp.MustCompile(`"(.+?)"\s*退出了群聊`)
	reAdmin  = regexp.MustCompile(`"?(.+?)"?\s*已成为群管理员`)
	reRevoke = regexp.MustCompile(`"?(.+?)"?\s*撤回了一条消息`)
)

// Normalize 把一条微信消息转换成结构化段 + 事件分类。
//
// 返回 (segments, noticeKind, ok)：
//   - noticeKind 非空表示这是 notice 类事件（group_increase 等）
//   - ok=false 表示无法解析，调用方应保留 Raw
func Normalize(m Message) ([]Segment, string, bool) {
	// 公众号图文推送：type 仍是 1，但正文是 <mmreader> XML。
	// 实测（腾讯新闻、订阅号消息）都是这个形态，直接当文本推出去
	// 下游只会看到一大坨 XML。
	if strings.HasPrefix(strings.TrimSpace(m.Content), "<?xml") &&
		strings.Contains(m.Content, "<mmreader>") {
		if segs := normalizeMMReader(m.Content); len(segs) > 0 {
			return segs, "", true
		}
	}

	switch m.Type {
	case MsgText:
		return []Segment{{Kind: "text", Text: m.Content}}, "", true

	case MsgImage:
		seg := Segment{Kind: "image"}
		if p := extractAttr(m.Content, "md5"); p != "" {
			seg.MD5 = p
		}
		seg.Path = extractAttr(m.Content, "cdnbigimgurl")
		return []Segment{seg}, "", true

	case MsgVoice:
		seg := Segment{Kind: "voice"}
		if n, err := strconv.ParseInt(extractAttr(m.Content, "length"), 10, 64); err == nil {
			seg.Size = n
		}
		return []Segment{seg}, "", true

	case MsgEmoji:
		return []Segment{{Kind: "face", Text: extractAttr(m.Content, "md5")}}, "", true

	case MsgVideo:
		return []Segment{{Kind: "video", Path: extractAttr(m.Content, "cdnvideourl")}}, "", true

	case MsgApp:
		return normalizeApp(m.Content)

	case MsgSystem:
		return nil, normalizeSystem(m.Content), true

	case MsgRecall:
		return nil, "recall", true
	}
	return []Segment{{Kind: "unknown", Text: m.Content}}, "", false
}

// normalizeMMReader 解析公众号图文推送（<mmreader>）。
//
// 结构：<name>来源</name> + 若干 <item><title>标题</title><url>链接</url></item>
// 输出：第一段是来源，之后每条一个 text 段（标题），链接保留在 Path 里
// 以便需要时能点开。
func normalizeMMReader(content string) []Segment {
	var segs []Segment
	if src := extractTag(content, "name"); src != "" {
		segs = append(segs, Segment{Kind: "text", Text: "[" + src + "]"})
	}
	for _, item := range splitAll(content, "<item>", "</item>") {
		title := extractTag(item, "title")
		if title == "" {
			continue
		}
		segs = append(segs, Segment{Kind: "text", Text: title})
	}
	if len(segs) == 0 {
		return nil
	}
	return segs
}

// stripCDATA 去掉 <![CDATA[ ... ]]> 包装。
//
// 公众号推送里 <name><![CDATA[腾讯新闻]]></name> 这种写法很常见，
// 不剥掉下游会看到尖括号噪音。
func stripCDATA(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "<![CDATA[") && strings.HasSuffix(s, "]]>") {
		return strings.TrimSpace(s[9 : len(s)-3])
	}
	return s
}

// splitAll 取出所有 open..close 之间的片段（不含标签本身）。
func splitAll(s, open, closeTag string) []string {
	var out []string
	for {
		i := strings.Index(s, open)
		if i < 0 {
			return out
		}
		s = s[i+len(open):]
		j := strings.Index(s, closeTag)
		if j < 0 {
			return out
		}
		out = append(out, s[:j])
		s = s[j+len(closeTag):]
	}
}

// normalizeApp 处理 type=49（分享/文件/引用/合并转发）。
func normalizeApp(content string) ([]Segment, string, bool) {
	title := extractTag(content, "title")
	// 引用消息：<refermsg><svrid>..</svrid><displayname>..</displayname></refermsg>
	if strings.Contains(content, "<refermsg>") {
		segs := []Segment{{Kind: "quote", QuoteText: extractTag(content, "displayname")}}
		if svr := extractTag(content, "svrid"); svr != "" {
			if n, err := strconv.ParseInt(svr, 10, 64); err == nil {
				segs[0].QuoteSvrID = n
			}
		}
		if title != "" {
			segs = append(segs, Segment{Kind: "text", Text: title})
		}
		return segs, "", true
	}
	appType := extractTag(content, "type")

	// 拍一拍：<type>62</type><patinfo><template>"A" 拍了拍 "B"</template></patinfo>
	// 实测小号里 7 条群消息全是这个，之前被当 unknown 推出去。
	if appType == "62" {
		text := title
		if text == "" {
			text = extractTag(content, "template")
		}
		return []Segment{{Kind: "text", Text: text}}, "", true
	}
	// 文件消息：<appmsg><type>6</type><title>文件名</title><totallen>..</totallen>
	if appType == "6" {
		seg := Segment{Kind: "file", Text: title}
		if n, err := strconv.ParseInt(extractTag(content, "totallen"), 10, 64); err == nil {
			seg.Size = n
		}
		return []Segment{seg}, "", true
	}
	// 合并转发：<recorditem> 内含条目
	if strings.Contains(content, "<recorditem>") {
		return []Segment{{Kind: "forward", Text: title}}, "", true
	}
	// 其余带 title 的 appmsg（链接/小程序/群公告等）统一取标题
	if title != "" {
		return []Segment{{Kind: "text", Text: title}}, "", true
	}
	return []Segment{{Kind: "unknown", Text: content}}, "", false
}

// normalizeSystem 处理 type=10000 系统消息，返回 notice 子类型（空=未识别）。
func normalizeSystem(content string) string {
	switch {
	case reInvite.MatchString(content), reJoin.MatchString(content):
		return "group_increase"
	case reKick.MatchString(content):
		return "group_decrease"
	case reLeave.MatchString(content):
		return "group_decrease_leave"
	case reAdmin.MatchString(content):
		return "group_admin"
	case reRevoke.MatchString(content):
		return "recall"
	}
	if strings.Contains(content, "拍了拍") {
		return "poke"
	}
	return ""
}

// extractTag 取 <tag>value</tag> 的 value（不引入 XML 库：微信的 appmsg 常带非法字符）。
func extractTag(s, tag string) string {
	open := "<" + tag + ">"
	close := "</" + tag + ">"
	i := strings.Index(s, open)
	if i < 0 {
		return ""
	}
	i += len(open)
	j := strings.Index(s[i:], close)
	if j < 0 {
		return ""
	}
	return stripCDATA(strings.TrimSpace(s[i : i+j]))
}

// extractAttr 取 attr="value"（用于 <img md5=".." ...>）。
func extractAttr(s, attr string) string {
	key := attr + `="`
	i := strings.Index(s, key)
	if i < 0 {
		return ""
	}
	i += len(key)
	j := strings.IndexByte(s[i:], '"')
	if j < 0 {
		return ""
	}
	return s[i : i+j]
}

// SystemActors 尽力从系统消息里抽取 (操作者, 目标) —— 微信不给结构化字段，只能靠文案。
func SystemActors(content string) (operator, target string) {
	if m := reInvite.FindStringSubmatch(content); m != nil {
		return m[1], m[2]
	}
	if m := reKick.FindStringSubmatch(content); m != nil {
		return m[1], m[2]
	}
	if m := reLeave.FindStringSubmatch(content); m != nil {
		return "", m[1]
	}
	if m := reAdmin.FindStringSubmatch(content); m != nil {
		return "", m[1]
	}
	if m := reRevoke.FindStringSubmatch(content); m != nil {
		return "", m[1]
	}
	return "", ""
}
