// Package onebot 实现 OneBot v11 的消息段模型与 CQ 码编解码。
//
// 设计要点（对齐设计文档 §5）：
//   - 消息段是唯一的中间表示；CQ 码只是"字符串形态"的序列化方式
//   - 转义必须在字符串形态与段形态之间双向可逆
//   - 任何无法识别的段保留为 text，绝不丢弃数据
package onebot

import (
	"fmt"
	"strconv"
	"strings"
)

// Segment 是一个消息段。
type Segment struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

func seg(t string, kv map[string]any) Segment { return Segment{Type: t, Data: kv} }

// Text 构造文本段。
func Text(s string) Segment { return seg("text", map[string]any{"text": s}) }

// At 构造 at 段。
func At(qq string) Segment { return seg("at", map[string]any{"qq": qq}) }

// Image 构造图片段。
func Image(file string) Segment { return seg("image", map[string]any{"file": file}) }

// Record 构造语音段。
func Record(file string) Segment { return seg("record", map[string]any{"file": file}) }

// Video 构造视频段。
func Video(file string) Segment { return seg("video", map[string]any{"file": file}) }

// Forward 构造合并转发段。
//
// OneBot v11 里 forward 段的 data 只有一个 id，指向 get_forward_msg 可取的
// 节点列表；本实现把微信侧 <recorditem> 的标题当 id 传（微信没有对应的
// 结构化 id），客户端拿不到时可按 forward 段的既有语义降级为文本展示。
func Forward(id string) Segment { return seg("forward", map[string]any{"id": id}) }

// Reply 构造回复段。
func Reply(id string) Segment { return seg("reply", map[string]any{"id": id}) }

// Face 构造表情段。
func Face(id string) Segment { return seg("face", map[string]any{"id": id}) }

// File 构造文件段。
func File(name, file string) Segment {
	return seg("file", map[string]any{"name": name, "file": file})
}

// CQ 码转义表（OneBot v11 规范）
//
//	& -> &amp;   [ -> &#91;   ] -> &#93;   , -> &#44;
//
// 文本与参数使用不同的转义集：
//   - 文本：& [ ]（逗号在正文里没有歧义，过度转义会破坏原样文本）
//   - 参数：& [ ] ,（CQ 参数以逗号分隔，必须转义）
//
// 这与 go-cqhttp 的行为一致，也是"转义后再解析仍能还原"的前提。
var textEscaper = strings.NewReplacer(
	"&", "&amp;",
	"[", "&#91;",
	"]", "&#93;",
)

var paramEscaper = strings.NewReplacer(
	"&", "&amp;",
	"[", "&#91;",
	"]", "&#93;",
	",", "&#44;",
)

var cqUnescaper = strings.NewReplacer(
	"&amp;", "&",
	"&#91;", "[",
	"&#93;", "]",
	"&#44;", ",",
)

// EscapeCQ 转义正文文本（& [ ]）。
func EscapeCQ(s string) string { return textEscaper.Replace(s) }

// EscapeCQParam 转义 CQ 码参数值（& [ ] ,）。
func EscapeCQParam(s string) string { return paramEscaper.Replace(s) }

// UnescapeCQ 还原 CQ 码文本。
//
// 注意：转义表必须与 EscapeCQ 严格对称；先做 &amp; 之外的最长匹配，
// 否则 "&amp;#91;" 这类输入会被二次解码成 "["，与 OneBot 参考实现不一致。
func UnescapeCQ(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '&' {
			if rest := s[i:]; strings.HasPrefix(rest, "&amp;") {
				b.WriteString("&")
				i += 5
				continue
			} else if strings.HasPrefix(rest, "&#91;") {
				b.WriteString("[")
				i += 5
				continue
			} else if strings.HasPrefix(rest, "&#93;") {
				b.WriteString("]")
				i += 5
				continue
			} else if strings.HasPrefix(rest, "&#44;") {
				b.WriteString(",")
				i += 5
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// String 把消息段序列序列化成 CQ 码字符串。
func String(segs []Segment) string {
	var b strings.Builder
	for _, s := range segs {
		if s.Type == "text" {
			t, _ := s.Data["text"].(string)
			b.WriteString(EscapeCQ(t))
			continue
		}
		b.WriteString("[CQ:")
		b.WriteString(s.Type)
		for _, k := range orderedKeys(s.Data) {
			b.WriteString(",")
			b.WriteString(k)
			b.WriteString("=")
			b.WriteString(EscapeCQParam(anyToString(s.Data[k])))
		}
		b.WriteString("]")
	}
	return b.String()
}

// orderedKeys 保证同一个段多次序列化结果稳定（先 t 与通用字段顺序，其余按字典序）。
func orderedKeys(m map[string]any) []string {
	pref := []string{"type", "subType", "qq", "id", "text", "file", "url", "name"}
	seen := map[string]bool{}
	out := make([]string, 0, len(m))
	for _, k := range pref {
		if _, ok := m[k]; ok {
			out = append(out, k)
			seen[k] = true
		}
	}
	rest := make([]string, 0, len(m))
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sortStrings(rest)
	return append(out, rest...)
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// Split 把 CQ 码字符串解析为消息段序列。
//
// 容错策略：非法/未闭合的 CQ 码按纯文本处理（不丢内容、不 panic）。
func Split(s string) []Segment {
	var segs []Segment
	var text strings.Builder
	flush := func() {
		if text.Len() > 0 {
			segs = append(segs, Text(UnescapeCQ(text.String())))
			text.Reset()
		}
	}
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], "[CQ:") {
			if end := strings.IndexByte(s[i:], ']'); end > 0 {
				body := s[i+4 : i+end]
				if seg, ok := parseCQBody(body); ok {
					flush()
					segs = append(segs, seg)
					i += end + 1
					continue
				}
			}
		}
		text.WriteByte(s[i])
		i++
	}
	flush()
	return segs
}

func parseCQBody(body string) (Segment, bool) {
	parts := strings.Split(body, ",")
	if len(parts) == 0 || parts[0] == "" {
		return Segment{}, false
	}
	seg := Segment{Type: parts[0], Data: map[string]any{}}
	for _, kv := range parts[1:] {
		eq := strings.IndexByte(kv, '=')
		if eq <= 0 {
			continue
		}
		seg.Data[kv[:eq]] = UnescapeCQ(kv[eq+1:])
	}
	return seg, true
}

func anyToString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	case nil:
		return ""
	default:
		return fmt.Sprint(x)
	}
}
