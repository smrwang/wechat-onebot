package onebot

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// P0-1：参数错误必须是 100，不能落到 1400。
//
// 这两者对客户端是不同指令：100 = 改请求重试；1400 = 服务端状态不对、别重试。
// 场景：下游 SDK 把 user_id 当字符串传了个非数字，收到 1400 会以为适配器挂了
// 并停止重推，实际只是自己拼错了参数。

func TestBadParamSentinel(t *testing.T) {
	// 哨兵必须能被 errors.Is 认出，且保留上下文
	err := NewBadParam("user_id 不是合法整数")
	if !errors.Is(err, ErrBadParam) {
		t.Fatalf("NewBadParam 未包装 ErrBadParam: %v", err)
	}
	if !strings.Contains(err.Error(), "user_id") {
		t.Fatalf("丢上下文: %v", err)
	}
	// 包装后的 errors.Is 仍成立（errToResponse 依赖这一点）
	wrapped := fmt.Errorf("outer: %w", err)
	if !errors.Is(wrapped, ErrBadParam) {
		t.Fatal("多层包装后 errors.Is 失效")
	}
}

func TestI64ReturnsBadParam(t *testing.T) {
	cases := []struct {
		name string
		p    map[string]any
	}{
		{"缺参数", map[string]any{}},
		{"null", map[string]any{"user_id": nil}},
		{"非数字字符串", map[string]any{"user_id": "abc"}},
		{"非数值类型", map[string]any{"user_id": []any{1}}},
		{"非整数浮点", map[string]any{"user_id": 1.5}},
	}
	for _, c := range cases {
		_, err := i64(c.p, "user_id")
		if !errors.Is(err, ErrBadParam) {
			t.Fatalf("%s: 期望 ErrBadParam，得到 %v", c.name, err)
		}
	}
	// 正常路径仍要通
	if v, err := i64(map[string]any{"user_id": "4900767961925764233"}, "user_id"); err != nil || v != 4900767961925764233 {
		t.Fatalf("int64 字符串解析失败: v=%d err=%v", v, err)
	}
}

// 所有"参数错误"入口都要映射成 100，一条都不能漏回 1400。
func TestErrToResponseBadParam(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"ErrBadParam", NewBadParam("x"), RetBadParam},
		{"包装后的 ErrBadParam", fmt.Errorf("层二: %w", NewBadParam("x")), RetBadParam},
		// 微信实现层用文本哨兵表达参数错误，没有包装链，必须按前缀认出来
		{"微信层文本哨兵", errors.New("bad parameter: wechat: unexpected db schema"), RetBadParam},
		{"无能力", ErrNoAbility, RetNoAbility},
		{"未登录", errNotLogin, RetNotLogin},
		{"其他未知", errors.New("boom"), RetState},
	}
	for _, c := range cases {
		if got := errToResponse(c.err).RetCode; got != c.want {
			t.Fatalf("%s: retcode=%d want %d", c.name, got, c.want)
		}
	}
}

// 端到端：HTTP 层对每一类参数错误都回 100，且 message 里有可读原因。
func TestHTTPBadParamRetcode100(t *testing.T) {
	s, b := newTestServer(t)
	cases := []struct {
		name   string
		action string
		body   string
	}{
		{"缺 user_id", "send_private_msg", `{"message":"x"}`},
		{"user_id 非法", "send_private_msg", `{"user_id":"abc","message":"x"}`},
		{"缺 group_id", "send_group_msg", `{"message":"x"}`},
		{"缺 message", "send_private_msg", `{"user_id":1}`},
		{"message 类型错", "send_private_msg", `{"user_id":1,"message":123}`},
		{"message 段数组元素非对象", "send_private_msg", `{"user_id":1,"message":[1,2]}`},
		{"message 段缺 type", "send_private_msg", `{"user_id":1,"message":[{"data":{}}]}`},
		{"delete_msg 缺 message_id", "delete_msg", `{}`},
		{"get_msg message_id 非法", "get_msg", `{"message_id":"xyz"}`},
	}
	for _, c := range cases {
		w, r := call(t, s, "POST", "/"+c.action+"?access_token=secret", c.body, "application/json", "")
		if w.Code != 200 {
			t.Fatalf("%s: HTTP 状态应恒为 200，得到 %d", c.name, w.Code)
		}
		if r.RetCode != RetBadParam {
			t.Fatalf("%s: retcode=%d want %d (%s)", c.name, r.RetCode, RetBadParam, r.Message)
		}
		if r.Message == "" {
			t.Fatalf("%s: 100 响应必须带 message 说明原因", c.name)
		}
	}
	// 参数错误不该把消息发出去
	if b.sentCount() != 0 {
		t.Fatalf("参数非法时不应触发发送，实际发了 %d 条", b.sentCount())
	}
}

// send_msg 的 message_type 取值非法是参数错误 → 100（不是 1400）。
func TestSendMsgBadMessageType(t *testing.T) {
	s, b := newTestServer(t)
	_, r := call(t, s, "POST", "/send_msg?access_token=secret",
		`{"message_type":"channel","user_id":1,"message":"x"}`, "application/json", "")
	if r.RetCode != RetBadParam {
		t.Fatalf("非法 message_type: retcode=%d want %d (%s)", r.RetCode, RetBadParam, r.Message)
	}
	if b.sentCount() != 0 {
		t.Fatalf("message_type 非法时不应发送，实际发了 %d 条", b.sentCount())
	}
}

// 反过来确认：真正的服务端故障仍必须是 1400，不能被"参数化"掩盖。
func TestUnknownErrorStillState(t *testing.T) {
	s, _ := newTestServer(t)
	s.backend = &brokenBackend{fakeBackend: fakeBackend{loggedIn: true}}
	_, r := call(t, s, "GET", "/get_friend_list?access_token=secret", "", "", "")
	if r.RetCode != RetState {
		t.Fatalf("未知故障应为 1400，得到 %d (%s)", r.RetCode, r.Message)
	}
}

type brokenBackend struct{ fakeBackend }

func (b *brokenBackend) FriendList() ([]map[string]any, error) {
	return nil, errors.New("disk on fire")
}
