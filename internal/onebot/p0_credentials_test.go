package onebot

import (
	"encoding/json"
	"strings"
	"testing"
)

// P0-7：get_credentials 解析参数并如实返回微信语义；get_cookies / get_csrf_token 保持 1404。
//
// 背景：微信不是 HTTP-web 会话模型，整个体系里不存在 cookie / csrf_token。
// 真返回假值会让下游拿它去发 HTTP 请求，失败点跑到更远的地方，排障成本更高。
// 需要身份标识请用 get_credentials（wxid / uin）。

// credBackend 返回微信语义的凭证字段（模拟 wechat.Backend 的实际实现）。
type credBackend struct{ fakeBackend }

func (b *credBackend) GetCredentials() (map[string]any, error) {
	return map[string]any{
		"wxid":      "wxid_self",
		"uin":       int64(12345),
		"nickname":  "我自己",
		"x_backend": "db",
	}, nil
}

func TestGetCredentialsReturnsWeChatFields(t *testing.T) {
	s, _ := newTestServer(t)
	s.backend = &credBackend{fakeBackend: fakeBackend{loggedIn: true}}
	out := rawCall(t, s, "/get_credentials?access_token=secret", `{}`, "application/json")
	if out["retcode"] != float64(RetOK) {
		t.Fatalf("retcode=%v (%v)", out["retcode"], out["message"])
	}
	data, ok := out["data"].(map[string]any)
	if !ok {
		t.Fatalf("data 不是对象: %v", out["data"])
	}
	if data["wxid"] != "wxid_self" {
		t.Fatalf("缺 wxid: %v", data)
	}
	// 绝不伪造 cookie：下游会拿它去发 HTTP 请求
	for _, k := range []string{"cookies", "csrf_token", "token", "bkn"} {
		if _, has := data[k]; has {
			t.Fatalf("不应返回 %s（微信无该概念）: %v", k, data)
		}
	}
}

// domain 参数：微信侧没有"按域取 cookie"的概念，但传了不能被无声吃掉——
// 如实带回 x_domain_ignored，调用方才知道服务端看到了这个参数。
func TestGetCredentialsDomainParam(t *testing.T) {
	s, _ := newTestServer(t)
	s.backend = &credBackend{fakeBackend: fakeBackend{loggedIn: true}}

	out := rawCall(t, s, "/get_credentials?access_token=secret",
		`{"domain":"qun.qq.com"}`, "application/json")
	data := out["data"].(map[string]any)
	if data["x_domain_ignored"] != "qun.qq.com" {
		t.Fatalf("domain 参数被无声丢弃: %v", data)
	}
	if data["wxid"] != "wxid_self" {
		t.Fatalf("带 domain 时仍应返回微信凭证: %v", data)
	}

	// 不传 domain 时不出现该键（不塞空串噪音）
	out = rawCall(t, s, "/get_credentials?access_token=secret", `{}`, "application/json")
	data = out["data"].(map[string]any)
	if _, has := data["x_domain_ignored"]; has {
		t.Fatalf("未传 domain 时不该出现 x_domain_ignored: %v", data)
	}
}

// get_cookies / get_csrf_token 恒 1404，且 message 要说明是"微信无此概念"而不是"没实现"。
func TestCookiesAndCsrfPermanently1404(t *testing.T) {
	s, _ := newTestServer(t)
	for _, action := range []string{"get_cookies", "get_csrf_token"} {
		out := rawCall(t, s, "/"+action+"?access_token=secret", `{"domain":"qun.qq.com"}`, "application/json")
		if out["retcode"] != float64(RetNoAbility) {
			t.Fatalf("%s: retcode=%v want 1404", action, out["retcode"])
		}
		msg, _ := out["message"].(string)
		if msg == "" {
			t.Fatalf("%s: 1404 必须带原因", action)
		}
		// 不能说是"未实现"——它是永久限制，不是阶段进度
		if strings.Contains(msg, "not implemented") {
			t.Fatalf("%s: 应说明微信无此概念，而不是'未实现': %s", action, msg)
		}
	}
}

// 覆盖矩阵里这三条的状态必须与代码一致（防止有人"顺手"把 get_cookies 改成可调用）。
func TestCredentialActionsCoverageConsistent(t *testing.T) {
	s, _ := newTestServer(t)
	s.backend = &credBackend{fakeBackend: fakeBackend{loggedIn: true}}
	want := map[string]int{
		"get_credentials": RetOK,
		"get_cookies":     RetNoAbility,
		"get_csrf_token":  RetNoAbility,
	}
	for action, code := range want {
		out := rawCall(t, s, "/"+action+"?access_token=secret", `{}`, "application/json")
		if out["retcode"] != float64(code) {
			t.Fatalf("%s: retcode=%v want %d", action, out["retcode"], code)
		}
	}
	// 三个动作都必须登记在表里，不能靠 default 兜底
	for _, a := range []string{"get_cookies", "get_csrf_token"} {
		if !noAbilityActions[a] {
			t.Fatalf("%s 必须显式登记为无能力动作（否则 1404 来源不明）", a)
		}
	}
	if noAbilityActions["get_credentials"] {
		t.Fatal("get_credentials 是可实现的，不该登记为无能力")
	}
}

// APIResponse 的 echo 语义单测（不经过 HTTP，直接验序列化）。
func TestAPIResponseEchoSerialization(t *testing.T) {
	// 未回填：键不出现
	b, err := json.Marshal(OK(nil))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"echo"`) {
		t.Fatalf("未回填 echo 时不该出现该键: %s", b)
	}
	// 回填 nil：必须出现 "echo":null
	b, _ = json.Marshal(OK(nil).WithEcho(nil, true))
	if !strings.Contains(string(b), `"echo":null`) {
		t.Fatalf("显式回填 null 时应出现 echo 键: %s", b)
	}
	// 回填零值：0 / "" / false 都不能被吞
	for _, c := range []struct {
		v    any
		want string
	}{
		{0, `"echo":0`},
		{"", `"echo":""`},
		{false, `"echo":false`},
	} {
		b, _ = json.Marshal(OK(nil).WithEcho(c.v, true))
		if !strings.Contains(string(b), c.want) {
			t.Fatalf("零值 echo 被吞: want %s got %s", c.want, b)
		}
	}
	// message 键恒存在（P0-4）
	b, _ = json.Marshal(OK(map[string]any{"x": 1}))
	if !strings.Contains(string(b), `"message"`) {
		t.Fatalf("成功响应缺 message 键: %s", b)
	}
	b, _ = json.Marshal(Async())
	if !strings.Contains(string(b), `"message"`) {
		t.Fatalf("async 响应缺 message 键: %s", b)
	}
}
