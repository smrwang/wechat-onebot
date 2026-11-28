package onebot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type fakeBackend struct {
	mu       sync.Mutex
	loggedIn bool
	sent     []string
}

func (f *fakeBackend) record(s string) {
	f.mu.Lock()
	f.sent = append(f.sent, s)
	f.mu.Unlock()
}

func (f *fakeBackend) sentCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

func (f *fakeBackend) sentAt(i int) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(f.sent) {
		return ""
	}
	return f.sent[i]
}

func (f *fakeBackend) Login() (LoginInfo, error) {
	if !f.loggedIn {
		return LoginInfo{}, errNotLogin
	}
	return LoginInfo{UserID: 10086, Nickname: "tester"}, nil
}
func (f *fakeBackend) Status() Status {
	return Status{Online: f.loggedIn, Good: f.loggedIn, Backend: "fake"}
}
func (f *fakeBackend) SendPrivate(uid int64, m []Segment) (int64, error) {
	f.record("private:" + itoa(uid) + ":" + String(m))
	return 1, nil
}
func (f *fakeBackend) SendGroup(gid int64, m []Segment) (int64, error) {
	f.record("group:" + itoa(gid) + ":" + String(m))
	return 2, nil
}
func (f *fakeBackend) DeleteMsg(int64) error { return nil }
func (f *fakeBackend) GetMsg(int64) (map[string]any, error) {
	return map[string]any{"message_id": 1}, nil
}
func (f *fakeBackend) GetGroupMsgHistory(gid int64, count int, seq int64) ([]map[string]any, error) {
	f.record("grouphist:" + itoa(gid) + ":" + itoa(int64(count)))
	return []map[string]any{{"message_id": 10, "message_type": "group"}}, nil
}
func (f *fakeBackend) GetFriendMsgHistory(uid int64, count int, seq int64) ([]map[string]any, error) {
	f.record("friendhist:" + itoa(uid) + ":" + itoa(int64(count)))
	return []map[string]any{{"message_id": 11, "message_type": "private"}}, nil
}
func (f *fakeBackend) FriendList() ([]map[string]any, error) {
	return []map[string]any{{"user_id": 1}}, nil
}
func (f *fakeBackend) GroupList() ([]map[string]any, error) {
	return []map[string]any{{"group_id": 2}}, nil
}
func (f *fakeBackend) GroupMemberList(int64) ([]map[string]any, error) {
	return []map[string]any{{"user_id": 3}}, nil
}
func (f *fakeBackend) CanSendImage() bool  { return true }
func (f *fakeBackend) CanSendRecord() bool { return false }

func newTestServer(t *testing.T) (*Server, *fakeBackend) {
	t.Helper()
	b := &fakeBackend{loggedIn: true}
	s := New(Config{SelfID: 10086, AccessToken: "secret", HTTPAddr: "127.0.0.1:0"}, b)
	return s, b
}

