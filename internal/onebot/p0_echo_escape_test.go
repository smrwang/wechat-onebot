package onebot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// P0-2：HTTP 响应必须回传请求的 echo。
//
// 客户端靠 echo 把响应和请求配对。批量/并发调用同一 action 时，没有 echo
// 就只能按到达顺序猜，猜错等于把消息发给错的人。

// rawCall 返回原始 JSON，因为要断言"键是否出现"，不能用结构体反序列化。
func rawCall(t *testing.T, s *Server, target, body, ct string) map[string]any {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest("POST", target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest("POST", target, nil)
	}
	if ct != "" {
		r.Header.Set("Content-Type", ct)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("响应不是合法 JSON: %v (%s)", err, w.Body.String())
	}
	return out
}

func TestHTTPEchoRoundTrip(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []struct {
		name string
		echo string // 原始 JSON 片段
		want any    // 去掉 JSON 包装后的期望值
	}{
		{"字符串", `"req-42"`, "req-42"},
		{"数字 0", `0`, float64(0)},
		{"空字符串", `""`, ""},
		{"布尔 false", `false`, false},
		{"null", `null`, nil},
		{"大整数（不能丢精度）", `4900767961925764233`, float64(4900767961925764233)},
		{"对象", `{"seq":7}`, map[string]any{"seq": float64(7)}},
	}
	for _, c := range cases {
		body := `{"echo":` + c.echo + `,"user_id":1,"message":"x"}`
		out := rawCall(t, s, "/send_private_msg?access_token=secret", body, "application/json")
		if out["retcode"] != float64(RetOK) {
			t.Fatalf("%s: retcode=%v", c.name, out["retcode"])
		}
		got, ok := out["echo"]
		if !ok {
			// 这一条正是 P0：echo 被 omitempty 吞掉时，键会整个消失
			t.Fatalf("%s: 响应里没有 echo 键（客户端无法配对）: %v", c.name, out)
		}
		switch want := c.want.(type) {
		case map[string]any:
			gm, _ := got.(map[string]any)
			if gm == nil || gm["seq"] != want["seq"] {
				t.Fatalf("%s: echo=%v want=%v", c.name, got, c.want)
			}
		default:
			if got != want {
				t.Fatalf("%s: echo=%v want=%v", c.name, got, c.want)
			}
		}
	}
}

// 客户端没传 echo 时，响应里不应凭空出现 "echo":null。
func TestHTTPNoEchoNoKey(t *testing.T) {
	s, _ := newTestServer(t)
	out := rawCall(t, s, "/send_private_msg?access_token=secret",
		`{"user_id":1,"message":"x"}`, "application/json")
	if _, ok := out["echo"]; ok {
		t.Fatalf("未传 echo 时不应回填该键: %v", out)
	}
}

// echo 也要能从 urlencoded / query 进来（部分 SDK 只发表单）。
func TestHTTPEchoFromFormAndQuery(t *testing.T) {
	s, _ := newTestServer(t)
	out := rawCall(t, s, "/send_private_msg?access_token=secret",
		`user_id=1&message=x&echo=form-echo`, "application/x-www-form-urlencoded")
	if out["echo"] != "form-echo" {
		t.Fatalf("表单 echo 丢失: %v", out["echo"])
	}
	out = rawCall(t, s, "/get_login_info?access_token=secret&echo=q1", "", "")
	if out["echo"] != "q1" {
		t.Fatalf("query echo 丢失: %v", out["echo"])
	}
}

// 失败响应同样要带 echo——客户端在失败分支里更需要知道这是哪个请求的错。
func TestHTTPEchoOnFailure(t *testing.T) {
	s, _ := newTestServer(t)
	// 1) 无能力动作（1404）
	out := rawCall(t, s, "/send_like?access_token=secret", `{"echo":"e1","user_id":1}`, "application/json")
	if out["retcode"] != float64(RetNoAbility) || out["echo"] != "e1" {
		t.Fatalf("1404 响应缺 echo: %v", out)
	}
	// 2) 参数错误（100）
	out = rawCall(t, s, "/send_private_msg?access_token=secret", `{"echo":"e2"}`, "application/json")
	if out["retcode"] != float64(RetBadParam) || out["echo"] != "e2" {
		t.Fatalf("100 响应缺 echo: %v", out)
	}
	// 3) 未知动作（102）
	out = rawCall(t, s, "/nope?access_token=secret", `{"echo":"e3"}`, "application/json")
	if out["retcode"] != float64(RetUnsupported) || out["echo"] != "e3" {
		t.Fatalf("102 响应缺 echo: %v", out)
	}
}

