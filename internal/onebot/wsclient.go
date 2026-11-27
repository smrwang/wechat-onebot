package onebot

// 反向 WebSocket 客户端：
//   - 连出时携带 X-Self-ID / X-Client-Role / Authorization: Bearer
//   - 支持 api / event / universal 三种角色
//   - universal/api 角色可接收 action 请求并按 echo 回包
//   - 断线指数退避重连（1,2,4,8,16,30s 上限，带抖动）
//   - 心跳按 meta_event.heartbeat 周期推送

import (
	"context"
	"encoding/json"
	"log"
	"math/rand"
	"net/http"
	"sync"
	"time"
)

type wsClient struct {
	srv  *Server
	url  string
	role string

	mu   sync.Mutex
	conn *WSConn
}

// Start 启动所有反向 WS 连接与心跳（阻塞直到 ctx 结束）。
// startPump 让支持主动泵事件的 Backend 把事件推进 Server。
// 协议层只依赖 Pumpable 契约，不关心底层是内存扫描还是别的实现。
func (s *Server) startPump(ctx context.Context) {
	p, ok := s.backend.(Pumpable)
	if !ok {
		return
	}
	p.SetEmitter(func(ev any) { s.PushEvent(ev) })
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// 单次失败不致命：数据源可能正在重扫或微信重启。
				_ = p.Pump(ctx)
			}
		}
	}()
}

func (s *Server) Start(ctx context.Context) {
	s.startPump(ctx)
	if s.cfg.HTTPAddr != "" {
		mux := http.NewServeMux()
		mux.Handle("/", s)
		srv := &http.Server{Addr: s.cfg.HTTPAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		go func() {
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutCtx)
		}()
		go func() {
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Printf("[onebot] http api 退出: %v", err)
			}
		}()
		log.Printf("[onebot] HTTP API 监听 %s", s.cfg.HTTPAddr)
	}

	for _, u := range s.cfg.WSURLs {
		c := &wsClient{srv: s, url: u, role: s.cfg.WSRole}
		go c.run(ctx)
	}
	if len(s.cfg.WSURLs) > 0 {
		go s.heartbeatLoop(ctx)
	}
	<-ctx.Done()
	s.closing.Store(true)
	s.mu.Lock()
	for _, e := range s.events {
		e.close()
	}
	s.mu.Unlock()
}

func (c *wsClient) run(ctx context.Context) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		err := c.connectAndServe(ctx)
		if ctx.Err() != nil {
			return
		}
		log.Printf("[onebot] ws %s 断开: %v；%s 后重连", c.url, err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(jitter(backoff)):
		}
		if backoff < 30*time.Second {
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
		}
	}
}

func jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(rand.Int63n(int64(d/2)+1))
}

func (c *wsClient) connectAndServe(ctx context.Context) error {
	conn, err := dialWSWithHeaders(c.url, c.srv.cfg.AccessToken, map[string]string{
		"X-Self-ID":     itoa(c.srv.cfg.SelfID),
		"X-Client-Role": c.role,
	})
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	if c.role != "api" {
		c.srv.addEventClient(c)
	}
	defer func() {
		if c.role != "api" {
			c.srv.removeEventClient(c)
		}
		c.mu.Lock()
		c.conn = nil
		c.mu.Unlock()
		_ = conn.Close()
	}()

	if c.role == "api" || c.role == "universal" {
		return c.readLoop(ctx, conn)
	}
	// 纯 event 角色：只发不收，等待 ctx 结束或连接关闭
	<-ctx.Done()
	return ctx.Err()
}

func (c *wsClient) readLoop(ctx context.Context, conn *WSConn) error {
	for {
		op, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if op == 0x8 {
			return errClosed
		}
		var req struct {
			Action string         `json:"action"`
			Params map[string]any `json:"params"`
			Echo   any            `json:"echo"`
		}
		if err := json.Unmarshal(data, &req); err != nil {
			continue // 非法帧忽略（不崩）
		}
		resp := c.srv.Dispatch(req.Action, req.Params)
		out, _ := json.Marshal(struct {
			APIResponse
			Echo any `json:"echo,omitempty"`
		}{resp, req.Echo})
		if err := conn.WriteText(out); err != nil {
			return err
		}
	}
}

func (c *wsClient) send(payload []byte) error {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return errNotConnected
	}
	return conn.WriteText(payload)
}

func (c *wsClient) close() {
	c.mu.Lock()
	if c.conn != nil {
		_ = c.conn.Close()
		c.conn = nil
	}
	c.mu.Unlock()
}

// PushEvent 向所有 event/universal 连接广播一个事件。
func (s *Server) PushEvent(ev any) {
	payload, err := json.Marshal(ev)
	if err != nil {
		return
	}
	s.mu.RLock()
	clients := append([]*wsClient(nil), s.events...)
	s.mu.RUnlock()
	for _, c := range clients {
		if err := c.send(payload); err != nil {
			log.Printf("[onebot] 事件推送失败: %v", err)
		}
	}
}

func (s *Server) addEventClient(c *wsClient) {
	s.mu.Lock()
	s.events = append(s.events, c)
	s.mu.Unlock()
}

func (s *Server) removeEventClient(c *wsClient) {
	s.mu.Lock()
	for i, x := range s.events {
		if x == c {
			s.events = append(s.events[:i], s.events[i+1:]...)
			break
		}
	}
	s.mu.Unlock()
}

func (s *Server) heartbeatLoop(ctx context.Context) {
	t := time.NewTicker(time.Duration(s.cfg.HeartbeatMS) * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			st := s.Status()
			s.PushEvent(MetaEvent{
				EventBase:     EventBase{Time: time.Now().Unix(), SelfID: s.cfg.SelfID, PostType: "meta_event"},
				MetaEventType: "heartbeat",
				Interval:      s.cfg.HeartbeatMS,
				Status:        &st,
			})
		}
	}
}

var (
	errClosed       = &wsErr{"websocket closed by peer"}
	errNotConnected = &wsErr{"websocket not connected"}
)

type wsErr struct{ msg string }

func (e *wsErr) Error() string { return e.msg }

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