func call(t *testing.T, s *Server, method, target, body, ct, auth string) (*httptest.ResponseRecorder, APIResponse) {
	t.Helper()
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if ct != "" {
		r.Header.Set("Content-Type", ct)
	}
	if auth != "" {
		r.Header.Set("Authorization", auth)
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	var resp APIResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return w, resp
}

func TestAuth(t *testing.T) {
	s, _ := newTestServer(t)
	if w, _ := call(t, s, "GET", "/get_login_info", "", "", ""); w.Code != 401 {
		t.Fatalf("无 token 应 401，得到 %d", w.Code)
	}
	if w, _ := call(t, s, "GET", "/get_login_info", "", "", "Bearer wrong"); w.Code != 401 {
		t.Fatalf("错误 token 应 401，得到 %d", w.Code)
	}
	if w, r := call(t, s, "GET", "/get_login_info", "", "", "Bearer secret"); w.Code != 200 || r.RetCode != 0 {
		t.Fatalf("正确 token 应 200/0，得到 %d/%d", w.Code, r.RetCode)
	}
	if w, r := call(t, s, "GET", "/get_login_info?access_token=secret", "", "", ""); w.Code != 200 || r.RetCode != 0 {
		t.Fatalf("query token 应放行，得到 %d/%d", w.Code, r.RetCode)
	}
}

func TestParamForms(t *testing.T) {
	s, b := newTestServer(t)

	// 1) GET query
	_, r := call(t, s, "GET", "/send_private_msg?user_id=42&message=hi&access_token=secret", "", "", "")
	if r.RetCode != 0 || b.sentCount() != 1 || !strings.Contains(b.sentAt(0), "private:42:hi") {
		t.Fatalf("GET 参数解析失败: %+v sent=%v", r, b.sent)
	}

	// 2) POST JSON（字符串消息=CQ 码）
	_, r = call(t, s, "POST", "/send_group_msg?access_token=secret",
		`{"group_id":777,"message":"a[CQ:at,qq=1]b"}`, "application/json", "")
	if r.RetCode != 0 || b.sentCount() != 2 || !strings.Contains(b.sentAt(1), "group:777:a[CQ:at,qq=1]b") {
		t.Fatalf("JSON 参数解析失败: %+v sent=%v", r, b.sent)
	}

	// 3) POST JSON（段数组）
	_, r = call(t, s, "POST", "/send_private_msg?access_token=secret",
		`{"user_id":9,"message":[{"type":"text","data":{"text":"x"}},{"type":"at","data":{"qq":"5"}}]}`,
		"application/json", "")
	if r.RetCode != 0 || b.sentCount() != 3 || !strings.Contains(b.sentAt(2), "[CQ:at,qq=5]") {
		t.Fatalf("段数组解析失败: %+v sent=%v", r, b.sent)
	}

	// 4) POST urlencoded
	_, r = call(t, s, "POST", "/send_private_msg?access_token=secret",
		`user_id=11&message=form`, "application/x-www-form-urlencoded", "")
	if r.RetCode != 0 || b.sentCount() != 4 || !strings.Contains(b.sentAt(3), "private:11:form") {
		t.Fatalf("urlencoded 解析失败: %+v sent=%v", r, b.sent)
	}
}

func TestDispatchCodes(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []struct {
		action string
		want   int
	}{
		{"send_like", RetNoAbility},       // 微信无能力
		{"set_group_ban", RetNoAbility},   // 微信无能力
		{"get_forward_msg", RetNoAbility}, // 未实现（todo）
		{"not_an_action", RetUnsupported}, // 未知
		{"send_private_msg", RetBadParam}, // 缺 user_id → 100（参数错误，不是服务端故障）
		{"get_login_info", RetOK},
	}
	for _, c := range cases {
		_, r := call(t, s, "POST", "/"+c.action+"?access_token=secret", "{}", "application/json", "")
		if r.RetCode != c.want {
			t.Fatalf("%s: retcode=%d want %d (%s)", c.action, r.RetCode, c.want, r.Message)
		}
	}
}

func TestNoLogin(t *testing.T) {
	b := &fakeBackend{loggedIn: false}
	s := New(Config{SelfID: 1, AccessToken: "secret", HTTPAddr: "127.0.0.1:0"}, b)
	_, r := call(t, s, "GET", "/get_login_info?access_token=secret", "", "", "")
	if r.RetCode != RetNotLogin {
		t.Fatalf("未登录应 1403，得到 %d", r.RetCode)
	}
}

func TestValidateConfig(t *testing.T) {
	if err := ValidateConfig(Config{HTTPAddr: "127.0.0.1:5700"}); err == nil {
		t.Fatal("缺 token 应报错")
	}
	if err := ValidateConfig(Config{AccessToken: "x"}); err == nil {
		t.Fatal("无通道应报错")
	}
	if err := ValidateConfig(Config{AccessToken: "x", HTTPAddr: "127.0.0.1:5700"}); err != nil {
		t.Fatalf("合法配置被拒: %v", err)
	}
}

func TestHealth(t *testing.T) {
	s, _ := newTestServer(t)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 200 {
		t.Fatalf("health 应 200，得到 %d", w.Code)
	}
}

// ---- fakeBackend 的新接口实现（测试用最小实现）----

func (f *fakeBackend) GroupMemberInfo(int64, int64) (map[string]any, error) {
	return map[string]any{"user_id": 3}, nil
}
func (f *fakeBackend) GroupInfo(int64) (map[string]any, error) {
	return map[string]any{"group_id": 2}, nil
}
func (f *fakeBackend) StrangerInfo(int64) (map[string]any, error) {
	return nil, ErrNoAbility
}
func (f *fakeBackend) SetGroupKick(int64, int64, bool) error  { return ErrNoAbility }
func (f *fakeBackend) SetGroupAdmin(int64, int64, bool) error { return ErrNoAbility }
func (f *fakeBackend) SetGroupCard(int64, int64, string) error {
	return nil
}
func (f *fakeBackend) SetGroupLeave(int64, bool) error                { return nil }
func (f *fakeBackend) SetFriendAddRequest(string, bool, string) error { return nil }
func (f *fakeBackend) SetGroupAddRequest(string, string, bool, string) error {
	return nil
}
func (f *fakeBackend) GetForwardMsg(string) ([]map[string]any, error) {
	return nil, ErrNoAbility
}
func (f *fakeBackend) GetImage(string) (map[string]any, error) { return nil, ErrNoAbility }
func (f *fakeBackend) GetRecord(string, string) (map[string]any, error) {
	return nil, ErrNoAbility
}
func (f *fakeBackend) GetCredentials() (map[string]any, error) {
	return map[string]any{"wxid": "wxid_test"}, nil
}
