package onebot

// 反向 WebSocket 集成测试：真实 TCP 握手 + 真实帧 + 真实 JSON。
// mock 服务端实现了 RFC6455 服务端侧（握手/读掩码帧/写非掩码帧），不依赖任何第三方库。

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

type mockConn struct {
	c  net.Conn
	br *bufio.Reader
}

func (m *mockConn) readFrame() (byte, []byte, error) {
	var h [2]byte
	if _, err := readFull(m.br, h[:]); err != nil {
		return 0, nil, err
	}
	op := h[0] & 0x0F
	n := int(h[1] & 0x7F)
	if n == 126 {
		var b [2]byte
		if _, err := readFull(m.br, b[:]); err != nil {
			return 0, nil, err
		}
		n = int(binary.BigEndian.Uint16(b[:]))
	} else if n == 127 {
		var b [8]byte
		if _, err := readFull(m.br, b[:]); err != nil {
			return 0, nil, err
		}
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	var mask [4]byte
	masked := h[1]&0x80 != 0
	if masked {
		if _, err := readFull(m.br, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	buf := make([]byte, n)
	if _, err := readFull(m.br, buf); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range buf {
			buf[i] ^= mask[i%4]
		}
	}
	return op, buf, nil
}

func (m *mockConn) writeText(p []byte) error {
	hdr := []byte{0x81}
	n := len(p)
	switch {
	case n < 126:
		hdr = append(hdr, byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, 126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 127)
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(n))
		hdr = append(hdr, b[:]...)
	}
	_, err := m.c.Write(append(hdr, p...))
	return err
}

func readFull(r *bufio.Reader, b []byte) (int, error) {
	n := 0
	for n < len(b) {
		m, err := r.Read(b[n:])
		n += m
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

type mockWSServer struct {
	ln       net.Listener
	accepted chan *mockConn
	headers  chan http.Header
}

func newMockWSServer(t *testing.T) *mockWSServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	m := &mockWSServer{ln: ln, accepted: make(chan *mockConn, 8), headers: make(chan http.Header, 8)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go m.handshake(c)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return m
}

func (m *mockWSServer) handshake(c net.Conn) {
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		c.Close()
		return
	}
	if !strings.HasPrefix(line, "GET ") {
		c.Close()
		return
	}
	h := http.Header{}
	for {
		l, err := br.ReadString('\n')
		if err != nil {
			c.Close()
			return
		}
		l = strings.TrimRight(l, "\r\n")
		if l == "" {
			break
		}
		k, v, ok := strings.Cut(l, ":")
		if ok {
			h.Set(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
	key := h.Get("Sec-WebSocket-Key")
	sum := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(sum[:])
	resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := c.Write([]byte(resp)); err != nil {
		c.Close()
		return
	}
	mc := &mockConn{c: c, br: br}
	m.headers <- h.Clone()
	m.accepted <- mc
}

// 完整链路：握手头 → action 请求/响应(echo 关联) → 心跳事件 → 断线重连
func TestWSReverseIntegration(t *testing.T) {
	m := newMockWSServer(t)
	b := &fakeBackend{loggedIn: true}
	s := New(Config{
		SelfID:      10086,
		AccessToken: "secret",
		WSURLs:      []string{"ws://" + m.ln.Addr().String() + "/onebot/v11/ws"},
		WSRole:      "universal",
		HeartbeatMS: 150,
	}, b)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Start(ctx)

	// 1) 连接建立 + 鉴权/角色头
	var c1 *mockConn
	var h1 http.Header
	select {
	case h1 = <-m.headers:
		c1 = <-m.accepted
	case <-time.After(5 * time.Second):
		t.Fatal("超时：mock 服务端未收到连接")
	}
	if got := h1.Get("X-Self-ID"); got != "10086" {
		t.Fatalf("X-Self-ID = %q", got)
	}
	if got := h1.Get("X-Client-Role"); got != "universal" {
		t.Fatalf("X-Client-Role = %q", got)
	}
	if got := h1.Get("Authorization"); got != "Bearer secret" {
		t.Fatalf("Authorization = %q", got)
	}

	// 2) 服务端下发 action 请求，客户端必须按 echo 回包
	req, _ := json.Marshal(map[string]any{"action": "get_login_info", "params": map[string]any{}, "echo": "e-42"})
	if err := c1.writeText(req); err != nil {
		t.Fatal(err)
	}
	c1.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	op, payload, err := c1.readFrame()
	if err != nil {
		t.Fatalf("读响应失败: %v", err)
	}
	if op != 0x1 {
		t.Fatalf("opcode = %x", op)
	}
	var resp struct {
		Status  string `json:"status"`
		RetCode int    `json:"retcode"`
		Data    struct {
			UserID   int64  `json:"user_id"`
			Nickname string `json:"nickname"`
		} `json:"data"`
		Echo string `json:"echo"`
	}
	if err := json.Unmarshal(payload, &resp); err != nil {
		t.Fatalf("响应不是 JSON: %v (%s)", err, payload)
	}
	if resp.RetCode != 0 || resp.Echo != "e-42" || resp.Data.UserID != 10086 {
		t.Fatalf("响应内容不符: %+v", resp)
	}

	// 3) 心跳事件推送
	var gotHB bool
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c1.c.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, p, err := c1.readFrame()
		if err != nil {
			break
		}
		var ev map[string]any
		if json.Unmarshal(p, &ev) == nil && ev["post_type"] == "meta_event" && ev["meta_event_type"] == "heartbeat" {
			gotHB = true
			break
		}
	}
	if !gotHB {
		t.Fatal("未收到心跳事件")
	}

	// 4) 断线重连：分别等待"握手头"和"新连接"，各自有超时（不能串行阻塞）
	c1.c.Close()
	select {
	case h2 := <-m.headers:
		if h2.Get("X-Self-ID") != "10086" {
			t.Fatalf("重连后 X-Self-ID = %q", h2.Get("X-Self-ID"))
		}
	case <-time.After(8 * time.Second):
		t.Fatal("断线后未重连（未收到握手）")
	}
	select {
	case <-m.accepted:
	case <-time.After(8 * time.Second):
		t.Fatal("断线后未重连（未建立连接）")
	}
}

// 非法 JSON 帧不得让连接崩溃
func TestWSBadFrameIgnored(t *testing.T) {
	m := newMockWSServer(t)
	s := New(Config{SelfID: 1, AccessToken: "t", WSURLs: []string{"ws://" + m.ln.Addr().String()}, WSRole: "universal"}, &fakeBackend{loggedIn: true})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Start(ctx)

	var c *mockConn
	select {
	case <-m.headers:
		c = <-m.accepted
	case <-time.After(5 * time.Second):
		t.Fatal("未连接")
	}
	_ = c.writeText([]byte("{not json"))
	// 随后发一个合法请求，应仍能响应
	req, _ := json.Marshal(map[string]any{"action": "get_version_info", "echo": 1})
	_ = c.writeText(req)
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, p, err := c.readFrame()
	if err != nil {
		t.Fatalf("非法帧后连接不可用: %v", err)
	}
	if !strings.Contains(string(p), "v11") {
		t.Fatalf("响应异常: %s", p)
	}
}

// 配置校验：role 缺省应回落到 universal
func TestWSRoleDefault(t *testing.T) {
	s := New(Config{SelfID: 1, AccessToken: "t", HTTPAddr: "127.0.0.1:0"}, &fakeBackend{})
	if s.cfg.WSRole != "universal" {
		t.Fatalf("role 默认值 = %q", s.cfg.WSRole)
	}
	_ = fmt.Sprint(time.Second)
}