// P0-4：成功响应必须始终有 message 键（OneBot v11 规范 + 客户端 KeyError）。
func TestHTTPMessageKeyAlwaysPresent(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []struct{ action, body string }{
		{"get_login_info", `{}`},
		{"send_private_msg", `{"user_id":1,"message":""}`}, // 空消息：最容易触发 omitempty 的场景
		{"clean_cache", `{}`},                              // data=nil
		{"send_like", `{}`},                                // 失败分支也要有
		{"nope", `{}`},
	}
	for _, c := range cases {
		out := rawCall(t, s, "/"+c.action+"?access_token=secret", c.body, "application/json")
		if _, ok := out["message"]; !ok {
			t.Fatalf("%s: 响应缺少 message 键（客户端会 KeyError）: %v", c.action, out)
		}
		if _, ok := out["retcode"]; !ok {
			t.Fatalf("%s: 响应缺少 retcode 键", c.action)
		}
		if _, ok := out["status"]; !ok {
			t.Fatalf("%s: 响应缺少 status 键", c.action)
		}
		if _, ok := out["data"]; !ok {
			t.Fatalf("%s: 响应缺少 data 键（成功时应为 null 而不是消失）", c.action)
		}
	}
}

// P0-5：auto_escape=true 时整段当纯文本，不解析 CQ 码。
func TestAutoEscape(t *testing.T) {
	s, b := newTestServer(t)

	// 1) 缺省：按 CQ 码解析
	_, r := call(t, s, "POST", "/send_private_msg?access_token=secret",
		`{"user_id":1,"message":"a[CQ:at,qq=5]b"}`, "application/json", "")
	if r.RetCode != RetOK {
		t.Fatalf("retcode=%d (%s)", r.RetCode, r.Message)
	}
	if got := b.sentAt(0); !strings.Contains(got, "[CQ:at,qq=5]") || strings.Contains(got, "&#91;") {
		t.Fatalf("缺省应解析成 at 段: %s", got)
	}

	// 2) auto_escape=true：CQ 字样必须原样保留（被当作普通文本转义后输出）
	_, r = call(t, s, "POST", "/send_private_msg?access_token=secret",
		`{"user_id":1,"message":"a[CQ:at,qq=5]b","auto_escape":true}`, "application/json", "")
	if r.RetCode != RetOK {
		t.Fatalf("retcode=%d (%s)", r.RetCode, r.Message)
	}
	got := b.sentAt(1)
	// 文本形态序列化时 [ ] 会被转义成 HTML 实体，这是 CQ 规范要求的。
	// 判据：如果被解析成 at 段，序列化结果会是裸的 "[CQ:at,qq=5]"；
	// 现在方括号成了实体，说明它确实被当成一个字面文本段。
	if strings.Contains(got, "[CQ:at") {
		t.Fatalf("auto_escape=true 仍解析了 CQ 码（出现了裸 CQ 段）: %s", got)
	}
	if !strings.Contains(got, "&#91;CQ:at,qq=5&#93;") {
		t.Fatalf("auto_escape=true 应把整段当纯文本: %s", got)
	}
	// 3) auto_escape 用字符串形态（query/urlencoded 里没有布尔类型）
	b.sent = nil
	_, r = call(t, s, "GET", "/send_private_msg?access_token=secret&user_id=1&message=[CQ:at,qq=9]&auto_escape=true", "", "", "")
	if r.RetCode != RetOK {
		t.Fatalf("retcode=%d (%s)", r.RetCode, r.Message)
	}
	if strings.Contains(b.sentAt(0), "[CQ:at") || !strings.Contains(b.sentAt(0), "&#91;CQ:at,qq=9&#93;") {
		t.Fatalf("query 形态的 auto_escape=true 未生效: %s", b.sentAt(0))
	}

	// 4) auto_escape=false 显式关闭 == 缺省
	b.sent = nil
	_, r = call(t, s, "POST", "/send_group_msg?access_token=secret",
		`{"group_id":2,"message":"[CQ:at,qq=7]","auto_escape":false}`, "application/json", "")
	if r.RetCode != RetOK || !strings.Contains(b.sentAt(0), "[CQ:at,qq=7]") {
		t.Fatalf("auto_escape=false 应解析 CQ 码: ret=%d sent=%v", r.RetCode, b.sent)
	}
}

// auto_escape 对段数组形态无影响（段已经是结构化数据，没有可转义的东西）。
func TestAutoEscapeWithSegmentArray(t *testing.T) {
	s, b := newTestServer(t)
	_, r := call(t, s, "POST", "/send_private_msg?access_token=secret",
		`{"user_id":1,"auto_escape":true,"message":[{"type":"text","data":{"text":"[CQ:at,qq=1]"}}]}`,
		"application/json", "")
	if r.RetCode != RetOK {
		t.Fatalf("retcode=%d (%s)", r.RetCode, r.Message)
	}
	if !strings.Contains(b.sentAt(0), "&#91;CQ:at,qq=1&#93;") {
		t.Fatalf("段数组文本应原样保留为文本: %s", b.sentAt(0))
	}
}

// boolVal 的字符串识别表（query/表单形态依赖它）
func TestBoolValForms(t *testing.T) {
	cases := []struct {
		v    any
		want bool
	}{
		{true, true}, {false, false},
		{"true", true}, {"TRUE", true}, {"1", true}, {"yes", true}, {"on", true}, {" true ", true},
		{"false", false}, {"0", false}, {"no", false}, {float64(1), true}, {float64(0), false},
		{int64(1), true}, {nil, false},
	}
	for _, c := range cases {
		if got := boolVal(map[string]any{"k": c.v}, "k"); got != c.want {
			t.Fatalf("boolVal(%v)=%v want %v", c.v, got, c.want)
		}
	}
}
