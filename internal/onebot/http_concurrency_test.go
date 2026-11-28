package onebot

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// HTTP 并发：多个 goroutine 同时打同一个 action，响应必须各自正确（不能串包）
func TestHTTPConcurrent(t *testing.T) {
	s, b := newTestServer(t)
	const N = 50
	var wg sync.WaitGroup
	errs := make(chan string, N)
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			uid := 1000 + i
			body := `{"user_id":` + itoa(int64(uid)) + `,"message":"m` + itoa(int64(i)) + `"}`
			req := httptest.NewRequest("POST", "/send_private_msg?access_token=secret", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			var r APIResponse
			if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
				errs <- "响应不是 JSON: " + err.Error()
				return
			}
			if r.RetCode != 0 {
				errs <- "retcode=" + itoa(int64(r.RetCode)) + " msg=" + r.Message
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if got := b.sentCount(); got != N {
		t.Fatalf("应发送 %d 条，实际 %d（并发丢写 → backend 必须线程安全）", N, got)
	}
	// 校验没有串包：每条都必须有正确前缀与唯一 uid
	seen := map[string]bool{}
	for i := 0; i < N; i++ {
		s := b.sentAt(i)
		if !strings.HasPrefix(s, "private:") {
			t.Fatalf("串包: %s", s)
		}
		if seen[s] {
			t.Fatalf("重复写入同一请求: %s", s)
		}
		seen[s] = true
	}
}

// 超时：慢 backend 不应导致 handler 永久阻塞（这里验证 handler 本身无死锁，超时由调用方控制）
func TestHTTPSlowBackend(t *testing.T) {
	slow := &slowBackend{delay: 50 * time.Millisecond}
	s := New(Config{SelfID: 1, AccessToken: "secret", HTTPAddr: "127.0.0.1:0"}, slow)

	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest("GET", "/get_login_info?access_token=secret", nil)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("状态码 %d", w.Code)
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("慢 backend 导致 handler 卡死")
	}
}

// 异常报文：非法 JSON / 空 body / 超大 body / 错误 Content-Type
func TestHTTPBadPayloads(t *testing.T) {
	s, _ := newTestServer(t)
	cases := []struct {
		name string
		body string
		ct   string
		want int
	}{
		{"非法JSON", `{not json`, "application/json", RetBadParam},
		{"空JSON", ``, "application/json", RetBadParam}, // 缺参数 → 100
		{"数组而非对象", `[1,2,3]`, "application/json", RetBadParam},
		{"字符串消息缺user_id", `{"message":"x"}`, "application/json", RetBadParam},
		{"未知ContentType", `user_id=1&message=x`, "text/plain", RetBadParam},
	}
	for _, c := range cases {
		req := httptest.NewRequest("POST", "/send_private_msg?access_token=secret", strings.NewReader(c.body))
		req.Header.Set("Content-Type", c.ct)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		var r APIResponse
		_ = json.Unmarshal(w.Body.Bytes(), &r)
		if r.RetCode != c.want {
			t.Fatalf("%s: retcode=%d want %d (%s)", c.name, r.RetCode, c.want, r.Message)
		}
	}
}

// 超长 message 参数不应崩溃
func TestHTTPHugeMessage(t *testing.T) {
	s, _ := newTestServer(t)
	big := strings.Repeat("A", 200000)
	body := `{"user_id":1,"message":"` + big + `"}`
	req := httptest.NewRequest("POST", "/send_private_msg?access_token=secret", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("超长消息应正常处理（200），得到 %d", w.Code)
	}
}

// 未知路径应返回 102 而不是 404 崩掉
func TestHTTPUnknownAction(t *testing.T) {
	s, _ := newTestServer(t)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", "/definitely_not_an_action?access_token=secret", nil))
	if w.Code != 200 {
		t.Fatalf("未知 action 应 200 + retcode 102，得到 %d", w.Code)
	}
	var r APIResponse
	_ = json.Unmarshal(w.Body.Bytes(), &r)
	if r.RetCode != RetUnsupported {
		t.Fatalf("retcode=%d want %d", r.RetCode, RetUnsupported)
	}
}

// 关闭期间推送事件不应 panic
func TestPushEventAfterClose(t *testing.T) {
	s, _ := newTestServer(t)
	s.closing.Store(true)
	s.PushEvent(map[string]any{"post_type": "meta_event"})
}

type slowBackend struct {
	fakeBackend
	delay time.Duration
}

func (s *slowBackend) Login() (LoginInfo, error) {
	time.Sleep(s.delay)
	return LoginInfo{UserID: 1, Nickname: "slow"}, nil
}
func (s *slowBackend) Status() Status { return Status{Online: true, Good: true, Backend: "slow"} }
